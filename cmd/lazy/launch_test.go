package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type childReport struct {
	KeyHash     string
	Directory   string
	Input       string
	Args        []string
	ProxyHashes map[string]string
}

func TestMain(m *testing.M) {
	mode := os.Getenv("LAZYAGENT_TEST_CHILD")
	if mode != "" {
		executable, _ := os.Executable()
		base := strings.TrimSuffix(filepath.Base(executable), filepath.Ext(executable))
		if mode == "cli" && base != "codex" && base != "probe" {
			os.Exit(entry(os.Args[1:]))
		}
		input, err := io.ReadAll(os.Stdin)
		if err != nil {
			os.Exit(90)
		}
		directory, err := os.Getwd()
		if err != nil {
			os.Exit(91)
		}
		hash := sha256.Sum256([]byte(os.Getenv(keyEnvironment)))
		proxy := make(map[string]string)
		for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY"} {
			hash := sha256.Sum256([]byte(os.Getenv(name)))
			proxy[name] = hex.EncodeToString(hash[:])
		}
		_ = json.NewEncoder(os.Stdout).Encode(childReport{hex.EncodeToString(hash[:]), directory, string(input), os.Args, proxy})
		fmt.Fprint(os.Stderr, "probe-stderr")
		os.Exit(37)
	}
	os.Exit(m.Run())
}

func childFixture(t *testing.T, wrapper bool) (string, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "каталог с пробелами & !%LAZYAGENT_TEST_EXPAND%")
	work := filepath.Join(t.TempDir(), "рабочая папка")
	for _, path := range []string{dir, work} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	name := "codex"
	if wrapper {
		name = "probe"
	}
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if err := os.WriteFile(filepath.Join(dir, name), data, 0700); err != nil {
		t.Fatal(err)
	}
	if wrapper {
		name, script := "codex", "#!/bin/sh\nexec \"${0%/*}/probe\"\n"
		if runtime.GOOS == "windows" {
			name, script = "codex.cmd", "@echo off\r\n\"%~dp0probe.exe\"\r\nexit /b %errorlevel%\r\n"
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("LAZYAGENT_TEST_EXPAND", "must-not-expand")
	t.Setenv("PATH", dir)
	return dir, work
}

func assertChild(t *testing.T, output []byte, key, work, input string) {
	t.Helper()
	var report childReport
	if err := json.Unmarshal(output, &report); err != nil {
		t.Fatalf("invalid helper response: %v: %s", err, output)
	}
	hash := sha256.Sum256([]byte(key))
	if report.KeyHash != hex.EncodeToString(hash[:]) {
		t.Fatal("wrong child key")
	}
	if !strings.EqualFold(report.Directory, work) || report.Input != input {
		t.Fatal("working directory or stdin was not preserved")
	}
	if len(report.Args) != 1 || strings.Contains(strings.Join(report.Args, " "), key) {
		t.Fatal("secret or unexpected arguments passed to child")
	}
}

func TestCodexExeAndNpmWrapper(t *testing.T) {
	for _, wrapper := range []bool{false, true} {
		t.Run(fmt.Sprintf("cmd=%v", wrapper), func(t *testing.T) {
			_, work := childFixture(t, wrapper)
			t.Setenv("LAZYAGENT_TEST_CHILD", "probe")
			t.Setenv(keyEnvironment, "parent-key-stays-here")
			path, err := findCodex()
			if err != nil {
				t.Fatal(err)
			}
			key := `sk-synthetic-%^!&"-key`
			cmd, err := codexCommand(path, key)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(cmd.String(), key) {
				t.Fatal("secret in command line")
			}
			cmd.Dir = work
			var output, errorOutput bytes.Buffer
			code, err := runChild(cmd, strings.NewReader("inherited input\n"), &output, &errorOutput)
			if err != nil || code != 37 {
				t.Fatalf("child exit code: %d, %v; stderr: %s", code, err, &errorOutput)
			}
			if errorOutput.String() != "probe-stderr" {
				t.Fatal("stderr was not preserved", errorOutput.String())
			}
			assertChild(t, output.Bytes(), key, work, "inherited input\n")
			if os.Getenv(keyEnvironment) != "parent-key-stays-here" {
				t.Fatal("parent environment changed")
			}
		})
	}
}

func TestRunCommandAndLastSelection(t *testing.T) {
	for _, wrapper := range []bool{false, true} {
		t.Run(fmt.Sprintf("cmd=%v", wrapper), func(t *testing.T) {
			_, work := childFixture(t, wrapper)
			t.Setenv("LOCALAPPDATA", t.TempDir())
			t.Setenv("HOME", t.TempDir())
			t.Setenv("LAZYAGENT_TEST_CHILD", "cli")
			t.Setenv(keyEnvironment, "parent-is-unchanged")
			s, err := defaultStore()
			if err != nil {
				t.Fatal(err)
			}
			saveProfile(t, s, "Личный", "personal-synthetic-key")
			saveProfile(t, s, "Работа дома", "work-synthetic-key")
			if _, err := s.selectProfile(t.Context(), "Личный"); err != nil {
				t.Fatal(err)
			}
			executable, _ := os.Executable()
			for _, args := range [][]string{{"run", "РАБОТА ДОМА"}, {"run"}} {
				cmd := exec.CommandContext(t.Context(), executable, args...)
				cmd.Dir = work
				cmd.Stdin = strings.NewReader("cli input")
				var output, stderr bytes.Buffer
				cmd.Stdout, cmd.Stderr = &output, &stderr
				err := cmd.Run()
				if err == nil || cmd.ProcessState.ExitCode() != 37 {
					t.Fatalf("CLI exit code not inherited: %v; %s", err, &stderr)
				}
				assertChild(t, output.Bytes(), "work-synthetic-key", work, "cli input")
			}
			if loadStore(t, s).Last != "Работа дома" {
				t.Fatal("selected profile not recorded")
			}
			if os.Getenv(keyEnvironment) != "parent-is-unchanged" {
				t.Fatal("parent environment changed")
			}
		})
	}
}

func TestChildEnvironmentAndMissingCodex(t *testing.T) {
	env := replaceEnv([]string{"Path=first", "codex_gateway_api_key=old", "CODEX_GATEWAY_API_KEY=another", "=C:=C:\\"}, keyEnvironment, "new")
	want := []string{"Path=first", "=C:=C:\\", keyEnvironment + "=new"}
	if runtime.GOOS != "windows" {
		want = []string{"Path=first", "codex_gateway_api_key=old", "=C:=C:\\", keyEnvironment + "=new"}
	}
	if strings.Join(env, "\n") != strings.Join(want, "\n") {
		t.Fatal("platform environment replacement failed")
	}
	t.Setenv("PATH", "")
	if _, err := findCodex(); err == nil {
		t.Fatal("missing Codex was accepted")
	}
	cmd, err := codexCommand(filepath.Join(t.TempDir(), "missing.exe"), "sk-do-not-print")
	if err != nil {
		t.Fatal(err)
	}
	_, err = runChild(cmd, nil, io.Discard, io.Discard)
	if err == nil || strings.Contains(err.Error(), "sk-do-not-print") {
		t.Fatal("launch error not redacted")
	}
}
