package main

import (
	"context"
	"errors"

	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
)

const (
	providerShortcut = `\`
	failoverShortcut = `]`
)

type menuModel struct {
	app           *app
	form          *huh.Form
	group         *huh.Group
	profileSelect *huh.Select[int]
	actionSelect  *huh.Select[int]
	profiles      profiles
	choices       []choice
	ctx           context.Context
	startup       *loginBatch
	failover      *bool
	result        int
}

func menuHint(failover bool) string {
	state := "off"
	if failover {
		state = "on"
	}
	return "↑/↓ select · Enter open · " + providerShortcut + " switch provider · " + failoverShortcut + " auto-switch: " + state + " · Esc exit"
}

func (m menuModel) options() []huh.Option[int] {
	options := make([]huh.Option[int], len(m.choices))
	for i := range m.choices {
		choice := &m.choices[i]
		if choice.value >= 0 {
			choice.label = m.app.profileChoiceLabel(m.profiles.Profiles[choice.value], m.app.ui.current)
		}
		options[i] = huh.NewOption(choice.label, choice.value)
	}
	return options
}

func (m menuModel) Init() tea.Cmd {
	var check tea.Cmd
	if m.startup != nil && !m.startup.reported {
		check = func() tea.Msg {
			if m.startup.wait(m.ctx) != nil {
				return nil
			}
			return m.startup
		}
	} else {
		check = m.checkBalances()
	}
	return tea.Batch(m.form.Init(), check, m.app.ui.noticeExpiry())
}

func (m menuModel) checkBalances() tea.Cmd {
	var items []profile
	for _, item := range m.profiles.Profiles {
		if cached, ok := m.app.balances[item.Name]; !ok || cached.profile != item {
			items = append(items, item)
		}
	}
	var check tea.Cmd
	if len(items) > 0 {
		check = func() tea.Msg {
			results, unit := m.app.client.check(m.ctx, items)
			return balancesReady{results, unit}
		}
	}
	return check
}

func (m menuModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if expired, ok := msg.(noticeExpired); ok {
		if m.app.ui.expireNotice(expired) {
			m.group.Description("")
		}
		return m, nil
	}
	if ready, ok := msg.(*loginBatch); ok {
		if ready.reported || m.ctx.Err() != nil {
			return m, nil
		}
		message, _ := m.app.finishLogins(ready)
		m.app.ui.setNotice(message)
		m.group.Description(m.app.ui.notice)
		m.app.refreshHeader(m.profiles)
		m.group.Title(m.app.ui.heading())
		if m.profileSelect != nil {
			m.profileSelect.Options(m.options()[:len(m.profiles.Profiles)]...)
		}
		return m, tea.Batch(m.checkBalances(), m.app.ui.noticeExpiry())
	}
	if ready, ok := msg.(balancesReady); ok {
		if m.app.balances == nil {
			m.app.balances = make(map[string]cachedBalance)
		}
		for _, result := range ready.results {
			if i := m.profiles.find(result.Name); i >= 0 {
				m.app.balances[result.Name] = cachedBalance{m.profiles.Profiles[i], result, ready.unit}
			}
		}
		m.app.refreshHeader(m.profiles)
		m.group.Title(m.app.ui.heading())
		if m.profileSelect != nil {
			m.profileSelect.Options(m.options()[:len(m.profiles.Profiles)]...)
		}
	}
	if size, ok := msg.(tea.WindowSizeMsg); ok {
		m.app.ui.width, m.app.ui.height = min(76, max(1, size.Width-2)), size.Height
		m.form.WithWidth(m.app.ui.width)
		m.group.Title(m.app.ui.heading())
	}
	if key, ok := msg.(tea.KeyPressMsg); ok {
		field, ok := m.form.GetFocusedField().(*huh.Select[int])
		if !ok {
			updated, cmd := m.form.Update(msg)
			m.form = updated.(*huh.Form)
			if m.form.State != huh.StateNormal {
				return m, tea.Quit
			}
			return m, cmd
		}
		pressed := key.String()
		switch pressed {
		case "enter":
			m.result = field.GetValue().(int)
			m.form.State = huh.StateCompleted
			return m, tea.Quit
		case providerShortcut:
			u := m.app.ui
			if err := u.switchProvider(m.ctx); err != nil {
				u.report("Error: " + err.Error())
				m.group.Description(u.noticeText())
				return m, u.noticeExpiry()
			}
			m.group.Title(u.heading())
			return m, nil
		case failoverShortcut:
			enabled, err := m.app.store.toggleAutoFailover(m.ctx)
			if err != nil {
				m.app.ui.report("Error: " + err.Error())
				m.group.Description(m.app.ui.noticeText())
				return m, m.app.ui.noticeExpiry()
			}
			*m.failover = enabled
			if m.profileSelect != nil {
				m.profileSelect.Description(menuHint(enabled))
			} else if m.actionSelect != nil {
				m.actionSelect.Description(menuHint(enabled))
			}
			updated, cmd := m.form.Update(nil)
			m.form = updated.(*huh.Form)
			return m, cmd
		}
		direction := 0
		switch pressed {
		case "up", "k", "ctrl+p", "shift+tab":
			direction = -1
		case "down", "j", "ctrl+n", "tab":
			direction = 1
		}
		if direction != 0 && m.profileSelect != nil {
			n := len(m.profiles.Profiles)
			current, other := m.choices[:n], m.choices[n:]
			target, change := m.actionSelect, huh.NextField()
			if field == m.actionSelect {
				current, other = other, current
				target, change = m.profileSelect, huh.PrevField()
			}
			edge, destination := len(current)-1, 0
			if direction < 0 {
				edge, destination = 0, len(other)-1
			}
			if field.GetValue() == current[edge].value || pressed == "tab" || pressed == "shift+tab" {
				value := other[destination].value
				target.Value(&value)
				msg = change
			}
		}
	}
	updated, cmd := m.form.Update(msg)
	m.form = updated.(*huh.Form)
	if m.form.State != huh.StateNormal {
		return m, tea.Quit
	}
	return m, cmd
}

func (m menuModel) View() tea.View {
	view := tea.NewView(m.form.View())
	view.AltScreen = true
	view.ReportFocus = true
	return view
}

func (a *app) newMenu(ctx context.Context, p profiles, choices []choice, selected int) menuModel {
	failover := p.failoverEnabled()
	hint := menuHint(failover)
	model := menuModel{app: a, profiles: p, choices: choices, ctx: ctx, failover: &failover, result: selected}
	options := model.options()
	n := len(p.Profiles)
	model.actionSelect = huh.NewSelect[int]().Title("Actions").Options(options[n:]...).Height(len(options) - n + 1)
	if n == 0 {
		model.actionSelect.Title("No profiles yet").Description(hint).Value(&selected).Height(len(options) + 3)
		model.form, model.group = a.ui.makeForm(model.actionSelect)
		return model
	}
	item := p.Profiles[selected]
	if cached, exists := a.balances[item.Name]; !exists || cached.profile != item {
		a.ui.balance = "checking balance…"
	}
	model.profileSelect = huh.NewSelect[int]().Title("Profiles").
		Description(hint).Options(options[:n]...).Value(&selected).Height(min(8, n) + 2)
	model.form, model.group = a.ui.makeForm(model.profileSelect, model.actionSelect)
	return model
}

func (a *app) selectMain(ctx context.Context, p profiles, choices []choice, selected int, startup *loginBatch) (int, error) {
	if a.ui.plain {
		title := "Profiles — choose a key to start Codex"
		if len(p.Profiles) == 0 {
			title = "No profiles yet — add a key or import profiles"
		}
		state := "off"
		if p.failoverEnabled() {
			state = "on"
		}
		return a.ui.selectChoice(ctx, title, append(choices, choice{"Switch provider", providerSwitch}, choice{"Toggle auto-switch (" + state + ")", failoverSwitch}), selected)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	model := a.newMenu(ctx, p, choices, selected)
	model.startup = startup
	finished, err := tea.NewProgram(model, tea.WithContext(ctx), tea.WithInput(a.ui.input), tea.WithOutput(a.ui.output)).Run()
	if err != nil {
		if ctx.Err() != nil {
			return 0, errAborted
		}
		return 0, errors.New("could not open the menu; try lazy --plain")
	}
	if finished.(menuModel).form.State == huh.StateAborted {
		return 0, errAborted
	}
	return finished.(menuModel).result, nil
}
