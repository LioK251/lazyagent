package main

import (
	"bufio"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProviderRoundTrip(t *testing.T) {
	for _, selector := range []string{`model_provider = "AgentRouter"`, `"model_provider" = 'AgentRouter'`} {
		prefix := "note = \"\"\"\r\n#model_provider = \"AgentRouter\"\r\n\"\"\"\r\n\t"
		suffix := " # keep this\r\n[model_providers.AgentRouter]\r\nname = 'AgentRouter'"
		active := prefix + selector + suffix
		for _, comment := range []string{"#", "# "} {
			updated, provider, err := toggleProvider([]byte(prefix + comment + selector + suffix))
			if err != nil || provider != "AgentRouter" || string(updated) != active {
				t.Fatalf("uncomment %q returned %q, %v", selector, provider, err)
			}
			updated, provider, err = toggleProvider(updated)
			if err != nil || provider != "Codex" || string(updated) != prefix+"#"+selector+suffix {
				t.Fatalf("comment %q returned %q, %v", selector, provider, err)
			}
		}
	}
}

func TestProviderRejectsMissingOrAmbiguousSelector(t *testing.T) {
	for _, config := range []string{
		"",
		"name = [\n#model_provider = 'AgentRouter'\n]\n",
		"[other]\n#model_provider = 'AgentRouter'\n",
		"model_provider = 'openai'\n#model_provider = 'AgentRouter'\n",
		"#model_provider = 'AgentRouter'\n#model_provider = 'AgentRouter'\n",
		"#model_provider = 'AgentRouter'\ninvalid = [\n",
	} {
		if updated, _, err := toggleProvider([]byte(config)); updated != nil || err == nil {
			t.Fatalf("unexpected change to %q: %q, %v", config, updated, err)
		}
	}
}

func TestPlainMenuSwitchesProvider(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	path := filepath.Join(home, "config.toml")
	original := []byte("#model_provider = \"AgentRouter\"\r\n[model_providers.AgentRouter]\r\nname = 'AgentRouter'\r\n")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	a := &app{store: testStore(t), ui: &ui{plain: true, input: os.Stdin, output: &output, reader: bufio.NewReader(strings.NewReader("3\n3\n0\n"))}}
	_, err := a.menu(t.Context())
	if !errors.Is(err, errAborted) || !strings.Contains(output.String(), "Provider switched to AgentRouter") || !strings.Contains(output.String(), "Provider switched to Codex") || strings.Count(output.String(), "Provider: Codex") != 2 || !strings.Contains(output.String(), "Provider: AgentRouter") {
		t.Fatalf("plain menu did not switch providers twice: %v, %s", err, output.String())
	}
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(data, original) {
		t.Fatalf("config was not restored: %v", err)
	}
}
