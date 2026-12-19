package main

import (
	"bufio"
	"bytes"
	"net/http"
	"os"
	"strings"
	"testing"
)

func TestFetchModelsAndRouterFiltering(t *testing.T) {
	client := newBalanceClient()
	client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/api/pricing" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		return apiResponse(200, `{"success":true,"data":[
			{"model_name":"deepseek-v4.1-flash","model_ratio":4,"completion_ratio":4,"supported_endpoint_types":["openai","anthropic"]},
			{"model_name":"gemini-4-neon","model_ratio":2,"completion_ratio":5,"supported_endpoint_types":["gemini","openai"]},
			{"model_name":"gemini-4-neon1","model_ratio":0.5,"completion_ratio":1,"supported_endpoint_types":["gemini","openai"]},
			{"model_name":"claude-only","model_ratio":3,"completion_ratio":5,"supported_endpoint_types":["anthropic"]}
		]}`), nil
	})

	live, err := client.fetchModels(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(live) != 4 {
		t.Fatalf("expected 4 models, got %d: %+v", len(live), live)
	}

	// Codex + AgentRouter ON includes openai models + config models, excludes anthropic-only.
	arOpts := modelsForRouter(routerCodex, true, live, []string{"custom-toml-model", "deepseek-v4.1-flash"})
	var arIDs []string
	for _, opt := range arOpts {
		arIDs = append(arIDs, opt.ID)
	}
	joined := strings.Join(arIDs, ",")
	if !strings.Contains(joined, "deepseek-v4.1-flash") || !strings.Contains(joined, "gemini-4-neon") || !strings.Contains(joined, "custom-toml-model") || strings.Contains(joined, "claude-only") {
		t.Fatalf("unexpected Codex+AgentRouter model options: %+v", arOpts)
	}

	// AGY + AgentRouter ON includes gemini models first and excludes openai-only deepseek.
	agyOpts := modelsForRouter(routerAGY, true, live, nil)
	var agyIDs []string
	for _, opt := range agyOpts {
		agyIDs = append(agyIDs, opt.ID)
	}
	agyJoined := strings.Join(agyIDs, ",")
	if !strings.Contains(agyJoined, "gemini-4-neon") || !strings.Contains(agyJoined, "gemini-4-neon1") || strings.Contains(agyJoined, "deepseek-v4.1-flash") {
		t.Fatalf("unexpected AGY+AgentRouter model options: %+v", agyOpts)
	}

	// Offline fallback populates preset models when live is empty.
	offlineOpts := modelsForRouter(routerCodex, true, nil, nil)
	if len(offlineOpts) < 5 || offlineOpts[1].ID != "deepseek-v4.1-flash" {
		t.Fatalf("offline fallback models missing: %+v", offlineOpts)
	}
}

func TestSelectModelPlainModeAndCLI(t *testing.T) {
	s := testStore(t)
	if err := s.setRouter(t.Context(), routerCodex); err != nil {
		t.Fatal(err)
	}
	if err := s.setAgentRouter(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	a := &app{
		store:  s,
		models: []modelInfo{{ID: "deepseek-v4.1-flash", Ratio: 4, EndpointTypes: []string{"openai"}}},
		ui:     &ui{plain: true, input: os.Stdin, output: &output, reader: bufio.NewReader(strings.NewReader("2\n"))},
	}
	if err := a.selectModel(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := loadStore(t, s).modelFor(routerCodex, true); got != "deepseek-v4.1-flash" {
		t.Fatalf("plain selectModel did not persist selection: got %q", got)
	}

	// CLI model command sets and clears model.
	if err := a.setModelCommand(t.Context(), "gemini-4-neon"); err != nil {
		t.Fatal(err)
	}
	if got := loadStore(t, s).modelFor(routerCodex, true); got != "gemini-4-neon" {
		t.Fatalf("CLI model set failed: got %q", got)
	}
	if err := a.setModelCommand(t.Context(), "default"); err != nil {
		t.Fatal(err)
	}
	if got := loadStore(t, s).modelFor(routerCodex, true); got != "" {
		t.Fatalf("CLI model reset failed: got %q", got)
	}
}

func TestCodexLaunchArgsAndValidation(t *testing.T) {
	args := codexAgentRouterArgs("https://agentrouter.org/v1", "deepseek-v4.1-flash", "--search")
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--no-daemon",
		"-c model_provider=AgentRouter",
		"-c model_providers.AgentRouter.name=AgentRouter",
		"-c model_providers.AgentRouter.base_url=https://agentrouter.org/v1",
		"-c model_providers.AgentRouter.env_key=CODEX_GATEWAY_API_KEY",
		"-c model_providers.AgentRouter.wire_api=responses",
		"-c model=deepseek-v4.1-flash",
		"--search",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("codexAgentRouterArgs missing %q in %q", want, joined)
		}
	}

	if !validArgs([]string{"model"}) || !validArgs([]string{"model", "deepseek-v4.1-flash"}) || !validArgs([]string{"model", "default"}) {
		t.Fatal("valid model commands rejected")
	}
	if !validArgs([]string{"router"}) || !validArgs([]string{"router", "agy"}) || !validArgs([]string{"router", "codex"}) {
		t.Fatal("valid router commands rejected")
	}
	if validArgs([]string{"router", "AgentRouter"}) || validArgs([]string{"router", "unknown"}) {
		t.Fatal("AgentRouter or invalid router accepted as router")
	}
	if !validArgs([]string{"agentrouter"}) || !validArgs([]string{"agentrouter", "on"}) || !validArgs([]string{"ar", "off"}) || !validArgs([]string{"ar", "toggle"}) {
		t.Fatal("valid agentrouter commands rejected")
	}
	if !validArgs([]string{"setup"}) || !validArgs([]string{"setup", "agy"}) || !validArgs([]string{"setup", "codex"}) || !validArgs([]string{"setup", "all"}) {
		t.Fatal("valid setup commands rejected")
	}
	if !validArgs([]string{"run", "work", "--", "--search"}) || validArgs([]string{"list", "--", "extra"}) {
		t.Fatal("passthrough arg validation failed")
	}
}
