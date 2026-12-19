package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const maxStoreSize = 1 << 20

var (
	errCorruptStore   = errors.New("the store is damaged or its keys cannot be decrypted by this user; the original profiles.json has been preserved")
	errProfileChanged = errors.New("the profile changed in another window; please try again")
	errNoProfile      = errors.New("profile not found; use lazy list or lazy add")
)

type profile struct {
	Name          string `json:"name"`
	EncryptedKey  string `json:"encrypted_key"`
	ConsoleToken  string `json:"encrypted_console_token,omitempty"`
	ConsoleUserID int64  `json:"console_user_id,omitempty"`
	ProxyURL      string `json:"encrypted_proxy_url,omitempty"`
	LoginUsername string `json:"login_username,omitempty"`
	LoginPassword string `json:"encrypted_login_password,omitempty"`
}

type profiles struct {
	Version      int               `json:"version"`
	Last         string            `json:"last_selected,omitempty"`
	AutoFailover *bool             `json:"auto_failover,omitempty"`
	AgentRouter  *bool             `json:"agent_router,omitempty"`
	Router       string            `json:"router,omitempty"`
	Models       map[string]string `json:"models,omitempty"`
	Profiles     []profile         `json:"profiles"`
}

func (p profiles) failoverEnabled() bool {
	return p.AutoFailover == nil || *p.AutoFailover
}

func (p profiles) activeRouter() string {
	if p.Router == routerAGY {
		return routerAGY
	}
	return routerCodex
}

func (p profiles) useAgentRouter() bool {
	if p.AgentRouter != nil {
		return *p.AgentRouter
	}
	if p.Router == legacyRouterAgentRouter {
		return true
	}
	return providerStatus() == legacyRouterAgentRouter
}

func modelSlotKey(router string, useAgentRouter bool) string {
	if router != routerAGY {
		router = routerCodex
	}
	if useAgentRouter {
		return router + "+AgentRouter"
	}
	return router
}

func (p profiles) modelFor(router string, useAgentRouter bool) string {
	if p.Models == nil {
		return ""
	}
	key := modelSlotKey(router, useAgentRouter)
	if v, ok := p.Models[key]; ok {
		return v
	}
	// Backward compatibility with previous per-router keys.
	if router == routerCodex && useAgentRouter {
		return p.Models[legacyRouterAgentRouter]
	}
	if router == routerAGY && useAgentRouter {
		return p.Models[routerAGY]
	}
	return ""
}

func isValidModelSlotKey(key string) bool {
	switch key {
	case routerCodex, routerAGY, legacyRouterAgentRouter,
		routerCodex + "+AgentRouter", routerAGY + "+AgentRouter":
		return true
	default:
		return false
	}
}

func validateModelName(model string) error {
	if len(model) == 0 || len(model) > 128 {
		return errors.New("model names must contain 1–128 characters")
	}
	for _, c := range []byte(model) {
		if c < 33 || c > 126 {
			return errors.New("model names must contain only printable ASCII characters without spaces")
		}
	}
	return nil
}

type store struct{ path string }

func validateName(name string) error {
	if name != strings.TrimSpace(name) || name == "" || utf8.RuneCountInString(name) > 64 || !utf8.ValidString(name) {
		return errors.New("names must contain 1–64 characters with no leading or trailing spaces")
	}
	for _, r := range name {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
			return errors.New("names cannot contain control characters")
		}
	}
	return nil
}

func validateKey(key string) error {
	if len(key) == 0 || len(key) > 4096 {
		return errors.New("keys must contain 1–4096 characters")
	}
	for _, c := range []byte(key) {
		if c < 33 || c > 126 {
			return errors.New("keys must contain only printable ASCII characters without spaces")
		}
	}
	return nil
}

func validateLogin(username, password string, userID int64) error {
	if username == "" && password == "" {
		return nil
	}
	if userID <= 0 {
		return errors.New("set up account balance with lazy account <name> before enabling daily bonus login")
	}
	if err := validateLoginUsername(username); err != nil {
		return err
	}
	return validateLoginPassword(password)
}

func validateLoginUsername(username string) error {
	if username == "" || len(username) > 4096 || !utf8.ValidString(username) || username != strings.TrimSpace(username) || strings.IndexFunc(username, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
		return errors.New("enter an AgentRouter username without surrounding spaces or control characters, up to 4096 bytes")
	}
	return nil
}

func validateLoginPassword(password string) error {
	if password == "" || len(password) > 4096 || !utf8.ValidString(password) || strings.IndexFunc(password, unicode.IsControl) >= 0 {
		return errors.New("enter an AgentRouter password without control characters, up to 4096 bytes")
	}
	return nil
}

func (p profiles) find(name string) int {
	for i, item := range p.Profiles {
		if strings.EqualFold(item.Name, name) {
			return i
		}
	}
	return -1
}

func (p profile) decrypt() ([]byte, error) {
	return decryptKey(p.EncryptedKey)
}

func withFileLock(ctx context.Context, path string, action func() error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return errors.New("could not open the lazyagent data directory")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return errors.New("could not open the lazyagent lock file")
	}
	defer f.Close()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		locked, err := tryFileLock(f)
		if err != nil {
			return errors.New("could not lock the lazyagent data file")
		}
		if locked {
			break
		}
		select {
		case <-ctx.Done():
			return errors.New("the store is busy in another window; please try again")
		case <-time.After(25 * time.Millisecond):
		}
	}
	defer unlockFile(f)
	if err := ctx.Err(); err != nil {
		return err
	}
	return action()
}

func (s store) read() (profiles, error) {
	p := profiles{Version: 1, Profiles: []profile{}}
	f, err := os.Open(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return p, nil
	}
	if err != nil {
		return p, errors.New("could not read profiles.json; the file has not been changed")
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxStoreSize+1))
	if err != nil {
		return p, errors.New("could not read profiles.json; the file has not been changed")
	}
	if len(data) > maxStoreSize {
		return p, errCorruptStore
	}
	// Decode into a zero value so missing fields cannot look like a new store.
	p = profiles{}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if dec.Decode(&p) != nil || dec.Decode(new(any)) != io.EOF || p.Version != 1 || p.Profiles == nil {
		return profiles{}, errCorruptStore
	}
	for i, item := range p.Profiles {
		if validateName(item.Name) != nil || p.find(item.Name) != i {
			return profiles{}, errCorruptStore
		}
		secret, err := item.decrypt()
		clear(secret)
		if err != nil {
			return profiles{}, errCorruptStore
		}
		if (item.ConsoleToken == "") != (item.ConsoleUserID == 0) || item.ConsoleUserID < 0 {
			return profiles{}, errCorruptStore
		}
		if item.ConsoleToken != "" {
			token, err := decryptKey(item.ConsoleToken)
			clear(token)
			if err != nil {
				return profiles{}, errCorruptStore
			}
		}
		password := []byte(nil)
		if item.LoginPassword != "" {
			password, err = decryptSecret(item.LoginPassword)
			if err != nil {
				clear(password)
				return profiles{}, errCorruptStore
			}
		}
		err = validateLogin(item.LoginUsername, string(password), item.ConsoleUserID)
		clear(password)
		if err != nil {
			return profiles{}, errCorruptStore
		}
		if _, err := item.proxy(); err != nil {
			return profiles{}, errCorruptStore
		}
	}
	if p.Last != "" && p.find(p.Last) < 0 {
		return profiles{}, errCorruptStore
	}
	if p.Router != "" && !isValidRouter(p.Router) && p.Router != legacyRouterAgentRouter {
		return profiles{}, errCorruptStore
	}
	for key, model := range p.Models {
		if !isValidModelSlotKey(key) || (model != "" && validateModelName(model) != nil) {
			return profiles{}, errCorruptStore
		}
	}
	return p, nil
}

func (s store) load(ctx context.Context) (profiles, error) {
	var p profiles
	err := withFileLock(ctx, s.path+".lock", func() (err error) {
		p, err = s.read()
		return err
	})
	return p, err
}

func atomicWrite(path string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".lazyagent-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(mode); err != nil {
		f.Close()
		return err
	}
	if _, err = f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return replaceFile(f.Name(), path)
}

func (s store) update(ctx context.Context, action func(*profiles) error) error {
	return withFileLock(ctx, s.path+".lock", func() error {
		p, err := s.read()
		if err != nil {
			return err
		}
		if err = action(&p); err != nil {
			return err
		}
		data, err := json.MarshalIndent(p, "", "  ")
		if err != nil || len(data)+1 > maxStoreSize {
			return errors.New("the store is too large; the file has not been changed")
		}
		if atomicWrite(s.path, append(data, '\n'), 0600) != nil {
			return errors.New("could not save profiles.json; the previous file has been preserved")
		}
		return nil
	})
}

func (s store) save(ctx context.Context, name, key string, previous *profile) error {
	if err := validateName(name); err != nil {
		return err
	}
	encrypted, err := encryptKey(key)
	if err != nil {
		return err
	}
	return s.update(ctx, func(p *profiles) error {
		i := p.find(name)
		if previous == nil {
			if i >= 0 {
				return errProfileChanged
			}
			p.Profiles = append(p.Profiles, profile{Name: name, EncryptedKey: encrypted})
		} else {
			if i < 0 || p.Profiles[i] != *previous {
				return errProfileChanged
			}
			p.Profiles[i].EncryptedKey = encrypted
		}
		return nil
	})
}

func (s store) remove(ctx context.Context, previous profile) error {
	return s.update(ctx, func(p *profiles) error {
		i := p.find(previous.Name)
		if i < 0 || p.Profiles[i] != previous {
			return errProfileChanged
		}
		p.Profiles = append(p.Profiles[:i], p.Profiles[i+1:]...)
		if strings.EqualFold(p.Last, previous.Name) {
			p.Last = ""
		}
		return nil
	})
}

func (s store) setAccount(ctx context.Context, previous profile, userID int64, token string) error {
	if userID <= 0 {
		return errors.New("console user ID must be a positive integer")
	}
	encrypted, err := encryptKey(token)
	if err != nil {
		return err
	}
	return s.update(ctx, func(p *profiles) error {
		i := p.find(previous.Name)
		if i < 0 || p.Profiles[i] != previous {
			return errProfileChanged
		}
		p.Profiles[i].ConsoleToken = encrypted
		if p.Profiles[i].ConsoleUserID != userID {
			p.Profiles[i].LoginUsername, p.Profiles[i].LoginPassword = "", ""
		}
		p.Profiles[i].ConsoleUserID = userID
		return nil
	})
}

func (s store) setLogin(ctx context.Context, previous profile, username, password string) error {
	if err := validateLogin(username, password, previous.ConsoleUserID); err != nil {
		return err
	}
	encrypted := ""
	if password != "" {
		var err error
		encrypted, err = encryptSecret(password)
		if err != nil {
			return err
		}
	}
	return s.update(ctx, func(p *profiles) error {
		i := p.find(previous.Name)
		if i < 0 || p.Profiles[i] != previous {
			return errProfileChanged
		}
		p.Profiles[i].LoginUsername, p.Profiles[i].LoginPassword = username, encrypted
		return nil
	})
}

func (s store) toggleAutoFailover(ctx context.Context) (bool, error) {
	var next bool
	err := s.update(ctx, func(p *profiles) error {
		next = !p.failoverEnabled()
		p.AutoFailover = &next
		return nil
	})
	return next, err
}

func (s store) setRouter(ctx context.Context, router string) error {
	if !isValidRouter(router) {
		return errors.New("unknown router; choose Codex or AGY")
	}
	return s.update(ctx, func(p *profiles) error {
		p.Router = router
		return nil
	})
}

func (s store) setAgentRouter(ctx context.Context, enabled bool) error {
	return s.update(ctx, func(p *profiles) error {
		v := enabled
		p.AgentRouter = &v
		if p.Router == legacyRouterAgentRouter {
			p.Router = routerCodex
		}
		return nil
	})
}

func (s store) toggleAgentRouter(ctx context.Context) (bool, error) {
	var next bool
	err := s.update(ctx, func(p *profiles) error {
		next = !p.useAgentRouter()
		v := next
		p.AgentRouter = &v
		if p.Router == legacyRouterAgentRouter {
			p.Router = routerCodex
		}
		return nil
	})
	return next, err
}

func (s store) setModel(ctx context.Context, router string, useAgentRouter bool, model string) error {
	if !isValidRouter(router) {
		return errors.New("unknown router; choose Codex or AGY")
	}
	if model != "" {
		if err := validateModelName(model); err != nil {
			return err
		}
	}
	key := modelSlotKey(router, useAgentRouter)
	return s.update(ctx, func(p *profiles) error {
		if model == "" {
			delete(p.Models, key)
			if router == routerCodex && useAgentRouter {
				delete(p.Models, legacyRouterAgentRouter)
			}
			if len(p.Models) == 0 {
				p.Models = nil
			}
			return nil
		}
		if p.Models == nil {
			p.Models = make(map[string]string)
		}
		p.Models[key] = model
		if router == routerCodex && useAgentRouter {
			delete(p.Models, legacyRouterAgentRouter)
		}
		return nil
	})
}

func (s store) selectProfile(ctx context.Context, name string) (profile, error) {
	var selected profile
	err := s.update(ctx, func(p *profiles) error {
		if name == "" {
			name = p.Last
			if name == "" {
				return errors.New("no profile has been selected yet; use lazy or lazy run <name>")
			}
		}
		i := p.find(name)
		if i < 0 {
			return errNoProfile
		}
		selected = p.Profiles[i]
		p.Last = selected.Name
		return nil
	})
	return selected, err
}
