package main

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

func TestProxyValidationAndEncryptedStorage(t *testing.T) {
	for _, value := range []string{"http://localhost:7890", "https://user:p%40ss@proxy.example:443", "http://[::1]:8080", "HTTP://proxy.example/"} {
		if _, err := parseProxyURL(value); err != nil {
			t.Fatal("valid proxy rejected", err)
		}
	}
	for _, value := range []string{"", "proxy.example:8080", "http://", "socks5://localhost:1080", "file:///tmp/proxy", "http://host:0", "http://host:65536", "http://host/path", "http://host?query", "http://host#fragment", "http://bad host", "http://user:DO-NOT-PRINT@host:bad"} {
		_, err := parseProxyURL(value)
		if err == nil || strings.Contains(err.Error(), "DO-NOT-PRINT") {
			t.Fatal("invalid proxy accepted or leaked credentials")
		}
	}
	s := testStore(t)
	original := saveProfile(t, s, "work", "synthetic-api-key")
	value := "http://user:synthetic-proxy-secret@127.0.0.1:7890"
	if err := s.setProxy(t.Context(), original, value); err != nil {
		t.Fatal(err)
	}
	current := loadStore(t, s).Profiles[0]
	data, _ := os.ReadFile(s.path)
	if bytes.Contains(data, []byte("synthetic-proxy-secret")) || current.EncryptedKey != original.EncryptedKey {
		t.Fatal("proxy leaked or changed the API key")
	}
	if err := s.setProxy(t.Context(), original, ""); !errors.Is(err, errProfileChanged) {
		t.Fatal("stale proxy update was accepted")
	}
	if err := s.save(t.Context(), current.Name, "replacement-key", &current); err != nil {
		t.Fatal(err)
	}
	updated := loadStore(t, s).Profiles[0]
	if updated.ProxyURL != current.ProxyURL {
		t.Fatal("key replacement removed the proxy")
	}
	if err := s.setProxy(t.Context(), updated, ""); err != nil {
		t.Fatal(err)
	}
	if got := loadStore(t, s).Profiles[0]; got.ProxyURL != "" || got.EncryptedKey != updated.EncryptedKey {
		t.Fatal("clearing the proxy changed the API key")
	}
}

func TestProfileProxyChildEnvironment(t *testing.T) {
	_, work := childFixture(t, true)
	t.Setenv("LOCALAPPDATA", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("LAZYAGENT_TEST_CHILD", "cli")
	t.Setenv("HTTPS_PROXY", "parent-proxy")
	t.Setenv("NO_PROXY", "*")
	s, err := defaultStore()
	if err != nil {
		t.Fatal(err)
	}
	item := saveProfile(t, s, "work", "synthetic-profile-key")
	proxy := "http://user:synthetic%25%21%26password@127.0.0.1:7890"
	normalized, _ := parseProxyURL(proxy)
	proxy = normalized.String()
	if err := s.setProxy(t.Context(), item, proxy); err != nil {
		t.Fatal(err)
	}
	executable, _ := os.Executable()
	cmd := exec.CommandContext(t.Context(), executable, "run", "work")
	cmd.Dir = work
	cmd.Stdin = strings.NewReader("cli input")
	var output, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &stderr
	if err := cmd.Run(); err == nil || cmd.ProcessState.ExitCode() != 37 {
		t.Fatal("profile proxy launch did not preserve child exit code")
	}
	assertChild(t, output.Bytes(), "synthetic-profile-key", work, "cli input")
	var report childReport
	if json.Unmarshal(output.Bytes(), &report) != nil {
		t.Fatal("invalid child report")
	}
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY"} {
		want := proxy
		if name == "NO_PROXY" {
			want = ""
		}
		hash := sha256.Sum256([]byte(want))
		if report.ProxyHashes[name] != hex.EncodeToString(hash[:]) {
			t.Fatal("wrong proxy environment in the child", name)
		}
	}
	if os.Getenv("HTTPS_PROXY") != "parent-proxy" || os.Getenv("NO_PROXY") != "*" || strings.Contains(output.String(), "synthetic-profile-key") {
		t.Fatal("proxy launch changed the parent or leaked the API key")
	}
	env := []string{"HTTP_PROXY=old", "https_proxy=old", "NO_PROXY=*", "no_proxy=*", "OTHER=keep"}
	u, _ := parseProxyURL(proxy)
	result := proxyEnvironment(env, u)
	if env[0] != "HTTP_PROXY=old" || strings.Join(proxyEnvironment(env, nil), "\n") != strings.Join(env, "\n") {
		t.Fatal("proxy environment mutated its input or disabled inherited settings")
	}
	if runtime.GOOS != "windows" {
		for _, name := range []string{"http_proxy", "https_proxy", "all_proxy"} {
			if !strings.Contains(strings.Join(result, "\n"), name+"="+proxy) {
				t.Fatal("lowercase proxy environment was not set on macOS")
			}
		}
	}
}

func TestBalancesUseSeparateAuthenticatedProfileProxies(t *testing.T) {
	t.Setenv("NO_PROXY", "*")
	backend := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Connection", "close")
		switch r.URL.Path {
		case "/api/status":
			fmt.Fprint(w, `{"success":true,"data":{"quota_per_unit":500000}}`)
		case "/api/usage/token/":
			if r.Header.Get("Authorization") != "Bearer synthetic-key-one" && r.Header.Get("Authorization") != "Bearer synthetic-key-two" {
				t.Error("wrong API key reached the provider")
			}
			fmt.Fprint(w, `{"code":true,"data":{"total_available":500000,"unlimited_quota":false}}`)
		case "/api/user/self":
			if r.Header.Get("Authorization") != "Bearer synthetic-token-one" && r.Header.Get("Authorization") != "Bearer synthetic-token-two" {
				t.Error("wrong console token reached the provider")
			}
			fmt.Fprint(w, `{"success":true,"data":{"quota":1000000}}`)
		default:
			t.Error("unexpected request path")
			w.WriteHeader(404)
		}
	}))
	defer backend.Close()
	var tunnels [2]atomic.Int32
	var items []profile
	for i, name := range []string{"one", "two"} {
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(name+":synthetic-proxy-password"))
			if r.Method != http.MethodConnect || r.Host != "agentrouter.org:443" || r.Header.Get("Proxy-Authorization") != wantAuth || r.Header.Get("Authorization") != "" {
				t.Error("proxy received the wrong destination or credentials")
				w.WriteHeader(407)
				return
			}
			tunnels[i].Add(1)
			upstream, err := net.Dial("tcp", backend.Listener.Addr().String())
			if err != nil {
				t.Error("could not connect to the test provider")
				w.WriteHeader(502)
				return
			}
			defer upstream.Close()
			conn, buffer, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error("could not open a proxy tunnel")
				return
			}
			defer conn.Close()
			fmt.Fprint(buffer, "HTTP/1.1 200 Connection Established\r\n\r\n")
			buffer.Flush()
			go func() { _, _ = io.Copy(upstream, buffer); upstream.Close() }()
			_, _ = io.Copy(conn, upstream)
		}))
		defer proxy.Close()
		key, _ := encryptKey("synthetic-key-" + name)
		token, _ := encryptKey("synthetic-token-" + name)
		address := strings.Replace(proxy.URL, "http://", "http://"+name+":synthetic-proxy-password@", 1)
		encrypted, _ := encryptKey(address)
		items = append(items, profile{Name: name, EncryptedKey: key, ConsoleToken: token, ConsoleUserID: int64(i + 1), ProxyURL: encrypted})
	}
	client := newBalanceClient()
	roots := x509.NewCertPool()
	roots.AddCert(backend.Certificate())
	client.http.Transport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: roots, ServerName: backend.Certificate().DNSNames[0]}
	results, unit := client.check(t.Context(), items)
	if unit == nil || len(results) != 2 || tunnels[0].Load() != 3 || tunnels[1].Load() != 2 {
		t.Fatal("requests did not use each profile's own proxy")
	}
	for _, result := range results {
		if !result.OK || result.Account == nil || formatQuota(result.Account, unit) != "2.00 USD" || strings.Contains(result.details(unit), "synthetic-") {
			t.Fatal("proxied balances failed or leaked credentials")
		}
	}
}
