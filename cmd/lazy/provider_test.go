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
	// Empty menu items: 1=Add key, 2=Export/Import, 3=Switch model, 4=Switch router (Codex/AGY), 5=Toggle AgentRouter, 6=Toggle failover.
	// Toggle AgentRouter ON (5), switch router to AGY (4), back to Codex (4), toggle AgentRouter OFF (5), exit (0).
	a := &app{store: testStore(t), ui: &ui{plain: true, input: os.Stdin, output: &output, reader: bufio.NewReader(strings.NewReader("5\n4\n4\n5\n0\n"))}}
	_, err := a.menu(t.Context())
	out := output.String()
	if !errors.Is(err, errAborted) ||
		!strings.Contains(out, "Codex / usage not checked") ||
		!strings.Contains(out, "Codex / no profile selected") ||
		!strings.Contains(out, "AGY / no profile selected") {
		t.Fatalf("plain menu did not toggle router and AgentRouter: %v, %s", err, out)
	}
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(data, original) {
		t.Fatalf("config was not restored: %v", err)
	}
}

func TestAgentRouterConfigCheckAndAutoSetup(t *testing.T) {
	// Customized config (different model, reasoning effort, extra models, single quotes) must be recognized as Ready.
	custom := `
model = "gemini-4-neon1"
model_provider = 'AgentRouter'
model_reasoning_effort = "xhigh"
service_tier = "default"
plan_mode_reasoning_effort = "xhigh"

[model_providers.AgentRouter]
base_url = "https://agentrouter.org/v1"
env_key = "CODEX_GATEWAY_API_KEY"
name = "AgentRouter"
wire_api = "responses"

[model_providers.AgentRouter.models]
"gemini-4-neon1" = { name = "Gemini 4 Neon 1" }
`
	if st := checkAgentRouterConfig([]byte(custom)); !st.Ready() || !st.Active {
		t.Fatalf("customized valid AgentRouter config was not recognized as Ready: %+v", st)
	}

	// Empty config should be populated with defaults and pass Ready().
	created, err := applyAgentRouterConfig(nil)
	if err != nil {
		t.Fatal(err)
	}
	if st := checkAgentRouterConfig(created); !st.Ready() || !st.Active {
		t.Fatalf("created config is not Ready: %+v\n%s", st, string(created))
	}

	// Existing user settings (like custom model and unrelated tables) must be preserved.
	existing := `model = "my-custom-model"
[mcp_servers.demo]
command = "node"
`
	merged, err := applyAgentRouterConfig([]byte(existing))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(merged), `model = "my-custom-model"`) || !strings.Contains(string(merged), `[mcp_servers.demo]`) {
		t.Fatalf("applyAgentRouterConfig clobbered existing user config:\n%s", string(merged))
	}
	if st := checkAgentRouterConfig(merged); !st.Ready() {
		t.Fatalf("merged config is not Ready: %+v\n%s", st, string(merged))
	}

	// End-to-end ensureAgentRouterConfig on a missing file in CODEX_HOME.
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	writtenPath, err := ensureAgentRouterConfig(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if agentRouterBaseURL() != defaultAgentRouterBaseURL {
		t.Fatalf("unexpected base URL: %q", agentRouterBaseURL())
	}
	if _, st, exists := codexAgentRouterStatus(); !exists || !st.Ready() || writtenPath != filepath.Join(home, "config.toml") {
		t.Fatalf("ensureAgentRouterConfig did not create a valid config: exists=%v status=%+v", exists, st)
	}
}
