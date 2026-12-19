package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func apiResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
}

func fakeProfile(t *testing.T, name string) profile {
	t.Helper()
	encrypted, err := encryptKey("sk-synthetic-balance-key")
	if err != nil {
		t.Fatal(err)
	}
	return profile{Name: name, EncryptedKey: encrypted}
}

func TestUsageResponses(t *testing.T) {
	item := fakeProfile(t, "работа")
	tests := []struct {
		name, body         string
		status             int
		ok, unlimited      bool
		available, account string
	}{
		{"zero", `{"code":true,"data":{"total_available":0,"unlimited_quota":false,"user_quota":{"total_available":0}}}`, 200, true, false, "0", "0"},
		{"limited", `{"code":true,"data":{"total_available":500000,"unlimited_quota":false,"user_quota":{"total_available":1500000}}}`, 200, true, false, "500000", "1500000"},
		{"unlimited", `{"code":true,"data":{"total_available":0,"unlimited_quota":true,"user_quota":{"total_available":9}}}`, 200, true, true, "0", "9"},
		{"no account", `{"success":true,"data":{"total_available":2,"unlimited_quota":false}}`, 200, true, false, "2", ""},
		{"unlimited without quota", `{"code":true,"data":{"unlimited_quota":true}}`, 200, true, true, "", ""},
		{"invalid key", `{"success":false,"message":"sk-synthetic-balance-key"}`, 401, false, false, "", ""},
		{"access denied JSON", `{"code":false,"data":{"total_available":100,"unlimited_quota":false}}`, 200, false, false, "", ""},
		{"access denied success", `{"success":false,"code":true,"data":{"total_available":100,"unlimited_quota":false}}`, 200, false, false, "", ""},
		{"HTML", `<html>Checking your browser</html>`, 200, false, false, "", ""},
		{"guard", `<html>Denied</html>`, 403, false, false, "", ""},
		{"missing quota", `{"code":true,"data":{"unlimited_quota":false}}`, 200, false, false, "", ""},
		{"missing unlimited", `{"code":true,"data":{"total_available":100}}`, 200, false, false, "", ""},
		{"missing success", `{"data":{"total_available":0,"unlimited_quota":false}}`, 200, false, false, "", ""},
		{"null data", `{"code":true,"data":null}`, 200, false, false, "", ""},
		{"invalid number", `{"code":true,"data":{"total_available":"NaN","unlimited_quota":false}}`, 200, false, false, "", ""},
		{"huge exponent", `{"code":true,"data":{"total_available":1e99999999,"unlimited_quota":false}}`, 200, false, false, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := newBalanceClient()
			client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method != "GET" || r.URL.String() != agentRouterOrigin+"/api/usage/token/" {
					t.Error("wrong endpoint")
				}
				if r.Header.Get("Authorization") != "Bearer sk-synthetic-balance-key" {
					t.Error("wrong bearer header")
				}
				return apiResponse(tt.status, tt.body), nil
			})
			result := client.usage(t.Context(), item)
			if result.OK != tt.ok || result.Unlimited != tt.unlimited {
				t.Fatalf("unexpected result: OK=%v unlimited=%v", result.OK, result.Unlimited)
			}
			for _, pair := range []struct {
				value *big.Rat
				want  string
			}{{result.Available, tt.available}, {result.Account, tt.account}} {
				if tt.ok && ((pair.value == nil) != (pair.want == "") || (pair.value != nil && pair.value.RatString() != pair.want)) {
					t.Errorf("unexpected quota: %v want %s", pair.value, pair.want)
				}
			}
		})
	}
}

func TestAgentRouterMissingEndpointUnlimitedFallback(t *testing.T) {
	client := newBalanceClient()
	client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/api/usage/token/":
			return apiResponse(404, `{"error":{"message":"Invalid URL"}}`), nil
		case "/v1/dashboard/billing/subscription":
			return apiResponse(200, `{"object":"billing_subscription","has_payment_method":true,"soft_limit_usd":100000000,"hard_limit_usd":100000000,"system_hard_limit_usd":100000000,"access_until":0}`), nil
		default:
			t.Error("unexpected endpoint", r.URL.Path)
			return apiResponse(404, `{}`), nil
		}
	})
	result := client.usage(t.Context(), fakeProfile(t, "work"))
	if !result.OK || !result.Unlimited || result.Account != nil || result.Available != nil {
		t.Fatal("AgentRouter unlimited sentinel was unavailable or mistaken for a dollar balance")
	}
}

func TestStatusAndQuotaFormatting(t *testing.T) {
	for _, tt := range []struct{ body, want string }{
		{`{"success":true,"data":{"quota_per_unit":500000}}`, "1.00 USD"},
		{`{"success":true,"data":{"quota_per_unit":100000}}`, "5.00 USD"},
		{`{"success":true,"data":{"quota_per_unit":0}}`, "500000 quota units"},
		{`{"success":true,"data":{"quota_per_unit":-1}}`, "500000 quota units"},
		{`{"success":true,"data":{}}`, "500000 quota units"},
		{`<html>Guard</html>`, "500000 quota units"},
	} {
		client := newBalanceClient()
		client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path != "/api/status" || r.Header.Get("Authorization") != "" {
				t.Error("status request carried a key or wrong path")
			}
			return apiResponse(200, tt.body), nil
		})
		if got := formatQuota(big.NewRat(500000, 1), client.quotaPerUnit(t.Context())); got != tt.want {
			t.Errorf("got %q want %q", got, tt.want)
		}
	}
	for _, tt := range []struct {
		value *big.Rat
		want  string
	}{
		{big.NewRat(0, 1), "0.00 USD"},
		{big.NewRat(1, 1), "0.000002 USD"},
		{big.NewRat(1, 100), "< 0.000001 USD"},
		{big.NewRat(-500000, 1), "-1.00 USD"},
		{nil, "not reported"},
	} {
		if got := formatQuota(tt.value, big.NewRat(500000, 1)); got != tt.want {
			t.Errorf("got %q want %q", got, tt.want)
		}
	}
	n := json.Number("9007199254740993")
	if got := formatQuota(parseQuota(&n), nil); got != "9007199254740993 quota units" {
		t.Fatal("large quota lost integer precision", got)
	}
}

func TestBalanceTimeoutAndRedaction(t *testing.T) {
	client := newBalanceClient()
	if client.http.Timeout != 8*time.Second || cap(client.slots) != 3 {
		t.Fatal("wrong network limits")
	}
	client.http.Timeout = 40 * time.Millisecond
	client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	started := time.Now()
	err := client.get(t.Context(), "/api/usage/token/", "sk-do-not-print", new(any))
	if err == nil || err.Error() != "Unavailable: request timed out" || time.Since(started) > time.Second {
		t.Fatal("timeout/redaction failed", err)
	}
}

func TestNoRedirectsOrOtherHosts(t *testing.T) {
	for _, target := range []string{"https://evil.example/", "https://sub.agentrouter.org/", "http://agentrouter.org/", "https://agentrouter.org/login"} {
		client := newBalanceClient()
		calls := 0
		client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.URL.Host != "agentrouter.org" || r.URL.Scheme != "https" {
				t.Fatal("key sent to another host")
			}
			response := apiResponse(302, "")
			response.Header.Set("Location", target)
			return response, nil
		})
		if err := client.get(t.Context(), "/api/usage/token/", "test-key", new(any)); err == nil || calls != 1 {
			t.Fatal("redirect was followed")
		}
		if err := client.get(t.Context(), "https://evil.example/", "test-key", new(any)); err == nil || calls != 1 {
			t.Fatal("arbitrary endpoint accepted")
		}
	}
}

func TestBalanceConcurrencyAndOrder(t *testing.T) {
	client := newBalanceClient()
	var active, peak, calls atomic.Int32
	client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		current := active.Add(1)
		defer active.Add(-1)
		for previous := peak.Load(); current > previous && !peak.CompareAndSwap(previous, current); previous = peak.Load() {
		}
		calls.Add(1)
		time.Sleep(10 * time.Millisecond)
		if r.URL.Path == "/api/status" {
			return apiResponse(200, `{"success":true,"data":{"quota_per_unit":500000}}`), nil
		}
		return apiResponse(200, `{"code":true,"data":{"total_available":0,"unlimited_quota":false}}`), nil
	})
	items := make([]profile, 9)
	for i := range items {
		items[i] = fakeProfile(t, fmt.Sprintf("профиль %d", i))
	}
	results, unit := client.check(context.Background(), items)
	if peak.Load() > 3 || peak.Load() < 2 || calls.Load() != 10 || unit == nil {
		t.Fatal("concurrency or status request failed", peak.Load(), calls.Load())
	}
	for i, result := range results {
		if !result.OK || result.Name != items[i].Name {
			t.Fatal("results reordered or dropped")
		}
	}
}
