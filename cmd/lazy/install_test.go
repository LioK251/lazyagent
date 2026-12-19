package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestExecutableCopyIsRepeatable(t *testing.T) {
	dir := t.TempDir()
	source, target := filepath.Join(dir, "portable executable"), filepath.Join(dir, "lazy")
	data := []byte("synthetic executable fixture")
	if err := os.WriteFile(source, data, 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := copyExecutable(source, target); err != nil {
			t.Fatal(err)
		}
	}
	if err := copyExecutable(target, target); err != nil {
		t.Fatal("in-place reinstall failed", err)
	}
	if got, err := os.ReadFile(target); err != nil || !bytes.Equal(got, data) {
		t.Fatal("copied bytes changed")
	}
	if runtime.GOOS == "darwin" {
		if info, err := os.Stat(target); err != nil || info.Mode().Perm() != 0700 {
			t.Fatal("installed binary is not executable and private")
		}
	}
}
