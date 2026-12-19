package main

import (
	"strings"
	"testing"
	"time"
)

func TestCodexRateLimitsRPCParsingAndCountdown(t *testing.T) {
	now := time.Unix(1797686400, 0)
	// Matches real `codex app-server` account/rateLimits/read payload (5h 0% left resets in ~1h9m, 7d 45% left).
	rpcJSON := `{
		"ordinaryUsageAllowed": false,
		"rateLimits": {
			"limitId": "codex",
			"primary": {"usedPercent": 100, "windowDurationMins": 300, "resetsAt": 1797690540},
			"secondary": {"usedPercent": 55, "windowDurationMins": 10080, "resetsAt": 1798171896},
			"planType": "plus"
		}
	}`
	rl, err := parseCodexRateLimitsRPCResult([]byte(rpcJSON))
	if err != nil {
		t.Fatal(err)
	}
	got := formatCodexRateLimits(rl, now)
	want := "Plus · 5h 0% (1h9m) · 7d 45%"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	// Non-zero remaining percentage omits countdown; expired window reports 100%.
	rpcJSON2 := `{
		"rateLimits": {
			"primary": {"usedPercent": 85, "windowDurationMins": 300, "resetsAt": 1797680000},
			"secondary": {"usedPercent": 62, "windowDurationMins": 10080, "resetsAt": 1798171896},
			"planType": "pro"
		}
	}`
	rl2, err := parseCodexRateLimitsRPCResult([]byte(rpcJSON2))
	if err != nil {
		t.Fatal(err)
	}
	if got2 := formatCodexRateLimits(rl2, now); got2 != "Pro · 5h 100% · 7d 38%" {
		t.Fatalf("got %q, want %q", got2, "Pro · 5h 100% · 7d 38%")
	}
}

func TestAGYUsageOutputParsing(t *testing.T) {
	jsonOut := `{"plan":"Google AI Pro","quotas":[{"label":"Gemini Pro","remainingPercent":82.4},{"label":"Gemini Flash","usedPercent":15}]}`
	got := parseAGYUsageOutput([]byte(jsonOut))
	if !strings.Contains(got, "Google AI Pro") || !strings.Contains(got, "Gemini Pro 82%") || !strings.Contains(got, "Gemini Flash 85%") {
		t.Fatalf("unexpected JSON usage summary: %q", got)
	}

	textOut := "Fetching quotas...\nGemini Pro   80% remaining\nGemini Flash 95% remaining\n"
	gotText := parseAGYUsageOutput([]byte(textOut))
	if !strings.Contains(gotText, "Gemini Pro 80% remaining") || !strings.Contains(gotText, "Gemini Flash 95% remaining") {
		t.Fatalf("unexpected text usage summary: %q", gotText)
	}
}
