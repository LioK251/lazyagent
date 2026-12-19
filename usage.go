package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const nativeUsageTimeout = 8 * time.Second

type nativeUsageReady struct {
	router string
	status string
}

type codexRateLimitWindow struct {
	UsedPercent        *float64 `json:"usedPercent"`
	WindowDurationMins int      `json:"windowDurationMins"`
	ResetsAt           int64    `json:"resetsAt"`
}

type codexRateLimits struct {
	PlanType  string                `json:"planType"`
	Primary   *codexRateLimitWindow `json:"primary"`
	Secondary *codexRateLimitWindow `json:"secondary"`
}

func fetchNativeUsage(ctx context.Context, router string) string {
	ctx, cancel := context.WithTimeout(ctx, nativeUsageTimeout)
	defer cancel()
	if router == routerAGY {
		return fetchAGYUsage(ctx)
	}
	return fetchCodexUsage(ctx)
}

func codexExecCommand(ctx context.Context, path string, args ...string) (*exec.Cmd, error) {
	if runtime.GOOS == "windows" && strings.EqualFold(filepath.Ext(path), ".cmd") {
		cmd, err := codexCommand(path, "placeholder-not-used", args...)
		if err != nil {
			return nil, err
		}
		// Attach context cancellation by rebuilding with CommandContext while preserving SysProcAttr and Env.
		ctxCmd := exec.CommandContext(ctx, cmd.Path)
		ctxCmd.SysProcAttr = cmd.SysProcAttr
		ctxCmd.Env = removeEnv(cmd.Env, keyEnvironment)
		return ctxCmd, nil
	}
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = removeEnv(os.Environ(), keyEnvironment)
	return cmd, nil
}

func fetchCodexUsage(ctx context.Context) string {
	path, err := findCodex()
	if err != nil {
		return "Codex not installed"
	}
	rl, err := fetchCodexRateLimitsRPC(ctx, path)
	if err == nil && rl != nil {
		if formatted := formatCodexRateLimits(rl, time.Now()); formatted != "" {
			return formatted
		}
	}
	if err != nil {
		lower := strings.ToLower(err.Error())
		if strings.Contains(lower, "not logged in") || strings.Contains(lower, "unauthorized") || strings.Contains(lower, "sign in") || strings.Contains(lower, "auth") {
			return "not signed in (run codex login)"
		}
	}
	// Fall back to `codex login status` so the user at least sees auth state.
	cmd, cmdErr := codexExecCommand(ctx, path, "login", "status")
	if cmdErr != nil {
		return "usage unavailable"
	}
	out, runErr := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if runErr != nil {
		if strings.Contains(strings.ToLower(text), "not logged in") {
			return "not signed in (run codex login)"
		}
		return "usage unavailable"
	}
	if text == "" {
		return "signed in"
	}
	firstLine, _, _ := strings.Cut(text, "\n")
	return strings.TrimSpace(firstLine)
}

func fetchCodexRateLimitsRPC(ctx context.Context, path string) (*codexRateLimits, error) {
	cmd, err := codexExecCommand(ctx, path, "app-server", "--stdio", "-c", "model_provider=openai")
	if err != nil {
		return nil, err
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	defer func() {
		_ = stdin.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()

	initReq := `{"id":1,"method":"initialize","params":{"clientInfo":{"name":"lazyagent","version":"1.0.0"}}}` + "\n"
	if _, err := stdin.Write([]byte(initReq)); err != nil {
		return nil, err
	}

	type rpcResult struct {
		rl  *codexRateLimits
		err error
	}
	done := make(chan rpcResult, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
		sentRead := false
		for scanner.Scan() {
			line := bytes.TrimSpace(scanner.Bytes())
			if len(line) == 0 || line[0] != '{' {
				continue
			}
			var msg struct {
				ID     *int            `json:"id"`
				Result json.RawMessage `json:"result"`
				Error  *struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			if json.Unmarshal(line, &msg) != nil || msg.ID == nil {
				continue
			}
			if *msg.ID == 1 && !sentRead {
				if msg.Error != nil {
					done <- rpcResult{err: errors.New(msg.Error.Message)}
					return
				}
				sentRead = true
				readReq := `{"method":"initialized","params":{}}` + "\n" + `{"id":2,"method":"account/rateLimits/read","params":{}}` + "\n"
				if _, werr := stdin.Write([]byte(readReq)); werr != nil {
					done <- rpcResult{err: werr}
					return
				}
				continue
			}
			if *msg.ID == 2 {
				if msg.Error != nil {
					done <- rpcResult{err: errors.New(msg.Error.Message)}
					return
				}
				rl, perr := parseCodexRateLimitsRPCResult(msg.Result)
				done <- rpcResult{rl: rl, err: perr}
				return
			}
		}
		if serr := scanner.Err(); serr != nil {
			done <- rpcResult{err: serr}
			return
		}
		done <- rpcResult{err: errors.New("app-server exited before returning rate limits")}
	}()

	select {
	case res := <-done:
		return res.rl, res.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func parseCodexRateLimitsRPCResult(raw []byte) (*codexRateLimits, error) {
	var payload struct {
		RateLimits          *codexRateLimits            `json:"rateLimits"`
		RateLimitsByLimitID map[string]*codexRateLimits `json:"rateLimitsByLimitId"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	if payload.RateLimits != nil && (payload.RateLimits.Primary != nil || payload.RateLimits.Secondary != nil) {
		return payload.RateLimits, nil
	}
	if rl := payload.RateLimitsByLimitID["codex"]; rl != nil {
		return rl, nil
	}
	for _, rl := range payload.RateLimitsByLimitID {
		if rl != nil {
			return rl, nil
		}
	}
	return nil, errors.New("no rate limits in response")
}

func formatWindowLabel(minutes int) string {
	switch {
	case minutes <= 0:
		return ""
	case minutes >= 1440 && minutes%1440 == 0:
		return fmt.Sprintf("%dd", minutes/1440)
	case minutes >= 60 && minutes%60 == 0:
		return fmt.Sprintf("%dh", minutes/60)
	default:
		return fmt.Sprintf("%dm", minutes)
	}
}

func formatResetCountdown(resetsAt int64, now time.Time) string {
	if resetsAt <= 0 {
		return ""
	}
	d := time.Unix(resetsAt, 0).Sub(now)
	if d <= 0 {
		return ""
	}
	totalMins := int(math.Ceil(d.Minutes()))
	if totalMins < 60 {
		return fmt.Sprintf("%dm", totalMins)
	}
	hours := totalMins / 60
	mins := totalMins % 60
	if hours >= 24 {
		days := hours / 24
		remHours := hours % 24
		if remHours == 0 {
			return fmt.Sprintf("%dd", days)
		}
		return fmt.Sprintf("%dd%dh", days, remHours)
	}
	if mins == 0 {
		return fmt.Sprintf("%dh", hours)
	}
	return fmt.Sprintf("%dh%dm", hours, mins)
}

func formatWindowRemaining(w *codexRateLimitWindow, now time.Time) string {
	if w == nil || w.UsedPercent == nil {
		return ""
	}
	left := 100.0 - *w.UsedPercent
	if w.ResetsAt > 0 && now.Unix() >= w.ResetsAt {
		left = 100.0
	}
	left = max(0, min(100, left))
	label := formatWindowLabel(w.WindowDurationMins)
	pct := int(math.Round(left))
	reset := ""
	if pct == 0 {
		if cd := formatResetCountdown(w.ResetsAt, now); cd != "" {
			reset = " (" + cd + ")"
		}
	}
	if label == "" {
		return fmt.Sprintf("%d%% left%s", pct, reset)
	}
	return fmt.Sprintf("%s %d%%%s", label, pct, reset)
}

func formatCodexRateLimits(rl *codexRateLimits, now time.Time) string {
	if rl == nil {
		return ""
	}
	var parts []string
	if plan := strings.TrimSpace(rl.PlanType); plan != "" {
		parts = append(parts, strings.ToUpper(plan[:1])+strings.ToLower(plan[1:]))
	}
	if p := formatWindowRemaining(rl.Primary, now); p != "" {
		parts = append(parts, p)
	}
	if s := formatWindowRemaining(rl.Secondary, now); s != "" {
		parts = append(parts, s)
	}
	return strings.Join(parts, " · ")
}

func fetchAGYUsage(ctx context.Context) string {
	path, err := findAGY()
	if err != nil {
		return "AGY not installed"
	}
	cmd := exec.CommandContext(ctx, path, "usage", "--json")
	cmd.Env = removeEnv(removeEnv(os.Environ(), agyKeyEnvironment), agyBaseURLEnvironment)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	if err != nil {
		combined := strings.ToLower(stdout.String() + "\n" + stderr.String())
		if strings.Contains(combined, "sign in") || strings.Contains(combined, "not signed in") {
			return "not signed in (run agy login)"
		}
		if ctx.Err() != nil {
			return "usage check timed out"
		}
		return "usage unavailable"
	}
	if summary := parseAGYUsageOutput(stdout.Bytes()); summary != "" {
		return summary
	}
	return "signed in"
}

func parseAGYUsageOutput(data []byte) string {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return ""
	}
	// Try structured JSON first.
	var generic any
	if json.Unmarshal(trimmed, &generic) == nil {
		if summary := summarizeAGYUsageJSON(generic); summary != "" {
			return summary
		}
	}
	// Fall back to compacting non-empty plain text lines.
	var parts []string
	for _, line := range strings.Split(string(trimmed), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "Fetching") || strings.HasPrefix(line, "{") || strings.HasPrefix(line, "}") {
			continue
		}
		line = strings.Join(strings.Fields(line), " ")
		parts = append(parts, line)
		if len(parts) == 2 {
			break
		}
	}
	summary := strings.Join(parts, " · ")
	if len(summary) > 56 {
		summary = summary[:53] + "..."
	}
	return summary
}

func summarizeAGYUsageJSON(v any) string {
	var parts []string
	switch node := v.(type) {
	case map[string]any:
		for _, key := range []string{"plan", "planName", "plan_name", "tier"} {
			if s, ok := node[key].(string); ok && strings.TrimSpace(s) != "" {
				parts = append(parts, strings.TrimSpace(s))
				break
			}
		}
		for _, listKey := range []string{"quotas", "limits", "models", "groups", "buckets", "items"} {
			if arr, ok := node[listKey].([]any); ok {
				parts = append(parts, extractAGYQuotaItems(arr)...)
				break
			}
		}
		if len(parts) == 0 {
			if item := formatAGYQuotaMap(node); item != "" {
				parts = append(parts, item)
			}
		}
	case []any:
		parts = append(parts, extractAGYQuotaItems(node)...)
	}
	if len(parts) > 3 {
		parts = parts[:3]
	}
	return strings.Join(parts, " · ")
}

func extractAGYQuotaItems(arr []any) []string {
	var parts []string
	for _, raw := range arr {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if s := formatAGYQuotaMap(m); s != "" {
			parts = append(parts, s)
			if len(parts) == 2 {
				break
			}
		}
	}
	return parts
}

func formatAGYQuotaMap(m map[string]any) string {
	name := ""
	for _, k := range []string{"label", "group", "model", "name", "window", "limit"} {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			name = strings.TrimSpace(s)
			break
		}
	}
	pct := -1
	for _, k := range []string{"remainingPercent", "remaining_percent", "remainingPercentage", "remaining_percentage", "remainingFraction", "remaining_fraction"} {
		if f, ok := m[k].(float64); ok {
			if strings.Contains(strings.ToLower(k), "fraction") && f <= 1.0 {
				f *= 100
			}
			pct = int(math.Round(max(0, min(100, f))))
			break
		}
	}
	if pct < 0 {
		for _, k := range []string{"usedPercent", "used_percent", "usedPercentage", "used_percentage"} {
			if f, ok := m[k].(float64); ok {
				pct = int(math.Round(max(0, min(100, 100-f))))
				break
			}
		}
	}
	if pct < 0 {
		return ""
	}
	if name == "" {
		return fmt.Sprintf("%d%% left", pct)
	}
	if len(name) > 16 {
		name = name[:16]
	}
	return fmt.Sprintf("%s %d%%", name, pct)
}
