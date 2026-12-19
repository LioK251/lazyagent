package main

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestMenuMessagesReplaceInsteadOfAccumulating(t *testing.T) {
	var output bytes.Buffer
	u := &ui{inMenu: true, output: &output}
	u.report("first message")
	u.report("second message")
	if output.Len() != 0 || u.notice != "second message" {
		t.Fatal("menu messages flooded stdout or accumulated")
	}
}

func TestHeaderCacheAndGradientLogo(t *testing.T) {
	item := fakeProfile(t, "work gateway")
	p := profiles{Version: 1, Last: item.Name, Profiles: []profile{item}}
	result := balanceResult{Name: item.Name, OK: true, Unlimited: true, Account: big.NewRat(6172839, 1)}
	a := app{ui: &ui{input: os.Stdin, output: io.Discard, provider: "AgentRouter"}, balances: map[string]cachedBalance{item.Name: {item, result, big.NewRat(500000, 1)}}}
	a.refreshHeader(p)
	m := a.newMenu(t.Context(), p, []choice{{item.Name, 0}, {"Manage profiles", manageProfiles}}, 0)
	m.form.Init()
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	const want = "AgentRouter / work gateway · 12.345678 USD · No key limit"
	view := ansi.Strip(updated.(menuModel).View().Content)
	if !slices.ContainsFunc(strings.Split(view, "\n"), func(line string) bool { return strings.TrimSpace(line) == want }) {
		t.Fatal("the compact header did not render on one line", view)
	}
	p.Profiles[0].ConsoleToken = "changed"
	a.refreshHeader(p)
	if !strings.Contains(a.ui.heading(), "not checked") {
		t.Fatal("account credential change retained a stale balance")
	}
	if got := a.profileChoiceLabel(p.Profiles[0], item.Name); got != "[*] "+item.Name+" * set up balance" {
		t.Fatal("account credential change retained a stale profile label", got)
	}
	changedKey := item
	changedKey.EncryptedKey = "changed"
	if got := a.profileChoiceLabel(changedKey, item.Name); got != "[*] "+item.Name+" * set up balance" {
		t.Fatal("API key change retained a stale profile label", got)
	}
	art := gradientLogo()
	plain := regexp.MustCompile(`\x1b\[[0-9;]*m`).ReplaceAllString(art, "")
	if plain != strings.Join(logo, "\n") || !strings.Contains(art, "\x1b[") {
		t.Fatal("gradient altered ASCII art or lost color")
	}
}

func TestProfileChoicesShowBalanceOrSetupHint(t *testing.T) {
	item := profile{Name: "Личный key"}
	a := app{}
	if got := strings.TrimSpace(a.profileChoiceLabel(item, "")); got != item.Name+" * set up balance" {
		t.Fatal("unchecked profile must show the setup hint", got)
	}
	unit := big.NewRat(500000, 1)
	for _, tt := range []struct {
		name   string
		result balanceResult
		unit   *big.Rat
		want   string
	}{
		{"unlimited key without account", balanceResult{OK: true, Unlimited: true}, unit, "Личный key * set up balance"},
		{"finite key without account", balanceResult{OK: true, Available: big.NewRat(500000, 1)}, unit, "Личный key * set up balance"},
		{"unavailable account", balanceResult{AccountConfigured: true, AccountProblem: "unavailable"}, unit, "Личный key * set up balance"},
		{"zero account balance", balanceResult{OK: true, Account: big.NewRat(0, 1)}, unit, "Личный key * 0.00 USD"},
		{"account balance", balanceResult{OK: true, Account: big.NewRat(1000000, 1)}, unit, "Личный key * 2.00 USD"},
		{"unknown conversion", balanceResult{OK: true, Account: big.NewRat(1000000, 1)}, nil, "Личный key * 1000000 quota units"},
		{"account available despite key error", balanceResult{Account: big.NewRat(1000000, 1)}, unit, "Личный key * 2.00 USD"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.result.Name = item.Name
			a.balances = map[string]cachedBalance{item.Name: {item, tt.result, tt.unit}}
			if got := strings.TrimSpace(a.profileChoiceLabel(item, "")); got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
			if got := a.profileChoiceLabel(item, strings.ToUpper(item.Name)); got != "[*] "+tt.want {
				t.Fatalf("current profile marker missing: %q", got)
			}
		})
	}
}

func TestPlainConfirmationAndSecretInput(t *testing.T) {
	u := &ui{plain: true, input: os.Stdin, output: io.Discard, reader: bufio.NewReader(strings.NewReader("\nyes\n"))}
	if yes, err := u.confirm(t.Context(), "Remove profile?"); err != nil || yes {
		t.Fatal("confirmation did not default to no")
	}
	if yes, err := u.confirm(t.Context(), "Remove profile?"); err != nil || !yes {
		t.Fatal("explicit confirmation failed")
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	u.input = r
	if _, err := u.inputValue(t.Context(), true); err == nil {
		t.Fatal("a redirected secret prompt was accepted")
	}
}

func TestMenuCanSubmitWhileBalanceIsPending(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client := newBalanceClient()
	started := make(chan struct{})
	var once sync.Once
	client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		once.Do(func() { close(started) })
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	item := fakeProfile(t, "work")
	p := profiles{Version: 1, Profiles: []profile{item}}
	u := &ui{input: os.Stdin, output: io.Discard, width: 76, current: "work"}
	a := &app{ui: u, client: client}
	model := a.newMenu(ctx, p, []choice{{"work", 0}, {"[+] Add key", -1}}, 0)
	program := tea.NewProgram(model, tea.WithContext(ctx), tea.WithInput(nil), tea.WithOutput(io.Discard), tea.WithoutRenderer())
	done := make(chan error, 1)
	result := -1
	go func() {
		finished, err := program.Run()
		if finished != nil {
			result = finished.(menuModel).result
		}
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("background check did not start")
	}
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	select {
	case err := <-done:
		if err != nil || result != 0 || model.form.State != huh.StateCompleted {
			t.Fatal("menu did not submit while HTTP was pending", err)
		}
	case <-time.After(time.Second):
		program.Kill()
		t.Fatal("balance check blocked menu submission")
	}
}

func TestBackgroundBalanceRefreshesHeaderAndChoices(t *testing.T) {
	item := fakeProfile(t, "work")
	other := profile{Name: "personal key"}
	p := profiles{Version: 1, Profiles: []profile{item, other}}
	u := &ui{input: os.Stdin, output: io.Discard, width: 76}
	a := &app{ui: u}
	a.refreshHeader(p)
	choices := []choice{{item.Name, 0}, {other.Name, 1}, {"+ Add key", -1}}
	m := a.newMenu(t.Context(), p, choices, 1)
	result := balanceResult{Name: "work", OK: true, Unlimited: true, Account: big.NewRat(1000000, 1)}
	updated, _ := m.Update(balancesReady{[]balanceResult{result}, big.NewRat(500000, 1)})
	view := updated.(menuModel).View()
	if !view.AltScreen || !strings.Contains(view.Content, "work · 2.00 USD · No key limit") || !strings.Contains(view.Content, "work * 2.00 USD") {
		t.Fatal("background result did not refresh the visible header and profile row")
	}
	if choices[0].label != "[*] work * 2.00 USD" || choices[1].label != "    "+other.Name+" * set up balance" || choices[2].label != "+ Add key" {
		t.Fatal("profile choices used by submenus were not refreshed correctly")
	}
	if m.profileSelect.GetValue() != 1 {
		t.Fatal("background result moved the selection")
	}
	result.Account = nil
	updated, _ = updated.(menuModel).Update(balancesReady{results: []balanceResult{result}})
	if strings.Contains(updated.(menuModel).View().Content, "work * 2.00 USD") || choices[0].label != "[*] "+item.Name+" * set up balance" {
		t.Fatal("missing account balance left a stale balance in the profile row")
	}
}

func TestMenuHasNoOpaquePaddingAndFitsAfterResize(t *testing.T) {
	item := profile{Name: "work"}
	u := &ui{input: os.Stdin, output: io.Discard, width: 76, current: item.Name}
	a := &app{ui: u}
	m := a.newMenu(t.Context(), profiles{Profiles: []profile{item}}, []choice{{item.Name, 0}, {"[+] Add key", -1}}, 0)
	for _, width := range []int{90, 48, 32, 90} {
		updated, _ := m.Update(tea.WindowSizeMsg{Width: width, Height: 30})
		m = updated.(menuModel)
		content := m.View().Content
		if strings.Contains(content, "48;2;18;21;26") {
			t.Errorf("width %d: opaque background is painted into empty menu space", width)
		}
		if got := lipgloss.Width(content); got > width {
			t.Errorf("width %d: menu still renders %d columns after resizing", width, got)
		}
	}
}

func TestMenuAutomaticallyChecksOtherProfiles(t *testing.T) {
	for _, hasCachedCurrent := range []bool{false, true} {
		t.Run(map[bool]string{false: "first open", true: "other credentials changed"}[hasCachedCurrent], func(t *testing.T) {
			first, second := fakeProfile(t, "current"), fakeProfile(t, "other")
			var err error
			second.ConsoleToken, err = encryptKey("synthetic-console-token")
			if err != nil {
				t.Fatal(err)
			}
			second.ConsoleUserID = 42
			p := profiles{Last: first.Name, Profiles: []profile{first, second}}
			u := &ui{input: os.Stdin, output: io.Discard, width: 76}
			a := &app{ui: u, client: newBalanceClient(), balances: make(map[string]cachedBalance)}
			if hasCachedCurrent {
				a.balances[first.Name] = cachedBalance{first, balanceResult{Name: first.Name, Account: big.NewRat(1, 1)}, nil}
				old := second
				old.ConsoleToken, old.ConsoleUserID = "", 0
				a.balances[second.Name] = cachedBalance{old, balanceResult{Name: second.Name}, nil}
			}
			a.client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/api/status" {
					return apiResponse(200, `{"success":true,"data":{"quota_per_unit":500000}}`), nil
				}
				if r.URL.Path == "/api/user/self" {
					return apiResponse(200, `{"success":true,"data":{"quota":1000000}}`), nil
				}
				return apiResponse(200, `{"success":true,"data":{"unlimited_quota":true,"user_quota":{"total_available":1000000}}}`), nil
			})
			a.refreshHeader(p)
			choices := []choice{{first.Name, 0}, {second.Name, 1}, {"[+] Add key", -1}}
			m := a.newMenu(t.Context(), p, choices, 0)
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
				case balancesReady:
					updated, _ := m.Update(msg)
					m = updated.(menuModel)
				}
			}
			run(m.Init())
			if got := strings.TrimSpace(a.profileChoiceLabel(second, p.Last)); got != "other * 2.00 USD" {
				t.Fatalf("non-current profile balance was not checked automatically: %q", got)
			}
		})
	}
}

func TestMenuNavigationAcrossSections(t *testing.T) {
	p := profiles{Last: "first", Profiles: []profile{{Name: "first"}, {Name: "second"}}}
	a := &app{ui: &ui{input: os.Stdin, output: io.Discard, width: 76}}
	a.refreshHeader(p)
	choices := []choice{{"first", 0}, {"second", 1}, {"Manage profiles", manageProfiles}, {"Set up account balance", accountSettings}, {"Export / Import", transferProfiles}, {"Set up daily bonus", dailyBonus}}
	m := a.newMenu(t.Context(), p, choices, 0)
	m.form.Init()
	for _, step := range []struct {
		key  tea.KeyPressMsg
		want int
	}{
		{tea.KeyPressMsg{Code: tea.KeyDown}, 1},
		{tea.KeyPressMsg{Code: tea.KeyDown}, manageProfiles},
		{tea.KeyPressMsg{Code: tea.KeyDown}, accountSettings},
		{tea.KeyPressMsg{Code: tea.KeyDown}, transferProfiles},
		{tea.KeyPressMsg{Code: tea.KeyDown}, dailyBonus},
		{tea.KeyPressMsg{Code: tea.KeyDown}, 0},
		{tea.KeyPressMsg{Code: tea.KeyUp}, dailyBonus},
		{tea.KeyPressMsg{Code: tea.KeyUp}, transferProfiles},
		{tea.KeyPressMsg{Code: tea.KeyUp}, accountSettings},
		{tea.KeyPressMsg{Code: tea.KeyUp}, manageProfiles},
		{tea.KeyPressMsg{Code: tea.KeyUp}, 1},
		{tea.KeyPressMsg{Code: tea.KeyTab}, manageProfiles},
	} {
		updated, _ := m.Update(step.key)
		m = updated.(menuModel)
		if got := m.form.GetFocusedField().GetValue(); got != step.want {
			t.Fatalf("%s selected %v, want %d", step.key.String(), got, step.want)
		}
		if m.form.State != huh.StateNormal {
			t.Fatal("moving between sections submitted the menu")
		}
	}
	updated, _ := m.Update(balancesReady{results: []balanceResult{{Name: "first", Account: big.NewRat(1, 1)}}})
	m = updated.(menuModel)
	if m.form.GetFocusedField() != m.actionSelect || m.actionSelect.GetValue() != manageProfiles {
		t.Fatal("balance refresh interrupted action selection")
	}
	updated, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = updated.(menuModel)
	if m.result != manageProfiles || m.form.State != huh.StateCompleted {
		t.Fatal("Enter did not submit the selected action")
	}
}

func TestProviderShortcutWithAndWithoutProfiles(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	config := filepath.Join(home, "config.toml")
	const original = "#model_provider = \"AgentRouter\"\r\n"
	for _, existing := range []bool{false, true} {
		if err := os.WriteFile(config, []byte(original), 0600); err != nil {
			t.Fatal(err)
		}
		a := &app{store: testStore(t), ui: &ui{inMenu: true, input: os.Stdin, output: io.Discard, width: 76, provider: routerCodex, agentRouter: false}}
		var p profiles
		choices := []choice{{"Manage profiles", manageProfiles}, {modelChoiceLabel(""), modelSwitch}}
		selected := manageProfiles
		if existing {
			p.Profiles = []profile{{Name: "work"}}
			choices = append([]choice{{"work", 0}}, choices...)
			selected = 0
		}
		m := a.newMenu(t.Context(), p, choices, selected)
		m.form.Init()
		if view := ansi.Strip(m.View().Content); !strings.Contains(view, "Codex /") || strings.Contains(view, "AgentRouter off /") || !strings.Contains(view, `↑/↓ · \ router`) || !strings.Contains(view, `a AgentRouter ○ off`) || !strings.Contains(view, `m model`) {
			t.Fatalf("initial header or shortcuts missing (existing profiles: %v)\n%s", existing, view)
		}
		focused := m.form.GetFocusedField()

		// Toggle AgentRouter ON via 'a' -> updates header, shortcut bar, and config.toml.
		updated, _ := m.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
		m = updated.(menuModel)
		if m.form.State != huh.StateNormal || m.form.GetFocusedField() != focused {
			t.Fatal("toggling AgentRouter interrupted the menu")
		}
		view := ansi.Strip(m.View().Content)
		if !strings.Contains(view, "Codex /") || !strings.Contains(view, "a AgentRouter ● on") {
			t.Fatalf("AgentRouter ON did not update header and shortcut bar:\n%s", view)
		}
		data, err := os.ReadFile(config)
		if err != nil || string(data) != original[1:] {
			t.Fatalf("AgentRouter ON did not uncomment config.toml: %q (%v)", string(data), err)
		}

		// Switch router Codex -> AGY -> Codex via '\'.
		updated, _ = m.Update(tea.KeyPressMsg{Code: '\\', Text: `\`})
		m = updated.(menuModel)
		if view := ansi.Strip(m.View().Content); !strings.Contains(view, "AGY /") {
			t.Fatalf("switch to AGY failed:\n%s", view)
		}
		updated, _ = m.Update(tea.KeyPressMsg{Code: '\\', Text: `\`})
		m = updated.(menuModel)
		if view := ansi.Strip(m.View().Content); !strings.Contains(view, "Codex /") {
			t.Fatalf("switch back to Codex failed:\n%s", view)
		}

		// Toggle AgentRouter OFF via 'a' -> restores commented config.toml.
		updated, _ = m.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
		m = updated.(menuModel)
		if view := ansi.Strip(m.View().Content); !strings.Contains(view, "Codex /") || !strings.Contains(view, "a AgentRouter ○ off") {
			t.Fatalf("AgentRouter OFF did not update header and shortcut bar:\n%s", view)
		}
		data, err = os.ReadFile(config)
		if err != nil || string(data) != original {
			t.Fatalf("AgentRouter OFF did not restore config.toml: %q (%v)", string(data), err)
		}
	}
}

func TestModelShortcutAndPerRouterPersistence(t *testing.T) {
	s := testStore(t)
	if err := s.setRouter(t.Context(), routerCodex); err != nil {
		t.Fatal(err)
	}
	if err := s.setAgentRouter(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if err := s.setModel(t.Context(), routerCodex, true, "deepseek-v4.1-flash"); err != nil {
		t.Fatal(err)
	}
	if err := s.setModel(t.Context(), routerAGY, true, "gemini-4-neon-xhigh"); err != nil {
		t.Fatal(err)
	}
	if err := s.setModel(t.Context(), routerCodex, false, "gpt-6.3-astra"); err != nil {
		t.Fatal(err)
	}
	p := loadStore(t, s)
	if p.activeRouter() != routerCodex || !p.useAgentRouter() ||
		p.modelFor(routerCodex, true) != "deepseek-v4.1-flash" ||
		p.modelFor(routerAGY, true) != "gemini-4-neon-xhigh" ||
		p.modelFor(routerCodex, false) != "gpt-6.3-astra" {
		t.Fatalf("unexpected persisted router/models: %+v", p)
	}

	a := &app{
		store:       s,
		nativeUsage: map[string]string{routerCodex: "Plus · 5h 0% (1h9m) · 7d 45%"},
		ui: &ui{
			inMenu: true, input: os.Stdin, output: io.Discard, width: 76,
			provider: p.activeRouter(), agentRouter: p.useAgentRouter(), model: p.modelFor(p.activeRouter(), p.useAgentRouter()),
		},
	}
	choices := []choice{{"Manage profiles", manageProfiles}, {modelChoiceLabel(a.ui.model), modelSwitch}}
	m := a.newMenu(t.Context(), p, choices, manageProfiles)
	m.form.Init()
	if view := ansi.Strip(m.View().Content); !strings.Contains(view, "Codex · deepseek-v4.1-flash /") || !strings.Contains(view, "Switch model (deepseek-v4.1-flash)") {
		t.Fatalf("initial model missing from header or button:\n%s", view)
	}

	// Switching router with \ should swap the remembered model in header & button.
	updated, _ := m.Update(tea.KeyPressMsg{Code: '\\', Text: `\`})
	m = updated.(menuModel)
	if view := ansi.Strip(m.View().Content); !strings.Contains(view, "AGY · gemini-4-neon-xhigh /") || !strings.Contains(view, "Switch model (gemini-4-neon-xhigh)") {
		t.Fatalf("switching to AGY did not load AGY model:\n%s", view)
	}

	// Switch back to Codex and toggle AgentRouter OFF -> loads direct Codex model & native usage.
	updated, _ = m.Update(tea.KeyPressMsg{Code: '\\', Text: `\`})
	m = updated.(menuModel)
	updated, _ = m.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	m = updated.(menuModel)
	if view := ansi.Strip(m.View().Content); !strings.Contains(view, "Codex · gpt-6.3-astra / Plus · 5h 0% (1h9m) · 7d 45%") || !strings.Contains(view, "Switch model (gpt-6.3-astra)") {
		t.Fatalf("toggling AgentRouter off did not show native usage and direct Codex model:\n%s", view)
	}

	// Pressing m should submit modelSwitch action immediately.
	updated, _ = m.Update(tea.KeyPressMsg{Code: 'm', Text: "m"})
	m = updated.(menuModel)
	if m.result != modelSwitch || m.form.State != huh.StateCompleted {
		t.Fatalf("m shortcut did not open model switcher: result=%d state=%v", m.result, m.form.State)
	}
}

func TestMainMenuKeepsLastActionVisibleInSmallTerminals(t *testing.T) {
	for _, count := range []int{1, 12} {
		p := profiles{Profiles: make([]profile, count)}
		choices := make([]choice, 0, count+4)
		for i := range p.Profiles {
			p.Profiles[i].Name = "profile " + strconv.Itoa(i)
			choices = append(choices, choice{p.Profiles[i].Name, i})
		}
		choices = append(choices, choice{"Manage profiles", manageProfiles}, choice{"Set up account balance", accountSettings}, choice{"Export / Import", transferProfiles}, choice{"Set up daily bonus", dailyBonus})
		for _, height := range []int{16, 24, 30, 40} {
			a := &app{ui: &ui{input: os.Stdin, output: io.Discard, width: 76, height: height, provider: "AgentRouter"}}
			a.refreshHeader(p)
			m := a.newMenu(t.Context(), p, choices, 0)
			m.form.Init()
			updated, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: height})
			m = updated.(menuModel)
			updated, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
			m = updated.(menuModel)
			for range 3 {
				updated, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
				m = updated.(menuModel)
			}
			view := m.View().Content
			if got := lipgloss.Height(view); got > height || !strings.Contains(view, "Set up daily bonus") {
				t.Fatalf("%d profiles in %d rows: menu uses %d rows or hides the selected action", count, height, got)
			}
		}
	}
}
