package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	agyKeyEnvironment     = "GEMINI_API_KEY"
	agyBaseURLEnvironment = "GOOGLE_GEMINI_BASE_URL"
)

func agyConfigPath() (string, error) {
	home := os.Getenv("AGY_HOME")
	if home == "" {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return "", errors.New("could not locate the Antigravity CLI config directory")
		}
		home = filepath.Join(userHome, ".gemini", "antigravity-cli")
	}
	return filepath.Join(home, "agentrouter.json"), nil
}

type agyConfigStatus struct {
	ValidJSON bool
	Ready     bool
}

func checkAGYConfig(data []byte) agyConfigStatus {
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	if len(bytes.TrimSpace(data)) == 0 {
		return agyConfigStatus{ValidJSON: true}
	}
	var cfg map[string]any
	if json.Unmarshal(data, &cfg) != nil || cfg == nil {
		return agyConfigStatus{}
	}
	provider, _ := cfg["modelProvider"].(string)
	return agyConfigStatus{
		ValidJSON: true,
		Ready:     strings.EqualFold(strings.TrimSpace(provider), "gemini"),
	}
}

func agyAgentRouterStatus() (string, agyConfigStatus, bool) {
	path, err := agyConfigPath()
	if err != nil {
		return "", agyConfigStatus{}, false
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return path, agyConfigStatus{ValidJSON: true}, false
	}
	if err != nil {
		return path, agyConfigStatus{}, false
	}
	return path, checkAGYConfig(data), true
}

func applyAGYConfig(data []byte) ([]byte, error) {
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	cfg := map[string]any{}
	if len(bytes.TrimSpace(data)) > 0 {
		if json.Unmarshal(data, &cfg) != nil || cfg == nil {
			return nil, errors.New("agentrouter.json contains invalid JSON")
		}
	}
	cfg["modelProvider"] = "gemini"
	encoded, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(encoded, '\n'), nil
}

func ensureAGYConfig(ctx context.Context) (string, error) {
	path, err := agyConfigPath()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return "", fmt.Errorf("could not create Antigravity CLI config directory for %s", path)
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
				return errors.New("could not read the AGY config file")
			}
			mode = info.Mode().Perm()
			data, err = os.ReadFile(target)
			if err != nil {
				return errors.New("could not read the AGY config file")
			}
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return errors.New("could not read the AGY config file")
		}
		updated, err := applyAGYConfig(data)
		if err != nil {
			return err
		}
		if err := atomicWrite(target, updated, mode); err != nil {
			return errors.New("could not save the AGY config file")
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("could not configure AgentRouter for AGY in %s: %w", path, err)
	}
	return path, nil
}

func findAGY() (string, error) {
	isExecutable := func(path string) bool {
		info, err := os.Stat(path)
		return err == nil && info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode()&0111 != 0)
	}
	if runtime.GOOS == "windows" {
		// Prefer the real agy.exe over shim/agy.cmd wrappers that override GEMINI_API_KEY.
		if localAppData := os.Getenv("LOCALAPPDATA"); filepath.IsAbs(localAppData) {
			candidate := filepath.Join(localAppData, "agy", "bin", "agy.exe")
			if isExecutable(candidate) {
				return candidate, nil
			}
		}
		for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
			dir = strings.Trim(dir, `"`)
			if !filepath.IsAbs(dir) {
				continue
			}
			candidate := filepath.Join(dir, "agy.exe")
			if isExecutable(candidate) {
				return candidate, nil
			}
		}
		for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
			dir = strings.Trim(dir, `"`)
			if !filepath.IsAbs(dir) {
				continue
			}
			candidate := filepath.Join(dir, "agy.cmd")
			if isExecutable(candidate) {
				return candidate, nil
			}
		}
		return "", errors.New("AGY (agy.exe) was not found in PATH or %LOCALAPPDATA%\\agy\\bin; install Antigravity CLI, then restart your terminal")
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		dir = strings.Trim(dir, `"`)
		if !filepath.IsAbs(dir) {
			continue
		}
		candidate := filepath.Join(dir, "agy")
		if isExecutable(candidate) {
			return candidate, nil
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		candidate := filepath.Join(home, ".local", "bin", "agy")
		if isExecutable(candidate) {
			return candidate, nil
		}
	}
	return "", errors.New("AGY (agy) was not found in PATH; install Antigravity CLI, then restart your terminal")
}

func agyCommand(path, apiKey, baseURL, settingsPath, model string, extraArgs ...string) (*exec.Cmd, error) {
	if err := validateKey(apiKey); err != nil {
		return nil, err
	}
	args := make([]string, 0, len(extraArgs)+4)
	if settingsPath != "" {
		args = append(args, "--settings", settingsPath)
	}
	if model != "" {
		if err := validateModelName(model); err != nil {
			return nil, err
		}
		args = append(args, "--model", model)
	}
	args = append(args, extraArgs...)
	cmd := exec.Command(path, args...)
	env := replaceEnv(os.Environ(), agyKeyEnvironment, apiKey)
	if baseURL != "" {
		env = replaceEnv(env, agyBaseURLEnvironment, strings.TrimRight(baseURL, "/"))
	}
	cmd.Env = env
	return cmd, nil
}

func agyDirectCommand(path, model string, extraArgs ...string) (*exec.Cmd, error) {
	args := make([]string, 0, len(extraArgs)+2)
	if model != "" {
		if err := validateModelName(model); err != nil {
			return nil, err
		}
		args = append(args, "--model", model)
	}
	args = append(args, extraArgs...)
	cmd := exec.Command(path, args...)
	// Strip AgentRouter/Gemini API overrides so AGY uses its default Google account session.
	env := removeEnv(removeEnv(os.Environ(), agyKeyEnvironment), agyBaseURLEnvironment)
	cmd.Env = env
	return cmd, nil
}
