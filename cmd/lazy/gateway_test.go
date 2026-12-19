package main

import (
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestFailoverGatewaySeamlessSwitchAndSSE(t *testing.T) {
	s := testStore(t)
	first := saveProfile(t, s, "empty-key", "sk-first-exhausted")
	saveProfile(t, s, "funded-key", "sk-second-funded")

	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		body, _ := io.ReadAll(r.Body)
		if string(body) != `{"model":"gpt-6-astra","input":"hello"}` {
			t.Errorf("request body not preserved on replay: %q", string(body))
		}
		switch r.Header.Get("Authorization") {
		case "Bearer sk-first-exhausted":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, `{"error":{"message":"insufficient_user_quota: 余额不足"}}`)
		case "Bearer sk-second-funded":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			flusher := w.(http.Flusher)
			fmt.Fprint(w, "data: {\"chunk\":1}\n\n")
			flusher.Flush()
			fmt.Fprint(w, "data: [DONE]\n\n")
			flusher.Flush()
		default:
			t.Errorf("unexpected authorization header: %q", r.Header.Get("Authorization"))
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer upstream.Close()

	gw, err := startFailoverGateway(s, first, upstream.URL+"/v1", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer gw.Close()

	// Unauthorized local request must be rejected.
	unauthReq, _ := http.NewRequest(http.MethodPost, gw.BaseURL()+"/responses", strings.NewReader(`{}`))
	unauthResp, err := http.DefaultClient.Do(unauthReq)
	if err != nil {
		t.Fatal(err)
	}
	unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for missing session token, got %d", unauthResp.StatusCode)
	}

	// Authorized request should seamlessly fail over from first -> second and stream SSE.
	req, _ := http.NewRequest(http.MethodPost, gw.BaseURL()+"/responses", strings.NewReader(`{"model":"gpt-6-astra","input":"hello"}`))
	req.Header.Set("Authorization", "Bearer "+gw.sessionToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	gotBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(gotBody), `"chunk":1`) || !strings.Contains(string(gotBody), `[DONE]`) {
		t.Fatalf("seamless failover failed: status=%d body=%q", resp.StatusCode, string(gotBody))
	}
	if hits.Load() != 2 {
		t.Fatalf("expected 2 upstream attempts, got %d", hits.Load())
	}
	if gw.ActiveProfile() != "funded-key" {
		t.Fatalf("active profile did not switch: %q", gw.ActiveProfile())
	}

	// Verify Last is updated asynchronously in profiles.json.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if loadStore(t, s).Last == "funded-key" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("profiles.json Last was not updated to funded-key, got %q", loadStore(t, s).Last)
}

func TestFailoverGatewayPrefersPositiveBalanceAndHandlesAllExhausted(t *testing.T) {
	s := testStore(t)
	first := saveProfile(t, s, "first", "sk-1")
	saveProfile(t, s, "zero", "sk-2")
	rich := saveProfile(t, s, "rich", "sk-3")

	var order []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		order = append(order, r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusPaymentRequired)
		fmt.Fprint(w, `{"error":{"message":"out of balance"}}`)
	}))
	defer upstream.Close()

	balances := map[string]cachedBalance{
		"rich": {profile: rich, result: balanceResult{Name: "rich", OK: true, Account: big.NewRat(500000, 1)}},
	}
	gw, err := startFailoverGateway(s, first, upstream.URL+"/v1", balances, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer gw.Close()

	req, _ := http.NewRequest(http.MethodPost, gw.BaseURL()+"/responses", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+gw.sessionToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("expected 402 when all keys exhausted, got %d", resp.StatusCode)
	}
	wantOrder := []string{"Bearer sk-1", "Bearer sk-3", "Bearer sk-2"}
	if strings.Join(order, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("unexpected failover order: got %v, want %v", order, wantOrder)
	}
}

func TestMenuFailoverShortcutTogglesAndPersists(t *testing.T) {
	s := testStore(t)
	item := saveProfile(t, s, "work", "sk-test")
	p := loadStore(t, s)
	if !p.failoverEnabled() {
		t.Fatal("auto-failover should default to enabled")
	}
	a := &app{store: s, ui: &ui{inMenu: true, input: os.Stdin, output: io.Discard, width: 76}}
	m := a.newMenu(t.Context(), p, []choice{{item.Name, 0}, {"Manage profiles", manageProfiles}}, 0)
	m.form.Init()
	if view := ansi.Strip(m.View().Content); !strings.Contains(view, "] failover ● on") {
		t.Fatalf("initial failover hint missing: %s", view)
	}
	updated, _ := m.Update(tea.KeyPressMsg{Code: ']', Text: `]`})
	m = updated.(menuModel)
	if *m.failover || loadStore(t, s).failoverEnabled() {
		t.Fatal("] did not disable auto-failover")
	}
	if view := ansi.Strip(m.View().Content); !strings.Contains(view, "] failover ○ off") {
		t.Fatalf("updated failover off hint missing: %s", view)
	}
	updated, _ = m.Update(tea.KeyPressMsg{Code: ']', Text: `]`})
	m = updated.(menuModel)
	if !*m.failover || !loadStore(t, s).failoverEnabled() {
		t.Fatal("] did not re-enable auto-failover")
	}
}

func TestFailoverGatewayGeminiAuthHeaderAndQueryKey(t *testing.T) {
	for _, mode := range []string{"header", "query"} {
		t.Run(mode, func(t *testing.T) {
			s := testStore(t)
			first := saveProfile(t, s, "empty-gemini", "sk-gem-1")
			saveProfile(t, s, "funded-gemini", "sk-gem-2")

			var seenKeys []string
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var gotKey string
				if mode == "header" {
					gotKey = r.Header.Get("x-goog-api-key")
				} else {
					gotKey = r.URL.Query().Get("key")
				}
				seenKeys = append(seenKeys, gotKey)
				switch gotKey {
				case "sk-gem-1":
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusTooManyRequests)
					fmt.Fprint(w, `{"error":{"status":"RESOURCE_EXHAUSTED","message":"quota exceeded"}}`)
				case "sk-gem-2":
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					fmt.Fprint(w, `{"candidates":[{"content":{"parts":[{"text":"ok"}]}}]}`)
				default:
					w.WriteHeader(http.StatusUnauthorized)
				}
			}))
			defer upstream.Close()

			gw, err := startFailoverGateway(s, first, upstream.URL, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer gw.Close()

			endpoint := gw.BaseURL() + "/v1beta/models/gemini-4-neon:generateContent"
			if mode == "query" {
				endpoint += "?key=" + gw.sessionToken + "&alt=sse"
			}
			req, _ := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(`{"contents":[]}`))
			if mode == "header" {
				req.Header.Set("x-goog-api-key", gw.sessionToken)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"text":"ok"`) {
				t.Fatalf("Gemini failover failed (%s): status=%d body=%q", mode, resp.StatusCode, string(body))
			}
			if strings.Join(seenKeys, ",") != "sk-gem-1,sk-gem-2" {
				t.Fatalf("unexpected upstream keys (%s): %v", mode, seenKeys)
			}
		})
	}
}
