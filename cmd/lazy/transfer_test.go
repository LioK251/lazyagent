package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testExportPassword = "synthetic export password"

func TestExportImportRoundTrip(t *testing.T) {
	source := testStore(t)
	work := saveProfile(t, source, "Work", "synthetic-work-key")
	saveProfile(t, source, "Личный key", "synthetic-personal-key")
	if err := source.setAccount(t.Context(), work, 42, "synthetic-console-token"); err != nil {
		t.Fatal(err)
	}
	work = loadStore(t, source).Profiles[0]
	if err := source.setProxy(t.Context(), work, "http://user:synthetic-proxy-password@127.0.0.1:7890"); err != nil {
		t.Fatal(err)
	}
	work = loadStore(t, source).Profiles[0]
	if err := source.setLogin(t.Context(), work, "synthetic-username", " synthetic login password "); err != nil {
		t.Fatal(err)
	}
	if _, err := source.selectProfile(t.Context(), "Личный key"); err != nil {
		t.Fatal(err)
	}
	p := loadStore(t, source)
	before, _ := os.ReadFile(source.path)
	data, err := encodeProfileExport(p, testExportPassword)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"synthetic-work-key", "synthetic-personal-key", "synthetic-console-token", "synthetic-proxy-password", "synthetic login password", "synthetic-username", testExportPassword} {
		if bytes.Contains(data, []byte(secret)) {
			t.Fatal("export contains plaintext credentials")
		}
	}
	if after, _ := os.ReadFile(source.path); !bytes.Equal(before, after) {
		t.Fatal("export changed the source store")
	}
	path := filepath.Join(t.TempDir(), "profiles.lazyagent")
	if err := writeProfileExport(path, data); err != nil {
		t.Fatal(err)
	}
	data, err = readProfileExport(path)
	if err != nil {
		t.Fatal(err)
	}
	incoming, err := decodeProfileExport(data, testExportPassword)
	if err != nil {
		t.Fatal(err)
	}
	defer incoming.clear()
	for _, merge := range []bool{false, true} {
		destination := testStore(t)
		if merge {
			saveProfile(t, destination, "keep", "unchanged-key")
			saveProfile(t, destination, "WORK", "old-work-key")
			if _, err := destination.selectProfile(t.Context(), "keep"); err != nil {
				t.Fatal(err)
			}
		}
		if err := destination.importProfiles(t.Context(), incoming, loadStore(t, destination)); err != nil {
			t.Fatal(err)
		}
		got := loadStore(t, destination)
		wantLast, count := "Личный key", 2
		if merge {
			wantLast, count = "keep", 3
		}
		if got.Last != wantLast || len(got.Profiles) != count {
			t.Fatal("import lost unrelated profiles or the selected profile")
		}
		item := got.Profiles[got.find("work")]
		key, err := item.decrypt()
		if err != nil || string(key) != "synthetic-work-key" || item.ConsoleUserID != 42 {
			t.Fatal("import did not restore the API key and account ID")
		}
		clear(key)
		token, err := decryptKey(item.ConsoleToken)
		if err != nil || string(token) != "synthetic-console-token" {
			t.Fatal("import did not restore the console token")
		}
		clear(token)
		password, err := decryptSecret(item.LoginPassword)
		if err != nil || string(password) != " synthetic login password " || item.LoginUsername != "synthetic-username" {
			t.Fatal("import did not preserve login credentials and password spaces")
		}
		clear(password)
		if item.LoginPassword == p.Profiles[0].LoginPassword {
			t.Fatal("import reused the login password ciphertext")
		}
		proxy, err := item.proxy()
		if err != nil || proxy.String() != "http://user:synthetic-proxy-password@127.0.0.1:7890" {
			t.Fatal("import did not restore the proxy")
		}
		if merge && item.Name != "WORK" {
			t.Fatal("case-insensitive replacement changed the existing profile's name")
		}
		if item.EncryptedKey == p.Profiles[0].EncryptedKey {
			t.Fatal("import reused ciphertext instead of encrypting for this user")
		}
		stored, _ := os.ReadFile(destination.path)
		if bytes.Contains(stored, []byte("synthetic-work-key")) || bytes.Contains(stored, []byte("synthetic-proxy-password")) || bytes.Contains(stored, []byte("synthetic login password")) {
			t.Fatal("import persisted plaintext credentials")
		}
	}
}

func TestExportAuthenticatesPasswordAndEntireFile(t *testing.T) {
	p := profiles{Version: 1, Profiles: []profile{fakeProfile(t, "work")}}
	data, err := encodeProfileExport(p, testExportPassword)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeProfileExport(data, "incorrect export password"); err == nil {
		t.Fatal("incorrect password was accepted")
	}
	for _, index := range []int{0, len(exportPrefix), len(exportPrefix) + 16, len(data) - 1} {
		changed := bytes.Clone(data)
		changed[index] ^= 1
		if _, err := decodeProfileExport(changed, testExportPassword); err == nil {
			t.Fatal("modified export was accepted")
		}
	}
	for _, value := range [][]byte{nil, data[:len(exportPrefix)], data[:len(data)-1], bytes.Repeat([]byte("a"), maxExportSize+1)} {
		if _, err := decodeProfileExport(value, testExportPassword); err == nil {
			t.Fatal("truncated or oversized export was accepted")
		}
	}
}

func TestExportPayloadValidation(t *testing.T) {
	for _, plain := range []string{
		`{`, `{}`, `{"profiles":null}`, `{"profiles":[],"other":true}`,
		`{"profiles":[]} {}`,
		`{"profiles":[{"name":"work","key":"DO-NOT-PRINT","other":true}]}`,
		`{"profiles":[{"name":"work","key":"key"},{"name":"WORK","key":"other"}]}`,
		`{"profiles":[{"name":"K","key":"key"},{"name":"k","key":"other"}]}`,
		`{"profiles":[{"name":"bad\nname","key":"key"}]}`,
		`{"profiles":[{"name":"work","key":"a b"}]}`,
		`{"profiles":[{"name":"work","key":"key","console_user_id":42}]}`,
		`{"profiles":[{"name":"work","key":"key","console_token":"token"}]}`,
		`{"profiles":[{"name":"work","key":"key","console_token":"token","console_user_id":-1}]}`,
		`{"profiles":[{"name":"work","key":"key","login_username":"name","login_password":"password"}]}`,
		`{"profiles":[{"name":"work","key":"key","console_token":"token","console_user_id":42,"login_username":"name"}]}`,
		`{"profiles":[{"name":"work","key":"key","console_token":"token","console_user_id":42,"login_password":"password"}]}`,
		`{"profiles":[{"name":"work","key":"key","console_token":"token","console_user_id":42,"login_username":"name","login_password":"bad\npassword"}]}`,
		`{"profiles":[{"name":"work","key":"key","proxy_url":"file:///tmp/proxy"}]}`,
		`{"profiles":[],"last_selected":"missing"}`,
	} {
		data, err := sealExport([]byte(plain), testExportPassword)
		if err != nil {
			t.Fatal(err)
		}
		_, err = decodeProfileExport(data, testExportPassword)
		if !errors.Is(err, errInvalidExport) || strings.Contains(err.Error(), "DO-NOT-PRINT") {
			t.Fatal("invalid payload was accepted or leaked a secret")
		}
	}
	for _, password := range []string{"", "short", " leading space password", "trailing space password ", "password\nwith control", strings.Repeat("a", 1025)} {
		if _, err := sealExport([]byte(`{"profiles":[]}`), password); err == nil {
			t.Fatal("invalid password was accepted")
		}
	}
}

func TestImportConflictsAndSizeFailuresPreserveStore(t *testing.T) {
	s := testStore(t)
	original := saveProfile(t, s, "work", "original-key")
	previous := loadStore(t, s)
	if err := s.save(t.Context(), "work", "changed-elsewhere", &original); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(s.path)
	incoming := profileExport{Profiles: []exportedProfile{{Name: "new", Key: "new-key"}, {Name: "WORK", Key: "replacement"}}}
	if err := s.importProfiles(t.Context(), incoming, previous); !errors.Is(err, errProfileChanged) {
		t.Fatal("stale import replaced a changed profile")
	}
	if after, _ := os.ReadFile(s.path); !bytes.Equal(before, after) {
		t.Fatal("conflicting import partially changed the store")
	}
	incoming.Profiles = make([]exportedProfile, 300)
	for i := range incoming.Profiles {
		name, _ := json.Marshal(i)
		incoming.Profiles[i] = exportedProfile{Name: "new " + string(name), Key: strings.Repeat("a", 4096)}
	}
	if err := s.importProfiles(t.Context(), incoming, loadStore(t, s)); err == nil {
		t.Fatal("oversized import was accepted")
	}
	if after, _ := os.ReadFile(s.path); !bytes.Equal(before, after) {
		t.Fatal("oversized import changed the store")
	}
}

func TestExportDoesNotOverwriteExistingFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profiles.lazyagent")
	if err := writeProfileExport(path, []byte("existing export")); err != nil {
		t.Fatal(err)
	}
	if err := writeProfileExport(path, []byte("replacement")); err == nil {
		t.Fatal("existing export was overwritten")
	}
	if data, _ := os.ReadFile(path); string(data) != "existing export" {
		t.Fatal("existing file was changed")
	}
	if _, err := readProfileExport(filepath.Dir(path)); err == nil {
		t.Fatal("directory accepted as an export file")
	}
}

func TestTransferAndProxyCommandsValidateArguments(t *testing.T) {
	for _, args := range [][]string{{"export", "profiles.lazyagent"}, {"extract", "profiles.lazyagent"}, {"import", "path with spaces/backup.lazyagent"}, {"proxy", "work"}} {
		if !validArgs(args) {
			t.Fatal("new command was rejected")
		}
	}
	for _, args := range [][]string{{"export"}, {"import"}, {"export", ""}, {"import", "bad\npath"}, {"export", "file", "password"}, {"proxy"}, {"proxy", "work", "secret"}} {
		if validArgs(args) {
			t.Fatal("invalid command or secret argument was accepted")
		}
	}
}
