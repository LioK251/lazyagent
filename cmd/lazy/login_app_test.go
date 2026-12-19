package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"math/big"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

func savedLoginProfile(t *testing.T) (store, profile) {
	t.Helper()
	s := testStore(t)
	item := loginProfile(t)
	if err := s.update(t.Context(), func(p *profiles) error {
		p.Profiles = append(p.Profiles, item)
		p.Last = item.Name
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return s, item
}

func loginAndBalanceTransport(t *testing.T, calls *atomic.Int32, rejected bool) roundTripFunc {
	t.Helper()
	return func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/api/user/login":
			calls.Add(1)
			if rejected {
				return apiResponse(200, `{"success":false,"message":"synthetic password"}`), nil
			}
			return apiResponse(200, `{"success":true,"data":{"id":42,"checked_in":true}}`), nil
		case "/api/status":
			return apiResponse(200, `{"success":true,"data":{"quota_per_unit":500000}}`), nil
		case "/api/user/self":
			if calls.Load() == 0 {
				t.Error("balance was read before bonus login")
			}
			return apiResponse(200, `{"success":true,"data":{"quota":1500000}}`), nil
		default:
			return apiResponse(200, `{"code":true,"data":{"total_available":500000,"unlimited_quota":false}}`), nil
		}
	}
}

func TestAutomaticLoginCachesCompletedAttempts(t *testing.T) {
	for _, rejected := range []bool{false, true} {
		item := loginProfile(t)
		client := newBalanceClient()
		var calls atomic.Int32
		client.http.Transport = loginAndBalanceTransport(t, &calls, rejected)
		a := &app{client: client, balances: map[string]cachedBalance{item.Name: {profile: item}}}
		for range 2 {
			attempt := a.tryLogin(t.Context(), item)
			if (attempt.err != nil) != rejected || strings.Contains(attempt.message(), "synthetic password") {
				t.Fatal("incorrect or unredacted attempt")
			}
		}
		if calls.Load() != 1 || a.pendingLogin(item) {
			t.Fatal("completed login was repeated")
		}
		if _, exists := a.balances[item.Name]; exists != rejected {
			t.Fatal("login success did not invalidate balance, or failure discarded it")
		}
		item.LoginPassword, _ = encryptSecret("changed-password")
		if !a.pendingLogin(item) {
			t.Fatal("changed login credentials reused old attempt")
		}
	}
}

func TestMenuLoginRefreshesSelectedBalance(t *testing.T) {
	item := loginProfile(t)
	other := fakeProfile(t, "other")
	p := profiles{Last: item.Name, Profiles: []profile{item, other}}
	var calls atomic.Int32
	client := newBalanceClient()
	client.http.Transport = loginAndBalanceTransport(t, &calls, false)
	a := &app{client: client, ui: &ui{input: os.Stdin, output: io.Discard, width: 76}, balances: map[string]cachedBalance{item.Name: {item, balanceResult{Name: item.Name, Account: big.NewRat(500000, 1)}, big.NewRat(500000, 1)}}}
	a.refreshHeader(p)
	m := a.newMenu(t.Context(), p, []choice{{item.Name, 0}, {other.Name, 1}, {"Add key", -1}}, 0)
	m.startup = a.startLogins(t.Context(), p.Profiles)
	var run func(tea.Cmd)
	run = func(cmd tea.Cmd) {
		if cmd == nil {
			return
		}
		switch msg := cmd().(type) {
		case tea.BatchMsg:
			for _, next := range msg {
				run(next)
			}
		case *loginBatch, balancesReady:
			updated, next := m.Update(msg)
			m = updated.(menuModel)
			run(next)
		}
	}
	run(m.Init())
	if calls.Load() != 1 || !strings.Contains(m.View().Content, "Bonus collected") || !strings.Contains(m.View().Content, "work * 3.00 USD") {
		t.Fatal("menu did not show login and refreshed account balance")
	}
	if len(a.balances) != 2 {
		t.Fatal("login prevented other profiles' balance checks")
	}
	run(m.Init())
	if calls.Load() != 1 {
		t.Fatal("menu repeated the selected account login")
	}
}

func TestMenuCanSubmitWhileLoginPending(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	item := loginProfile(t)
	client := newBalanceClient()
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		select {
		case <-release:
			return apiResponse(200, `{"success":true,"data":{"id":42,"checked_in":true}}`), nil
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	})
	a := &app{client: client, ui: &ui{input: os.Stdin, output: io.Discard, width: 76}}
	m := a.newMenu(ctx, profiles{Profiles: []profile{item}}, []choice{{item.Name, 0}, {"Add key", -1}}, 0)
	m.startup = a.startLogins(t.Context(), m.profiles.Profiles)
	program := tea.NewProgram(m, tea.WithContext(ctx), tea.WithInput(nil), tea.WithOutput(io.Discard), tea.WithoutRenderer())
	done := make(chan error, 1)
	go func() { _, err := program.Run(); done <- err }()
	select {
	case <-started:
	case <-time.After(time.Second):
		program.Kill()
		t.Fatal("menu login did not start")
	}
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		program.Kill()
		t.Fatal("login blocked menu submission")
	}
	cancel()
	close(release)
	if err := m.startup.wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	a.finishLogins(m.startup)
	if attempt := a.tryLogin(t.Context(), item); attempt.err != nil || calls.Load() != 1 {
		t.Fatal("closing the form interrupted or duplicated the startup login", attempt.err)
	}
}

func TestPlainMenuLogsInBeforeDisplay(t *testing.T) {
	s, _ := savedLoginProfile(t)
	var output bytes.Buffer
	var calls atomic.Int32
	client := newBalanceClient()
	client.http.Transport = loginAndBalanceTransport(t, &calls, false)
	a := &app{store: s, client: client, ui: &ui{plain: true, input: os.Stdin, output: &output, reader: bufio.NewReader(strings.NewReader("0\n"))}}
	_, err := a.menu(t.Context())
	if !errors.Is(err, errAborted) || calls.Load() != 1 || !strings.Contains(output.String(), "work * 3.00 USD") || !strings.Contains(output.String(), "Set up daily bonus") {
		t.Fatal("plain menu did not log in, refresh balance, and display setup action", err)
	}
}

func TestPlainStartupAttemptsEveryConfiguredProfileOnce(t *testing.T) {
	s, first := savedLoginProfile(t)
	second := first
	second.Name, second.LoginUsername = "second", "reject-me"
	third := fakeProfile(t, "no login")
	if err := s.update(t.Context(), func(p *profiles) error {
		p.Profiles = append(p.Profiles, second, third)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	client := newBalanceClient()
	balances := loginAndBalanceTransport(t, &calls, false)
	client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/api/user/login" {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			if bytes.Contains(body, []byte(`"reject-me"`)) {
				calls.Add(1)
				return apiResponse(200, `{"success":false,"message":"rejected"}`), nil
			}
		}
		return balances.RoundTrip(r)
	})
	var output bytes.Buffer
	a := &app{store: s, client: client, ui: &ui{plain: true, input: os.Stdin, output: &output, reader: bufio.NewReader(strings.NewReader("4\n0\n0\n"))}}
	_, err := a.menu(t.Context())
	if !errors.Is(err, errAborted) || calls.Load() != 2 || len(a.logins) != 2 || a.logins[first].err != nil || a.logins[second].err == nil || !strings.Contains(output.String(), "1 collected · 0 no award · 0 unknown · 1 failed") {
		t.Fatalf("unexpected startup results (%d login calls): %v", calls.Load(), err)
	}
}

func TestRunContinuesAfterRejectedLoginAndHonorsCancellation(t *testing.T) {
	childFixture(t, false)
	t.Setenv("LAZYAGENT_TEST_CHILD", "probe")
	s, item := savedLoginProfile(t)
	input, output, stderr := os.Stdin, os.Stdout, os.Stderr
	files := make([]*os.File, 3)
	for i := range files {
		var err error
		files[i], err = os.CreateTemp(t.TempDir(), "console")
		if err != nil {
			t.Fatal(err)
		}
	}
	os.Stdin, os.Stdout, os.Stderr = files[0], files[1], files[2]
	t.Cleanup(func() {
		os.Stdin, os.Stdout, os.Stderr = input, output, stderr
		for _, f := range files {
			f.Close()
		}
	})
	var notices bytes.Buffer
	var calls atomic.Int32
	client := newBalanceClient()
	client.http.Transport = loginAndBalanceTransport(t, &calls, true)
	a := &app{store: s, client: client, ui: &ui{plain: true, output: &notices}}
	code, err := a.run(t.Context(), item.Name)
	if err != nil || code != 37 || calls.Load() != 1 || !strings.Contains(notices.String(), "Daily bonus login unavailable") {
		t.Fatal("login failure prevented Codex launch", code, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := a.run(ctx, item.Name); err == nil {
		t.Fatal("canceled run launched Codex")
	}
}

func TestLoginSetupCanDisableWithoutPromptingForPassword(t *testing.T) {
	s, item := savedLoginProfile(t)
	client := newBalanceClient()
	client.http.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("disabling login contacted provider")
		return nil, errors.New("unexpected request")
	})
	a := &app{store: s, client: client, ui: &ui{plain: true, input: os.Stdin, output: io.Discard, reader: bufio.NewReader(strings.NewReader("\n"))}}
	if err := a.configureLogin(t.Context(), item.Name); err != nil {
		t.Fatal(err)
	}
	if loadStore(t, s).Profiles[0].LoginUsername != "" {
		t.Fatal("setup did not disable login")
	}
	if !validArgs([]string{"login", item.Name}) || validArgs([]string{"login", item.Name, "password"}) {
		t.Fatal("login command accepts credentials as arguments or rejects setup")
	}
}

func TestPasswordPromptPreservesSpacesAndHidesInput(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	password := "  test secret 密码  "
	var output bytes.Buffer
	u := &ui{input: r, output: &output, width: 76}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	go func() { _, _ = io.WriteString(w, password+"\r") }()
	value, err := u.inputPassword(ctx, "AgentRouter password", "Hidden input")
	if err != nil || value != password || strings.Contains(output.String(), "test secret") {
		t.Fatal("password prompt trimmed input, exposed it, or did not submit", err)
	}
}
