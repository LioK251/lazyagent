package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func testStore(t *testing.T) store {
	t.Helper()
	return store{filepath.Join(t.TempDir(), "данные с пробелами", "profiles.json")}
}

func loadStore(t *testing.T, s store) profiles {
	t.Helper()
	p, err := s.load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func saveProfile(t *testing.T, s store, name, key string) profile {
	t.Helper()
	if err := s.save(t.Context(), name, key, nil); err != nil {
		t.Fatal(err)
	}
	p := loadStore(t, s)
	return p.Profiles[p.find(name)]
}

func TestStoreLifecycle(t *testing.T) {
	s := testStore(t)
	if p := loadStore(t, s); len(p.Profiles) != 0 || p.Last != "" {
		t.Fatal("new store is not empty")
	}
	first := saveProfile(t, s, "Работа дома", "sk-test-first-secret")
	data, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("sk-test-first-secret")) {
		t.Fatal("plaintext key persisted")
	}
	reopened := loadStore(t, store{s.path})
	secret, err := reopened.Profiles[0].decrypt()
	if err != nil || string(secret) != "sk-test-first-secret" {
		t.Fatal("profile key round trip failed")
	}
	clear(secret)
	if err := s.save(t.Context(), "РАБОТА ДОМА", "second-test-secret", nil); !errors.Is(err, errProfileChanged) {
		t.Fatal("duplicate did not require confirmation")
	}
	if err := s.save(t.Context(), "работа дома", "second-test-secret", &first); err != nil {
		t.Fatal(err)
	}
	if err := s.remove(t.Context(), first); !errors.Is(err, errProfileChanged) {
		t.Fatal("stale confirmation deleted a replacement")
	}
	selected, err := s.selectProfile(t.Context(), "работа дома")
	if err != nil || selected.Name != "Работа дома" {
		t.Fatal("case-insensitive selection failed", err)
	}
	last, err := s.selectProfile(t.Context(), "")
	if err != nil || selected != last {
		t.Fatal("last selection was not persisted", err)
	}
	secret, err = last.decrypt()
	if err != nil || string(secret) != "second-test-secret" {
		t.Fatal("replacement did not persist")
	}
	clear(secret)
	if err := s.remove(t.Context(), last); err != nil {
		t.Fatal(err)
	}
	if p := loadStore(t, s); len(p.Profiles) != 0 || p.Last != "" {
		t.Fatal("delete did not clear selection")
	}
	if _, err := s.selectProfile(t.Context(), ""); err == nil {
		t.Fatal("missing last selection was accepted")
	}
}

func TestNamesAndKeys(t *testing.T) {
	for _, name := range []string{"работа", "Работа дома", "ключ № 1", "0", strings.Repeat("я", 64)} {
		if err := validateName(name); err != nil {
			t.Errorf("valid name rejected: %q", name)
		}
	}
	for _, name := range []string{"", " ", " a", "a ", "a\nb", "a\x1bb", "a\u202eb", strings.Repeat("я", 65), "\xff"} {
		if validateName(name) == nil {
			t.Errorf("invalid name accepted: %q", name)
		}
	}
	for _, key := range []string{"", "a b", "a\nb", "a\x00b", "ключ", strings.Repeat("a", 4097)} {
		if validateKey(key) == nil {
			t.Fatal("invalid key accepted")
		}
	}
	s := testStore(t)
	saveProfile(t, s, "K", "fake-key")
	if err := s.save(t.Context(), "k", "another-fake-key", nil); !errors.Is(err, errProfileChanged) {
		t.Fatal("Unicode case-fold duplicate accepted")
	}
}

func TestCorruptStoreIsPreserved(t *testing.T) {
	encrypted, err := encryptKey("synthetic-key")
	if err != nil {
		t.Fatal(err)
	}
	valid := profile{Name: "работа", EncryptedKey: encrypted}
	duplicates, _ := json.Marshal(profiles{Version: 1, Profiles: []profile{valid, {Name: "РАБОТА", EncryptedKey: encrypted}}})
	fixtures := map[string][]byte{
		"empty": {}, "truncated": []byte(`{"version":1,"profiles":[`),
		"secret in error":    []byte(`{"secret":"DO-NOT-PRINT-THIS-KEY"`),
		"unknown version":    []byte(`{"version":2,"profiles":[]}`),
		"missing version":    []byte(`{"profiles":[]}`),
		"null profiles":      []byte(`{"version":1,"profiles":null}`),
		"unknown field":      []byte(`{"version":1,"profiles":[],"other":true}`),
		"invalid ciphertext": []byte(`{"version":1,"profiles":[{"name":"test","encrypted_key":"AAAA"}]}`),
		"duplicate names":    duplicates,
		"dangling last":      []byte(`{"version":1,"profiles":[],"last_selected":"missing"}`),
		"extra JSON":         []byte(`{"version":1,"profiles":[]} {}`),
		"too large":          bytes.Repeat([]byte(" "), maxStoreSize+1),
	}
	for name, data := range fixtures {
		t.Run(name, func(t *testing.T) {
			s := testStore(t)
			if err := os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(s.path, data, 0600); err != nil {
				t.Fatal(err)
			}
			_, err := s.load(t.Context())
			if !errors.Is(err, errCorruptStore) {
				t.Fatal("corruption not detected", err)
			}
			if strings.Contains(err.Error(), "DO-NOT-PRINT-THIS-KEY") {
				t.Fatal("secret leaked in error")
			}
			if err := s.save(t.Context(), "new", "fake-key", nil); !errors.Is(err, errCorruptStore) {
				t.Fatal("corrupt store was overwritten", err)
			}
			after, err := os.ReadFile(s.path)
			if err != nil || !bytes.Equal(after, data) {
				t.Fatal("original store was modified")
			}
		})
	}
}

func TestStoreWriter(t *testing.T) {
	if os.Getenv("LAZYAGENT_TEST_STORE") == "" {
		return
	}
	s := store{os.Getenv("LAZYAGENT_TEST_STORE")}
	if err := s.save(context.Background(), os.Getenv("LAZYAGENT_TEST_NAME"), "test-only-key", nil); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentStoreProcesses(t *testing.T) {
	s := testStore(t)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const writers = 10
	commands := make([]*exec.Cmd, writers)
	outputs := make([]bytes.Buffer, writers)
	for i := range commands {
		cmd := exec.CommandContext(t.Context(), executable, "-test.run=^TestStoreWriter$")
		cmd.Env = append(os.Environ(), "LAZYAGENT_TEST_STORE="+s.path, fmt.Sprintf("LAZYAGENT_TEST_NAME=ключ %d", i))
		cmd.Stdout, cmd.Stderr = &outputs[i], &outputs[i]
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		commands[i] = cmd
	}
	for i, cmd := range commands {
		if err := cmd.Wait(); err != nil {
			t.Fatalf("writer %d: %v: %s", i, err, &outputs[i])
		}
	}
	if p := loadStore(t, s); len(p.Profiles) != writers {
		t.Fatalf("lost profiles: %d", len(p.Profiles))
	}
}

func TestStoreLockTimeoutAndRecovery(t *testing.T) {
	s := testStore(t)
	loadStore(t, s)
	ready, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- withFileLock(t.Context(), s.path+".lock", func() error {
			close(ready)
			<-release
			return nil
		})
	}()
	select {
	case <-ready:
	case err := <-done:
		t.Fatal("could not acquire test lock", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 80*time.Millisecond)
	defer cancel()
	err := s.save(ctx, "first", "fake-key", nil)
	close(release)
	if lockErr := <-done; lockErr != nil {
		t.Fatal(lockErr)
	}
	if err == nil {
		t.Fatal("write ignored another lock")
	}
	saveProfile(t, s, "first", "fake-key")
}

func TestFailedWritePreservesStore(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("POSIX replacement depends on directory permissions, not the old file's write bit")
	}
	s := testStore(t)
	saveProfile(t, s, "first", "first-fake-key")
	before, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(s.path, 0444); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(s.path, 0600)
	if err := s.save(t.Context(), "second", "second-fake-key", nil); err == nil {
		t.Fatal("read-only destination accepted replacement")
	}
	after, err := os.ReadFile(s.path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("failed replacement changed original store")
	}
	temps, _ := filepath.Glob(filepath.Join(filepath.Dir(s.path), ".lazyagent-*"))
	if len(temps) != 0 {
		t.Fatal("temporary files leaked after failed write")
	}
}

func TestFailedAtomicReplacementCleansUp(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "destination")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	if err := atomicWrite(target, []byte("synthetic data"), 0600); err == nil {
		t.Fatal("a directory was replaced by a file")
	}
	if info, err := os.Stat(target); err != nil || !info.IsDir() {
		t.Fatal("failed replacement changed the destination")
	}
	if temps, _ := filepath.Glob(filepath.Join(dir, ".lazyagent-*")); len(temps) != 0 {
		t.Fatal("failed replacement left temporary files")
	}
}
