package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestAGYConfigCheckAndAutoSetup(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AGY_HOME", home)

	// Missing config is valid JSON (empty) but not Ready.
	path, st, exists := agyAgentRouterStatus()
	if exists || !st.ValidJSON || st.Ready || path != filepath.Join(home, "agentrouter.json") {
		t.Fatalf("unexpected missing AGY status: exists=%v st=%+v path=%q", exists, st, path)
	}

	// Auto-setup creates valid agentrouter.json.
	written, err := ensureAGYConfig(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if written != path {
		t.Fatalf("unexpected written path: %q", written)
	}
	_, st, exists = agyAgentRouterStatus()
	if !exists || !st.ValidJSON || !st.Ready {
		t.Fatalf("created AGY config not Ready: exists=%v st=%+v", exists, st)
	}

	// Existing extra keys are preserved when updating.
	if err := os.WriteFile(path, []byte(`{"model":"Gemini 4 Neon (High)","customFlag":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ensureAGYConfig(t.Context()); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg["modelProvider"] != "gemini" || cfg["model"] != "Gemini 4 Neon (High)" || cfg["customFlag"] != true {
		t.Fatalf("existing AGY config keys were not preserved: %+v", cfg)
	}

	// Invalid JSON is rejected.
	if st := checkAGYConfig([]byte(`{not json`)); st.ValidJSON || st.Ready {
		t.Fatalf("invalid JSON should not be valid or ready: %+v", st)
	}
}

func TestAGYCommandAndFindAGY(t *testing.T) {
	cmd, err := agyCommand("/usr/bin/agy", "sk-secret-key", "https://agentrouter.org/", "/tmp/agentrouter.json", "gemini-4-neon", "--effort", "xhigh")
	if err != nil {
		t.Fatal(err)
	}
	wantArgs := []string{"/usr/bin/agy", "--settings", "/tmp/agentrouter.json", "--model", "gemini-4-neon", "--effort", "xhigh"}
	if !slices.Equal(cmd.Args, wantArgs) {
		t.Fatalf("unexpected agyCommand args: got %v, want %v", cmd.Args, wantArgs)
	}
	hasKey, hasBase := false, false
	for _, kv := range cmd.Env {
		if kv == agyKeyEnvironment+"=sk-secret-key" {
			hasKey = true
		}
		if kv == agyBaseURLEnvironment+"=https://agentrouter.org" {
			hasBase = true
		}
	}
	if !hasKey || !hasBase {
		t.Fatalf("agyCommand missing expected env vars: key=%v base=%v", hasKey, hasBase)
	}

	// Direct AGY command must strip GEMINI_API_KEY and GOOGLE_GEMINI_BASE_URL.
	t.Setenv(agyKeyEnvironment, "leaked-key")
	t.Setenv(agyBaseURLEnvironment, "https://agentrouter.org")
	directCmd, err := agyDirectCommand("/usr/bin/agy", "gemini-4-neon-xhigh", "--continue")
	if err != nil {
		t.Fatal(err)
	}
	wantDirect := []string{"/usr/bin/agy", "--model", "gemini-4-neon-xhigh", "--continue"}
	if !slices.Equal(directCmd.Args, wantDirect) {
		t.Fatalf("unexpected agyDirectCommand args: got %v, want %v", directCmd.Args, wantDirect)
	}
	for _, kv := range directCmd.Env {
		if strings.HasPrefix(kv, agyKeyEnvironment+"=") || strings.HasPrefix(kv, agyBaseURLEnvironment+"=") {
			t.Fatalf("agyDirectCommand leaked AgentRouter env var: %s", kv)
		}
	}

	if runtime.GOOS == "windows" {
		localAppData := t.TempDir()
		shimDir := filepath.Join(t.TempDir(), "shim")
		binDir := filepath.Join(localAppData, "agy", "bin")
		if err := os.MkdirAll(shimDir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(binDir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(shimDir, "agy.cmd"), []byte("@echo off\r\n"), 0700); err != nil {
			t.Fatal(err)
		}
		wantExe := filepath.Join(binDir, "agy.exe")
		if err := os.WriteFile(wantExe, []byte("MZ"), 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("LOCALAPPDATA", localAppData)
		t.Setenv("PATH", shimDir)
		got, err := findAGY()
		if err != nil || !strings.EqualFold(got, wantExe) {
			t.Fatalf("findAGY should prefer agy.exe over shim agy.cmd: got %q, want %q (%v)", got, wantExe, err)
		}
	}
}
