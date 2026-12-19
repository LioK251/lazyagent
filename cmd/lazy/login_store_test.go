package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestLoginStorageLifecycle(t *testing.T) {
	s := testStore(t)
	item := saveProfile(t, s, "work", "synthetic-key")
	if err := s.setAccount(t.Context(), item, 42, "synthetic-console-token"); err != nil {
		t.Fatal(err)
	}
	item = loadStore(t, s).Profiles[0]
	if err := s.setLogin(t.Context(), item, "test-user", " spaced пароль password "); err != nil {
		t.Fatal(err)
	}
	current := loadStore(t, s).Profiles[0]
	if current.LoginUsername != "test-user" || current.LoginPassword == "" || current.EncryptedKey != item.EncryptedKey || current.ConsoleToken != item.ConsoleToken || current.ProxyURL != item.ProxyURL {
		t.Fatal("login setup changed unrelated credentials")
	}
	password, err := decryptSecret(current.LoginPassword)
	if err != nil || string(password) != " spaced пароль password " {
		t.Fatal("login password was changed during storage")
	}
	clear(password)
	data, _ := os.ReadFile(s.path)
	if bytes.Contains(data, []byte("spaced пароль password")) {
		t.Fatal("login password was stored in plaintext")
	}
	if err := s.setLogin(t.Context(), item, "other-user", "other-password"); !errors.Is(err, errProfileChanged) {
		t.Fatal("stale login update accepted")
	}
	if err := s.save(t.Context(), "work", "replacement-key", &current); err != nil {
		t.Fatal(err)
	}
	current = loadStore(t, s).Profiles[0]
	savedLogin := current.LoginPassword
	if err := s.setAccount(t.Context(), current, 42, "replacement-token"); err != nil {
		t.Fatal(err)
	}
	current = loadStore(t, s).Profiles[0]
	if current.LoginPassword != savedLogin || current.LoginUsername != "test-user" {
		t.Fatal("replacing key or token removed same-account login")
	}
	if err := s.setLogin(t.Context(), current, "", ""); err != nil {
		t.Fatal(err)
	}
	current = loadStore(t, s).Profiles[0]
	if current.LoginUsername != "" || current.LoginPassword != "" || current.ConsoleToken == "" {
		t.Fatal("disabling login changed console credentials or left a password")
	}
	if err := s.setLogin(t.Context(), current, "test-user", "password"); err != nil {
		t.Fatal(err)
	}
	current = loadStore(t, s).Profiles[0]
	if err := s.setAccount(t.Context(), current, 7, "new-account-token"); err != nil {
		t.Fatal(err)
	}
	current = loadStore(t, s).Profiles[0]
	if current.LoginUsername != "" || current.LoginPassword != "" {
		t.Fatal("changing account ID retained old-account login")
	}
}

func TestLoginValidation(t *testing.T) {
	for _, tc := range []struct {
		username, password string
		userID             int64
		valid              bool
	}{
		{"", "", 0, true}, {"name", " password with spaces ", 42, true},
		{"имя", "пароль", 42, true}, {"name", strings.Repeat("a", 4096), 42, true},
		{"name", "password", 0, false}, {"name", "password", -1, false},
		{"", "password", 42, false}, {"name", "", 42, false},
		{" name", "password", 42, false}, {"name ", "password", 42, false},
		{"bad\nname", "password", 42, false}, {"name", "bad\npassword", 42, false},
		{"\xff", "password", 42, false}, {"name", "\xff", 42, false},
		{strings.Repeat("a", 4097), "password", 42, false},
		{"name", strings.Repeat("a", 4097), 42, false},
	} {
		if (validateLogin(tc.username, tc.password, tc.userID) == nil) != tc.valid {
			t.Fatal("login field validation failed")
		}
	}
}

func TestLoginFieldsAreOptional(t *testing.T) {
	s := testStore(t)
	saveProfile(t, s, "work", "synthetic-old-key")
	data, _ := os.ReadFile(s.path)
	if bytes.Contains(data, []byte("login_")) || loadStore(t, s).Profiles[0].LoginPassword != "" {
		t.Fatal("old profile format was not preserved")
	}
	oldExport, err := sealExport([]byte(`{"profiles":[{"name":"work","key":"synthetic-old-key"}]}`), testExportPassword)
	if err != nil {
		t.Fatal(err)
	}
	incoming, err := decodeProfileExport(oldExport, testExportPassword)
	if err != nil || len(incoming.Profiles) != 1 || incoming.Profiles[0].LoginUsername != "" || incoming.Profiles[0].LoginPassword != "" {
		t.Fatal("old export format was rejected")
	}
	incoming.clear()
}

func TestLoginEncryptionKeepsKeyValidation(t *testing.T) {
	for _, secret := range []string{" password with spaces ", "пароль", "bad\npassword"} {
		if _, err := encryptKey(secret); err == nil {
			t.Fatal("password support loosened API key validation")
		}
		encrypted, err := encryptSecret(secret)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := decryptKey(encrypted); !errors.Is(err, errCorruptStore) {
			t.Fatal("a non-key secret was accepted as an API key")
		}
		plain, err := decryptSecret(encrypted)
		if err != nil || string(plain) != secret {
			t.Fatal("raw secret round trip failed")
		}
		clear(plain)
	}
	if _, err := encryptSecret(""); err == nil {
		t.Fatal("empty secret accepted")
	}
}

func TestInvalidStoredLoginPreservesOriginal(t *testing.T) {
	for _, mode := range []string{"username only", "password only", "no account", "bad ciphertext", "control password"} {
		t.Run(mode, func(t *testing.T) {
			s := testStore(t)
			item := saveProfile(t, s, "work", "synthetic-key")
			if err := s.setAccount(t.Context(), item, 42, "synthetic-token"); err != nil {
				t.Fatal(err)
			}
			item = loadStore(t, s).Profiles[0]
			item.LoginUsername = "name"
			item.LoginPassword, _ = encryptSecret("password")
			switch mode {
			case "username only":
				item.LoginPassword = ""
			case "password only":
				item.LoginUsername = ""
			case "no account":
				item.ConsoleUserID, item.ConsoleToken = 0, ""
			case "bad ciphertext":
				item.LoginPassword = "AAAA"
			case "control password":
				item.LoginPassword, _ = encryptSecret("bad\npassword")
			}
			original, _ := json.Marshal(profiles{Version: 1, Profiles: []profile{item}})
			if err := os.WriteFile(s.path, original, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := s.load(t.Context()); !errors.Is(err, errCorruptStore) {
				t.Fatal("corrupt login was accepted")
			}
			if err := s.setLogin(t.Context(), item, "name", "new-password"); err == nil {
				t.Fatal("corrupt login was overwritten")
			}
			after, _ := os.ReadFile(s.path)
			if !bytes.Equal(original, after) {
				t.Fatal("original corrupt store was changed")
			}
		})
	}
}
