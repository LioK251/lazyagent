package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func loginProfile(t *testing.T) profile {
	t.Helper()
	item := fakeProfile(t, "work")
	item.ConsoleToken, _ = encryptKey("synthetic-system-token")
	item.ConsoleUserID = 42
	item.LoginUsername = "synthetic-user"
	var err error
	item.LoginPassword, err = encryptSecret(" synthetic password 密码 ")
	if err != nil {
		t.Fatal(err)
	}
	return item
}

func TestLoginRequestAndBonusEvidence(t *testing.T) {
	for _, tt := range []struct {
		name, extra string
		want        *bool
	}{
		{"awarded", `,"checked_in":true`, boolPointer(true)},
		{"not awarded", `,"checked_in":false`, boolPointer(false)},
		{"unknown", "", nil},
		{"null", `,"checked_in":null`, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			item := loginProfile(t)
			client := newBalanceClient()
			jar, _ := cookiejar.New(nil)
			origin, _ := url.Parse(agentRouterOrigin)
			jar.SetCookies(origin, []*http.Cookie{{Name: "session", Value: "old-session"}})
			client.http.Jar = jar
			client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodPost || r.URL.String() != agentRouterOrigin+"/api/user/login" {
					t.Error("login sent to wrong endpoint")
				}
				if r.Header.Get("Authorization") != "" || r.Header.Get("New-Api-User") != "" || r.Header.Get("Cookie") != "" {
					t.Error("login reused key or session authentication")
				}
				if r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Accept") != "application/json" {
					t.Error("wrong login content type")
				}
				var body map[string]string
				if json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 2 || body["username"] != item.LoginUsername || body["password"] != " synthetic password 密码 " {
					t.Error("login did not preserve exact credentials")
				}
				response := apiResponse(200, `{"success":true,"data":{"id":42`+tt.extra+`}}`)
				response.Header.Set("Set-Cookie", "session=new-session; Secure; Path=/")
				return response, nil
			})
			for range 2 {
				result, err := client.login(t.Context(), item)
				if err != nil || (result.CheckedIn == nil) != (tt.want == nil) || (tt.want != nil && *result.CheckedIn != *tt.want) {
					t.Fatal("incorrect login bonus evidence", err)
				}
			}
			if cookies := jar.Cookies(origin); len(cookies) != 1 || cookies[0].Value != "old-session" {
				t.Fatal("fresh login changed the inherited cookie jar")
			}
		})
	}
}

func boolPointer(value bool) *bool { return &value }

func TestLoginRejectsInvalidCredentialsBeforeRequest(t *testing.T) {
	for _, change := range []func(*profile){
		func(item *profile) { item.LoginPassword = "corrupt" },
		func(item *profile) { item.LoginUsername = "" },
		func(item *profile) { item.LoginUsername = " user " },
		func(item *profile) { item.ConsoleUserID = 0 },
	} {
		item := loginProfile(t)
		change(&item)
		client := newBalanceClient()
		client.http.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
			t.Error("invalid credentials reached the provider")
			return apiResponse(200, `{}`), nil
		})
		if _, err := client.login(t.Context(), item); err == nil {
			t.Fatal("invalid login credentials accepted")
		}
	}
}

func TestLoginFailuresAndRedaction(t *testing.T) {
	for _, tt := range []struct {
		name, body, contentType string
		status                  int
	}{
		{"wrong account", `{"success":true,"data":{"id":7,"checked_in":true}}`, "", 200},
		{"missing account", `{"success":true,"data":{"checked_in":true}}`, "", 200},
		{"invalid account", `{"success":true,"data":{"id":-1}}`, "", 200},
		{"rejected", `{"success":false,"message":"synthetic-user synthetic password"}`, "", 200},
		{"missing success", `{"data":{"id":42,"checked_in":true}}`, "", 200},
		{"null data", `{"success":true,"data":null}`, "", 200},
		{"malformed", `{"success":true,"data":`, "", 200},
		{"invalid flag", `{"success":true,"data":{"id":42,"checked_in":"yes"}}`, "", 200},
		{"protection page", `<html>synthetic password</html>`, "", 403},
		{"html content type", `{}`, "text/html", 200},
		{"access denied", `{"message":"synthetic password"}`, "", 401},
		{"missing endpoint", `{}`, "", 404},
		{"oversized", strings.Repeat("x", (1<<20)+1), "", 200},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := newBalanceClient()
			client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				response := apiResponse(tt.status, tt.body)
				if tt.contentType != "" {
					response.Header.Set("Content-Type", tt.contentType)
				}
				return response, nil
			})
			result, err := client.login(t.Context(), loginProfile(t))
			if err == nil || result.CheckedIn != nil || strings.Contains(err.Error(), "synthetic") {
				t.Fatal("failed login accepted or disclosed credentials")
			}
		})
	}
}

func TestLoginCancellationTimeoutAndNetworkRedaction(t *testing.T) {
	item := loginProfile(t)
	for _, timeout := range []bool{false, true} {
		client := newBalanceClient()
		ctx, cancel := context.WithCancel(t.Context())
		if timeout {
			cancel()
			ctx, cancel = context.WithTimeout(t.Context(), 20*time.Millisecond)
		}
		client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if !timeout {
				cancel()
			}
			<-r.Context().Done()
			return nil, r.Context().Err()
		})
		start := time.Now()
		_, err := client.login(ctx, item)
		cancel()
		want := context.Canceled
		if timeout {
			want = context.DeadlineExceeded
		}
		if !errors.Is(err, want) || time.Since(start) > time.Second {
			t.Fatal("login did not preserve bounded context cancellation", err)
		}
	}
	client := newBalanceClient()
	client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return nil, errors.New("synthetic password network error")
	})
	if _, err := client.login(t.Context(), item); err == nil || strings.Contains(err.Error(), "synthetic") {
		t.Fatal("network error exposed credentials")
	}
	client.http.Timeout = 20 * time.Millisecond
	client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	if _, err := client.login(t.Context(), item); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatal("client timeout was not reported", err)
	}
}

func TestLoginRedirectAndEndpointRestrictions(t *testing.T) {
	for _, target := range []string{"https://evil.example/", "https://sub.agentrouter.org/", "http://agentrouter.org/", agentRouterOrigin + "/login"} {
		client := newBalanceClient()
		calls := 0
		client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			response := apiResponse(302, "")
			response.Header.Set("Location", target)
			return response, nil
		})
		if _, err := client.login(t.Context(), loginProfile(t)); err == nil || calls != 1 {
			t.Fatal("login followed a redirect")
		}
		for _, req := range []struct {
			method, path, key string
			userID            int64
			body              []byte
		}{
			{http.MethodGet, "/api/user/login", "", 0, nil},
			{http.MethodPost, "/api/user/self", "", 0, nil},
			{http.MethodDelete, "/api/usage/token/", "", 0, nil},
			{http.MethodGet, "/api/user/self", "", 0, []byte(`{}`)},
			{http.MethodPost, "/api/user/login", "model-key", 0, nil},
			{http.MethodPost, "/api/user/login", "", 42, nil},
			{http.MethodPost, target, "", 0, nil},
		} {
			if _, err := client.requestAPI(t.Context(), req.method, req.path, req.key, req.userID, req.body); err == nil || calls != 1 {
				t.Fatal("unexpected method, destination or authentication accepted")
			}
		}
	}
}

func TestLoginUsesProfileProxyWithoutLeakingPassword(t *testing.T) {
	t.Setenv("NO_PROXY", "*")
	var calls atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("user:synthetic-proxy-password"))
		if r.Method != http.MethodConnect || r.Host != "agentrouter.org:443" || r.Header.Get("Proxy-Authorization") != wantAuth || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("wrong proxy destination or authentication")
		}
		body, _ := io.ReadAll(r.Body)
		if len(body) != 0 {
			t.Error("plaintext login credentials reached the proxy")
		}
		w.WriteHeader(http.StatusProxyAuthRequired)
	}))
	defer proxy.Close()
	item := loginProfile(t)
	item.ProxyURL, _ = encryptKey(strings.Replace(proxy.URL, "http://", "http://user:synthetic-proxy-password@", 1))
	client := newBalanceClient()
	if _, err := client.login(t.Context(), item); err == nil || calls.Load() != 1 || strings.Contains(err.Error(), "synthetic") {
		t.Fatal("login did not use its own proxy or disclosed credentials")
	}
}
