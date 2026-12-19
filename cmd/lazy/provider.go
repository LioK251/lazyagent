package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"
)

const (
	providerKey               = "model_provider"
	defaultAgentRouterBaseURL = "https://agentrouter.org/v1"

	legacyRouterAgentRouter = "AgentRouter"
	routerCodex             = "Codex"
	routerAGY               = "AGY"
)

func isValidRouter(name string) bool {
	return name == routerCodex || name == routerAGY
}

func parseRouterName(name string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "codex", "openai":
		return routerCodex, true
	case "agy", "antigravity":
		return routerAGY, true
	default:
		return "", false
	}
}

func nextRouter(current string) string {
	if current == routerAGY {
		return routerCodex
	}
	return routerAGY
}

var agentRouterAssignment = regexp.MustCompile(`^(model_provider|"model_provider"|'model_provider')[\t ]*=[\t ]*("AgentRouter"|'AgentRouter')[\t ]*(#[^\r\n]*)?\r?$`)

func codexConfigPath() (string, error) {
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return "", errors.New("could not locate the Codex home directory")
		}
		home = filepath.Join(userHome, ".codex")
	}
	return filepath.Join(home, "config.toml"), nil
}

func configuredProvider(data []byte) (string, bool, error) {
	var config map[string]any
	if toml.Unmarshal(data, &config) != nil {
		return "", false, errors.New("invalid TOML")
	}
	value, active := config[providerKey]
	name, stringValue := value.(string)
	if active && !stringValue {
		return "", false, errors.New("model_provider must be a string")
	}
	return name, active, nil
}

func providerStatus() string {
	path, err := codexConfigPath()
	if err != nil {
		return "Unknown"
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "Unknown"
	}
	name, active, err := configuredProvider(data)
	switch {
	case err != nil:
		return "Unknown"
	case !active || name == "openai":
		return "Codex"
	case name == "AgentRouter":
		return name
	default:
		return "Custom"
	}
}

func switchProvider(ctx context.Context) (string, error) {
	path, err := codexConfigPath()
	if err != nil {
		return "", err
	}
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("could not open Codex config %s", path)
	}
	var provider string
	err = withFileLock(ctx, target+".lazyagent.lock", func() error {
		info, err := os.Stat(target)
		if err != nil || !info.Mode().IsRegular() {
			return errors.New("could not read the config file")
		}
		data, err := os.ReadFile(target)
		if err != nil {
			return errors.New("could not read the config file")
		}
		updated, next, err := toggleProvider(data)
		if err != nil {
			return err
		}
		if err := atomicWrite(target, updated, info.Mode().Perm()); err != nil {
			return errors.New("could not save the config file")
		}
		provider = next
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("could not switch provider in %s: %w", path, err)
	}
	return provider, nil
}

func (u *ui) switchProvider(ctx context.Context) error {
	provider, err := switchProvider(ctx)
	if err != nil {
		return err
	}
	u.provider = provider
	return nil
}

// syncCodexProvider best-effort updates config.toml when toggling AgentRouter on or off.
func syncCodexProvider(ctx context.Context, useAgentRouter bool) {
	want := routerCodex
	if useAgentRouter {
		want = legacyRouterAgentRouter
	}
	current := providerStatus()
	if current == want || (current != legacyRouterAgentRouter && current != routerCodex) {
		return
	}
	_, _ = switchProvider(ctx)
}

func codexConfigModels() []string {
	path, err := codexConfigPath()
	if err != nil {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	var config map[string]any
	if toml.Unmarshal(data, &config) != nil {
		return nil
	}
	providers, ok := config["model_providers"].(map[string]any)
	if !ok {
		return nil
	}
	ar, ok := providers["AgentRouter"].(map[string]any)
	if !ok {
		return nil
	}
	modelsMap, ok := ar["models"].(map[string]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(modelsMap))
	for k := range modelsMap {
		if validateModelName(k) == nil {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

func toggleProvider(data []byte) ([]byte, string, error) {
	selected, active, err := configuredProvider(data)
	if err != nil {
		return nil, "", err
	}
	if active && selected != "AgentRouter" {
		return nil, "", errors.New("the top-level model_provider selects a different provider")
	}
	parser := unstable.Parser{KeepComments: true}
	parser.Reset(data)
	start, end := -1, -1
root:
	for parser.NextExpression() {
		expr := parser.Expression()
		var offset, length int
		switch expr.Kind {
		case unstable.Table, unstable.ArrayTable:
			break root
		case unstable.Comment:
			assignment := bytes.TrimLeft(expr.Data[1:], " \t")
			if !agentRouterAssignment.Match(assignment) {
				continue
			}
			offset = int(expr.Raw.Offset)
			length = len(expr.Data) - len(assignment)
		case unstable.KeyValue:
			key := expr.Key()
			key.Next()
			name := key.Node()
			if string(name.Data) != providerKey || key.Next() {
				continue
			}
			offset = int(name.Raw.Offset)
			line, _, _ := bytes.Cut(data[offset:], []byte{'\n'})
			if !agentRouterAssignment.Match(line) {
				return nil, "", errors.New("expected model_provider = \"AgentRouter\" on a single line")
			}
		default:
			continue
		}
		if start >= 0 {
			return nil, "", errors.New("multiple AgentRouter selectors")
		}
		start, end = offset, offset+length
	}
	if start < 0 {
		return nil, "", errors.New(`expected a top-level model_provider = "AgentRouter" line or its commented form`)
	}
	updated := make([]byte, 0, len(data)+1)
	updated = append(updated, data[:start]...)
	provider := "AgentRouter"
	if active {
		updated = append(updated, '#')
		provider = "Codex"
	}
	updated = append(updated, data[end:]...)
	next, nextActive, err := configuredProvider(updated)
	if err != nil || nextActive == active || (nextActive && next != "AgentRouter") {
		return nil, "", errors.New("could not change the top-level model_provider")
	}
	return updated, provider, nil
}

type agentRouterConfigStatus struct {
	ValidTOML         bool
	HasProvider       bool
	HasSelector       bool
	Active            bool
	HasOtherProvider  bool
	MissingProviderKV []string
}

func (s agentRouterConfigStatus) Ready() bool {
	return s.ValidTOML && s.HasProvider && s.HasSelector
}

func agentRouterBaseURL() string {
	path, err := codexConfigPath()
	if err != nil {
		return defaultAgentRouterBaseURL
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return defaultAgentRouterBaseURL
	}
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	var config map[string]any
	if toml.Unmarshal(data, &config) != nil {
		return defaultAgentRouterBaseURL
	}
	providers, ok := config["model_providers"].(map[string]any)
	if !ok {
		return defaultAgentRouterBaseURL
	}
	ar, ok := providers["AgentRouter"].(map[string]any)
	if !ok {
		return defaultAgentRouterBaseURL
	}
	if baseURL, ok := ar["base_url"].(string); ok {
		baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
		if parsed, err := url.Parse(baseURL); err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host != "" {
			host := strings.ToLower(parsed.Hostname())
			if host != "127.0.0.1" && host != "localhost" && host != "::1" {
				return baseURL
			}
		}
	}
	return defaultAgentRouterBaseURL
}

func checkAgentRouterConfig(data []byte) agentRouterConfigStatus {
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	var config map[string]any
	if toml.Unmarshal(data, &config) != nil {
		return agentRouterConfigStatus{}
	}
	status := agentRouterConfigStatus{ValidTOML: true}
	if value, ok := config[providerKey]; ok {
		if name, isStr := value.(string); isStr {
			if name == "AgentRouter" {
				status.HasSelector = true
				status.Active = true
			} else {
				status.HasOtherProvider = true
			}
		}
	}
	if !status.HasSelector {
		parser := unstable.Parser{KeepComments: true}
		parser.Reset(data)
	scan:
		for parser.NextExpression() {
			expr := parser.Expression()
			switch expr.Kind {
			case unstable.Table, unstable.ArrayTable:
				break scan
			case unstable.Comment:
				assignment := bytes.TrimLeft(expr.Data[1:], " \t")
				if agentRouterAssignment.Match(assignment) {
					status.HasSelector = true
					break scan
				}
			}
		}
	}
	providers, ok := config["model_providers"].(map[string]any)
	if ok {
		if ar, ok := providers["AgentRouter"].(map[string]any); ok {
			var missing []string
			if v, ok := ar["base_url"].(string); !ok || strings.TrimSpace(v) == "" {
				missing = append(missing, "base_url")
			}
			if v, ok := ar["env_key"].(string); !ok || v != keyEnvironment {
				missing = append(missing, "env_key")
			}
			if v, ok := ar["name"].(string); !ok || strings.TrimSpace(v) == "" {
				missing = append(missing, "name")
			}
			if v, ok := ar["wire_api"].(string); !ok || strings.TrimSpace(v) == "" {
				missing = append(missing, "wire_api")
			}
			status.MissingProviderKV = missing
			status.HasProvider = len(missing) == 0
		}
	}
	return status
}

func codexAgentRouterStatus() (string, agentRouterConfigStatus, bool) {
	path, err := codexConfigPath()
	if err != nil {
		return "", agentRouterConfigStatus{}, false
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return path, agentRouterConfigStatus{ValidTOML: true}, false
	}
	if err != nil {
		return path, agentRouterConfigStatus{}, false
	}
	return path, checkAgentRouterConfig(data), true
}

const defaultAgentRouterProviderBlock = `
[model_providers.AgentRouter]
base_url = "https://agentrouter.org/v1"
env_key = "CODEX_GATEWAY_API_KEY"
name = "AgentRouter"
wire_api = "responses"

[model_providers.AgentRouter.models]
"deepseek-v4.1-flash" = { name = "DeepSeek V4.1 Flash" }
"gemini-4-neon" = { name = "Gemini 4 Neon" }
"gemini-4-neon1" = { name = "Gemini 4 Neon 1" }
"gemini-4-carbon" = { name = "Gemini 4 Carbon" }
"gpt-6-astra" = { name = "GPT-6 Astra" }
"gpt-5.6-sol" = { name = "GPT-5.6 Sol" }
"glm-5.3" = { name = "GLM-5.3" }
`

func applyAgentRouterConfig(data []byte) ([]byte, error) {
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	var config map[string]any
	if len(bytes.TrimSpace(data)) == 0 {
		config = map[string]any{}
	} else if toml.Unmarshal(data, &config) != nil {
		return nil, errors.New("config.toml contains invalid TOML")
	}

	status := checkAgentRouterConfig(data)
	out := bytes.Clone(data)

	// If commented #model_provider = "AgentRouter" exists and no active provider, uncomment it.
	if status.HasSelector && !status.Active && !status.HasOtherProvider {
		if toggled, _, err := toggleProvider(out); err == nil {
			out = toggled
			status.Active = true
		}
	}

	var topDefaults []string
	if _, ok := config["model"]; !ok {
		topDefaults = append(topDefaults, `model = "gpt-6-astra"`)
	}
	if !status.HasSelector && !status.HasOtherProvider {
		topDefaults = append(topDefaults, `model_provider = "AgentRouter"`)
	}
	if _, ok := config["model_reasoning_effort"]; !ok {
		topDefaults = append(topDefaults, `model_reasoning_effort = "max"`)
	}
	if _, ok := config["service_tier"]; !ok {
		topDefaults = append(topDefaults, `service_tier = "default"`)
	}
	if _, ok := config["plan_mode_reasoning_effort"]; !ok {
		topDefaults = append(topDefaults, `plan_mode_reasoning_effort = "high"`)
	}
	if len(topDefaults) > 0 {
		prefix := strings.Join(topDefaults, "\n") + "\n"
		out = append([]byte(prefix), out...)
	}

	if !status.HasProvider {
		providers, _ := config["model_providers"].(map[string]any)
		_, hasAR := providers["AgentRouter"].(map[string]any)
		if !hasAR {
			if len(out) > 0 && !bytes.HasSuffix(out, []byte("\n")) {
				out = append(out, '\n')
			}
			out = append(out, []byte(defaultAgentRouterProviderBlock)...)
		} else {
			// Fill only missing required fields under [model_providers.AgentRouter] by appending a sub-section?
			// In TOML, redeclaring [model_providers.AgentRouter] is invalid, so we must insert inside the existing table.
			out = insertMissingProviderFields(out, status.MissingProviderKV)
		}
	}

	if !checkAgentRouterConfig(out).Ready() {
		return nil, errors.New("could not produce a valid AgentRouter config.toml")
	}
	return out, nil
}

var arTableHeader = regexp.MustCompile(`(?m)^[\t ]*\[[\t ]*model_providers\.AgentRouter[\t ]*\][\t ]*(#[^\r\n]*)?\r?$`)

func insertMissingProviderFields(data []byte, missing []string) []byte {
	loc := arTableHeader.FindIndex(data)
	if loc == nil {
		return data
	}
	defaults := map[string]string{
		"base_url": `base_url = "https://agentrouter.org/v1"`,
		"env_key":  `env_key = "CODEX_GATEWAY_API_KEY"`,
		"name":     `name = "AgentRouter"`,
		"wire_api": `wire_api = "responses"`,
	}
	var lines []string
	for _, key := range missing {
		if line, ok := defaults[key]; ok {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return data
	}
	insertAt := loc[1]
	if insertAt < len(data) && data[insertAt] == '\n' {
		insertAt++
	}
	insertion := strings.Join(lines, "\n") + "\n"
	updated := make([]byte, 0, len(data)+len(insertion))
	updated = append(updated, data[:insertAt]...)
	updated = append(updated, []byte(insertion)...)
	updated = append(updated, data[insertAt:]...)
	return updated
}

func ensureAgentRouterConfig(ctx context.Context) (string, error) {
	path, err := codexConfigPath()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return "", fmt.Errorf("could not create Codex config directory for %s", path)
	}
	target := path
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		target = resolved
	}
	err = withFileLock(ctx, target+".lazyagent.lock", func() error {
		mode := os.FileMode(0600)
		var data []byte
		if info, statErr := os.Stat(target); statErr == nil {
			if !info.Mode().IsRegular() {
				return errors.New("could not read the config file")
			}
			mode = info.Mode().Perm()
			data, err = os.ReadFile(target)
			if err != nil {
				return errors.New("could not read the config file")
			}
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return errors.New("could not read the config file")
		}
		updated, err := applyAgentRouterConfig(data)
		if err != nil {
			return err
		}
		if err := atomicWrite(target, updated, mode); err != nil {
			return errors.New("could not save the config file")
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("could not configure AgentRouter in %s: %w", path, err)
	}
	return path, nil
}
