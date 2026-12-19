package main

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

type modelInfo struct {
	ID              string   `json:"model_name"`
	Ratio           float64  `json:"model_ratio"`
	CompletionRatio float64  `json:"completion_ratio"`
	EndpointTypes   []string `json:"supported_endpoint_types"`
}

type modelOption struct {
	ID    string
	Label string
}

var (
	fallbackAgentRouterModels = []string{
		"deepseek-v4.1-flash",
		"gemini-4-neon",
		"gemini-4-neon1",
		"gemini-4-carbon",
		"gpt-6-astra",
		"gpt-5.6-sol",
		"glm-5.3",
	}
	fallbackAGYModels = []string{
		"gemini-4-neon-xhigh",
		"gemini-4-neon-high",
		"gemini-4-neon",
		"gemini-4-neon1",
		"gemini-4-carbon-high",
		"gemini-4-carbon",
		"gemini-4-hydrogen-high",
	}
	fallbackCodexModels = []string{
		"gpt-6.3-astra",
		"gpt-6-astra",
		"gpt-5.6-sol",
	}
)

func (m modelInfo) supportsEndpoint(kind string) bool {
	if len(m.EndpointTypes) == 0 {
		return true
	}
	for _, ep := range m.EndpointTypes {
		if strings.EqualFold(ep, kind) {
			return true
		}
	}
	return false
}

func formatModelRatio(ratio float64) string {
	if ratio <= 0 {
		return ""
	}
	return strconv.FormatFloat(ratio, 'f', -1, 64) + "x"
}

func (c *balanceClient) fetchModels(ctx context.Context, items []profile) ([]modelInfo, error) {
	var lastErr error
	for _, item := range items {
		scoped, err := c.withProfileProxy(item)
		if err != nil {
			lastErr = err
			continue
		}
		models, err := scoped.fetchPricingModels(ctx)
		if scoped != c {
			scoped.http.CloseIdleConnections()
		}
		if err == nil && len(models) > 0 {
			return models, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	if len(items) == 0 || items[0].ProxyURL != "" {
		models, err := c.fetchPricingModels(ctx)
		if err == nil && len(models) > 0 {
			return models, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func (c *balanceClient) fetchPricingModels(ctx context.Context) ([]modelInfo, error) {
	var raw []modelInfo
	if err := c.get(ctx, "/api/pricing", "", &raw); err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(raw))
	out := make([]modelInfo, 0, len(raw))
	for _, m := range raw {
		m.ID = strings.TrimSpace(m.ID)
		if m.ID == "" || validateModelName(m.ID) != nil {
			continue
		}
		key := strings.ToLower(m.ID)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, m)
	}
	slices.SortFunc(out, func(a, b modelInfo) int {
		return strings.Compare(strings.ToLower(a.ID), strings.ToLower(b.ID))
	})
	return out, nil
}

func modelsForRouter(router string, useAgentRouter bool, live []modelInfo, configModels []string) []modelOption {
	options := []modelOption{{ID: "", Label: "Default (from config)"}}
	seen := map[string]bool{"": true}

	add := func(id, badge string) {
		id = strings.TrimSpace(id)
		if id == "" || validateModelName(id) != nil {
			return
		}
		key := strings.ToLower(id)
		if seen[key] {
			return
		}
		seen[key] = true
		label := id
		if badge != "" {
			label = fmt.Sprintf("%s  (%s)", id, badge)
		}
		options = append(options, modelOption{ID: id, Label: label})
	}

	switch {
	case router == routerAGY && useAgentRouter:
		liveCount := 0
		for _, m := range live {
			if m.supportsEndpoint("gemini") {
				add(m.ID, formatModelRatio(m.Ratio))
				liveCount++
			}
		}
		for _, id := range fallbackAGYModels {
			badge := ""
			if liveCount == 0 {
				badge = "preset"
			}
			add(id, badge)
		}
	case router == routerAGY && !useAgentRouter:
		for _, id := range fallbackAGYModels {
			add(id, "")
		}
	case router == routerCodex && useAgentRouter:
		liveCount := 0
		for _, m := range live {
			if m.supportsEndpoint("openai") {
				add(m.ID, formatModelRatio(m.Ratio))
				liveCount++
			}
		}
		for _, id := range configModels {
			add(id, "config")
		}
		if liveCount == 0 {
			for _, id := range fallbackAgentRouterModels {
				add(id, "preset")
			}
		}
	default: // Codex direct (OpenAI)
		for _, id := range fallbackCodexModels {
			add(id, "")
		}
	}
	return options
}
