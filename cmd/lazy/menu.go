package main

import (
	"context"
	"errors"

	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"
)

const (
	providerShortcut    = `\`
	agentRouterShortcut = `a`
	modelShortcut       = `m`
	failoverShortcut    = `]`
)

type modelsReady struct {
	models []modelInfo
}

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
	agentRouter   *bool
	failover      *bool
	result        int
}

func menuHint(agentRouter, failover, plain bool) string {
	arText, foText := "○ off", "○ off"
	if agentRouter {
		arText = "● on"
	}
	if failover {
		foText = "● on"
	}
	if plain {
		return "↑/↓ · " + providerShortcut + " router · " + agentRouterShortcut + " AgentRouter " + arText + " · " + modelShortcut + " model · " + failoverShortcut + " failover " + foText
	}
	key := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#E2E8F0"))
	label := lipgloss.NewStyle().Foreground(lipgloss.Color("#8D98A8"))
	sep := lipgloss.NewStyle().Foreground(lipgloss.Color("#454E5E")).Render(" · ")
	state := func(on bool, text string) string {
		if on {
			return lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#D8DFE8")).Render(text)
		}
		return lipgloss.NewStyle().Foreground(lipgloss.Color("#5A6474")).Render(text)
	}
	return key.Render("↑/↓") + sep +
		key.Render(providerShortcut) + " " + label.Render("router") + sep +
		key.Render(agentRouterShortcut) + " " + label.Render("AgentRouter") + " " + state(agentRouter, arText) + sep +
		key.Render(modelShortcut) + " " + label.Render("model") + sep +
		key.Render(failoverShortcut) + " " + label.Render("failover") + " " + state(failover, foText)
}

func (m menuModel) options() []huh.Option[int] {
	options := make([]huh.Option[int], len(m.choices))
	for i := range m.choices {
		choice := &m.choices[i]
		if choice.value >= 0 {
			choice.label = m.app.profileChoiceLabel(m.profiles.Profiles[choice.value], m.app.ui.current)
		} else if choice.value == modelSwitch {
			choice.label = modelChoiceLabel(m.app.ui.model)
		}
		options[i] = huh.NewOption(choice.label, choice.value)
	}
	return options
}

func (m menuModel) fetchModels() tea.Cmd {
	if m.app.client == nil || len(m.app.models) > 0 {
		return nil
	}
	items := m.profiles.Profiles
	return func() tea.Msg {
		models, err := m.app.client.fetchModels(m.ctx, items)
		if err != nil || len(models) == 0 {
			return nil
		}
		return modelsReady{models: models}
	}
}

func (m menuModel) fetchNativeUsageCmd() tea.Cmd {
	router := m.app.ui.provider
	if m.app.ui.agentRouter || (router != routerCodex && router != routerAGY) || m.app.client == nil {
		return nil
	}
	if cached, ok := m.app.nativeUsage[router]; ok && cached != "" {
		return nil
	}
	return func() tea.Msg {
		return nativeUsageReady{router: router, status: fetchNativeUsage(m.ctx, router)}
	}
}

func (m menuModel) Init() tea.Cmd {
	if m.startup != nil && !m.startup.reported {
		waitLogin := func() tea.Msg {
			if m.startup.wait(m.ctx) != nil {
				return nil
			}
			return m.startup
		}
		return tea.Batch(m.form.Init(), waitLogin, m.app.ui.noticeExpiry())
	}
	return tea.Batch(m.form.Init(), m.checkBalances(), m.fetchModels(), m.fetchNativeUsageCmd(), m.app.ui.noticeExpiry())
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
		return m, tea.Batch(m.checkBalances(), m.fetchModels(), m.fetchNativeUsageCmd(), m.app.ui.noticeExpiry())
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
	if ready, ok := msg.(modelsReady); ok {
		if len(ready.models) > 0 {
			m.app.models = ready.models
		}
		return m, nil
	}
	if ready, ok := msg.(nativeUsageReady); ok {
		if m.app.nativeUsage == nil {
			m.app.nativeUsage = make(map[string]string)
		}
		m.app.nativeUsage[ready.router] = ready.status
		if m.app.ui.provider == ready.router {
			m.app.ui.nativeUsage = ready.status
			m.group.Title(m.app.ui.heading())
		}
		return m, nil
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
			if err := m.app.cycleRouter(m.ctx); err != nil {
				u.report("Error: " + err.Error())
				m.group.Description(u.noticeText())
				return m, u.noticeExpiry()
			}
			m.app.refreshNativeUsageHeader()
			m.group.Title(u.heading())
			if m.actionSelect != nil {
				n := len(m.profiles.Profiles)
				selectedAction := m.actionSelect.GetValue().(int)
				m.actionSelect.Options(m.options()[n:]...).Value(&selectedAction)
			}
			updated, cmd := m.form.Update(nil)
			m.form = updated.(*huh.Form)
			return m, tea.Batch(cmd, m.fetchNativeUsageCmd())
		case agentRouterShortcut:
			u := m.app.ui
			enabled, err := m.app.toggleAgentRouter(m.ctx)
			if err != nil {
				u.report("Error: " + err.Error())
				m.group.Description(u.noticeText())
				return m, u.noticeExpiry()
			}
			*m.agentRouter = enabled
			m.app.refreshNativeUsageHeader()
			m.group.Title(u.heading())
			if m.actionSelect != nil {
				n := len(m.profiles.Profiles)
				selectedAction := m.actionSelect.GetValue().(int)
				m.actionSelect.Options(m.options()[n:]...).Value(&selectedAction)
			}
			hint := menuHint(*m.agentRouter, *m.failover, u.plain)
			if m.profileSelect != nil {
				m.profileSelect.Description(hint)
			} else if m.actionSelect != nil {
				m.actionSelect.Description(hint)
			}
			updated, cmd := m.form.Update(nil)
			m.form = updated.(*huh.Form)
			return m, tea.Batch(cmd, m.fetchNativeUsageCmd())
		case modelShortcut:
			m.result = modelSwitch
			m.form.State = huh.StateCompleted
			return m, tea.Quit
		case failoverShortcut:
			enabled, err := m.app.store.toggleAutoFailover(m.ctx)
			if err != nil {
				m.app.ui.report("Error: " + err.Error())
				m.group.Description(m.app.ui.noticeText())
				return m, m.app.ui.noticeExpiry()
			}
			*m.failover = enabled
			hint := menuHint(*m.agentRouter, *m.failover, m.app.ui.plain)
			if m.profileSelect != nil {
				m.profileSelect.Description(hint)
			} else if m.actionSelect != nil {
				m.actionSelect.Description(hint)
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
	ar := a.ui.agentRouter
	if p.AgentRouter != nil || p.Router == legacyRouterAgentRouter {
		ar = p.useAgentRouter()
		a.ui.agentRouter = ar
	}
	failover := p.failoverEnabled()
	a.refreshNativeUsageHeader()
	hint := menuHint(ar, failover, a.ui.plain)
	model := menuModel{app: a, profiles: p, choices: choices, ctx: ctx, agentRouter: &ar, failover: &failover, result: selected}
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
		Description(hint).Options(options[:n]...).Value(&selected).Height(min(7, n) + 2)
	model.form, model.group = a.ui.makeForm(model.profileSelect, model.actionSelect)
	return model
}

func (a *app) selectMain(ctx context.Context, p profiles, choices []choice, selected int, startup *loginBatch) (int, error) {
	if a.ui.plain {
		title := "Profiles — choose a key to start " + a.ui.provider
		if a.ui.provider == "" {
			title = "Profiles — choose a key to start Codex"
		}
		if len(p.Profiles) == 0 {
			title = "No profiles yet — add a key or import profiles"
		}
		arState := "off"
		if a.ui.agentRouter {
			arState = "on"
		}
		foState := "off"
		if p.failoverEnabled() {
			foState = "on"
		}
		return a.ui.selectChoice(ctx, title, append(choices,
			choice{"Switch router (" + a.ui.provider + ")", providerSwitch},
			choice{"Toggle AgentRouter (" + arState + ")", agentRouterSwitch},
			choice{"Toggle failover (" + foState + ")", failoverSwitch},
		), selected)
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
