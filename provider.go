package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"
)

const providerKey = "model_provider"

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
	u.notify(ctx, "Provider switched to "+provider+" for the next Codex launch.")
	return nil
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
