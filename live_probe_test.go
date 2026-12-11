package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
)

func TestLiveBalanceProbe(t *testing.T) {
	if os.Getenv("LAZYAGENT_LIVE_PROBE") != "1" {
		t.Skip("explicit live probe only")
	}
	s, err := defaultStore()
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.load(t.Context())
	if err != nil || len(p.Profiles) == 0 {
		t.Fatal("no readable profiles")
	}
	key, err := p.Profiles[0].decrypt()
	if err != nil {
		t.Fatal("cannot decrypt profile")
	}
	defer clear(key)
	client := newBalanceClient()
	defer client.http.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(t.Context(), balanceTimeout)
	defer cancel()
	for _, path := range []string{"/api/usage/token/", "/api/usage/token", "/v1/dashboard/billing/subscription", "/v1/dashboard/billing/usage", "/api/user/self"} {
		req, _ := http.NewRequestWithContext(ctx, "GET", agentRouterOrigin+path, nil)
		req.Header.Set("Authorization", "Bearer "+string(key))
		req.Header.Set("Accept", "application/json")
		resp, err := client.http.Do(req)
		if err != nil {
			t.Log(path, "network error")
			continue
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if err != nil {
			t.Log(path, "read error")
			continue
		}
		t.Logf("%s HTTP=%d content-type=%s bytes=%d", path, resp.StatusCode, resp.Header.Get("Content-Type"), len(body))
		var root map[string]json.RawMessage
		if json.Unmarshal(body, &root) != nil {
			t.Log("JSON=false; HTML=", strings.Contains(strings.ToLower(string(body)), "html"))
			continue
		}
		for _, field := range []string{"success", "code", "hard_limit_usd", "soft_limit_usd", "system_hard_limit_usd", "total_usage", "quota", "total_available", "unlimited_quota"} {
			if data, ok := root[field]; ok {
				var number json.Number
				var boolean bool
				if json.Unmarshal(data, &number) == nil && parseQuota(&number) != nil {
					t.Logf("%s=%s", field, number)
				} else if json.Unmarshal(data, &boolean) == nil {
					t.Logf("%s=%t", field, boolean)
				}
			}
		}
		if data, ok := root["data"]; ok {
			var object map[string]json.RawMessage
			if json.Unmarshal(data, &object) == nil {
				for _, field := range []string{"total_available", "unlimited_quota", "user_quota", "quota", "used_quota"} {
					if _, ok := object[field]; ok {
						t.Logf("data contains %s", field)
					}
				}
			}
		}
	}
}
