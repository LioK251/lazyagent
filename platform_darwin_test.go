package main

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMacStoreLocation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	s, err := defaultStore()
	if err != nil || s.path != filepath.Join(home, "Library", "Application Support", "lazyagent", "profiles.json") {
		t.Fatal("incorrect macOS store location", err)
	}
}

func TestMacShellPathPreservesConfiguration(t *testing.T) {
	for _, original := range []string{"", "# existing settings", "# existing settings\n", "# " + shellPathLine + "\n"} {
		t.Run(original, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), ".zshrc")
			if err := os.WriteFile(path, []byte(original), 0600); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := addShellPath(path); err != nil {
					t.Fatal(err)
				}
			}
			data, err := os.ReadFile(path)
			if err != nil || !bytes.HasPrefix(data, []byte(original)) {
				t.Fatal("existing shell settings were changed")
			}
			if strings.Count(string(data), "\n"+shellPathLine+"\n") != 1 && string(data) != shellPathLine+"\n" {
				t.Fatal("PATH was duplicated or merged into an existing line")
			}
		})
	}
}

func TestMacChildSignalExitCode(t *testing.T) {
	code, err := runChild(exec.Command("/bin/sh", "-c", "kill -INT $$"), nil, io.Discard, io.Discard)
	if err != nil || code != 130 {
		t.Fatal("child interrupt did not return 130", code, err)
	}
}

func TestMacInstallForZshAndBash(t *testing.T) {
	for _, shell := range []string{"zsh", "bash"} {
		t.Run(shell, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("SHELL", "/bin/"+shell)
			for range 2 {
				path, err := install(t.Context())
				if err != nil || path != filepath.Join(home, ".local", "bin", "lazy") {
					t.Fatal("macOS install failed", err)
				}
			}
			config := ".zshrc"
			if shell == "bash" {
				config = ".bash_profile"
			}
			data, err := os.ReadFile(filepath.Join(home, config))
			if err != nil || string(data) != shellPathLine+"\n" {
				t.Fatal("macOS install did not update the shell PATH once")
			}
		})
	}
}

func TestMacInstallPreservesExistingBashStartupFile(t *testing.T) {
	for _, name := range []string{".bash_login", ".profile"} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("SHELL", "/bin/bash")
			path := filepath.Join(home, name)
			original := "export KEEP_EXISTING_SETTINGS=1\n"
			if err := os.WriteFile(path, []byte(original), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := install(t.Context()); err != nil {
				t.Fatal(err)
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != original+shellPathLine+"\n" {
				t.Fatal("existing bash startup settings were changed")
			}
			if _, err := os.Stat(filepath.Join(home, ".bash_profile")); !os.IsNotExist(err) {
				t.Fatal("installer created a file that hides the existing bash startup file")
			}
		})
	}
}
