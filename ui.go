package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/term"
)

var errAborted = errors.New("action canceled")

type ui struct {
	plain          bool
	input          *os.File
	output         io.Writer
	reader         *bufio.Reader
	current        string
	balance        string
	nativeUsage    string
	provider       string
	agentRouter    bool
	model          string
	notice         string
	noticeID       uint64
	noticeDeadline time.Time
	ctx            context.Context
	inMenu         bool
	width          int
	height         int
}

type choice struct {
	label string
	value int
}

func newUI(plain bool) *ui {
	_, noColor := os.LookupEnv("NO_COLOR")
	plain = plain || noColor || os.Getenv("TERM") == "dumb" || !term.IsTerminal(os.Stdin.Fd()) || !term.IsTerminal(os.Stdout.Fd())
	if !plain {
		plain = !enableANSI()
	}
	width := 76
	height := 0
	if columns, rows, err := term.GetSize(os.Stdout.Fd()); err == nil {
		width, height = min(width, max(1, columns-2)), rows
	}
	return &ui{plain: plain, input: os.Stdin, output: os.Stdout, reader: bufio.NewReader(os.Stdin), width: width, height: height}
}

var logo = []string{
	`█      ███  █████ █   █  ███   ████ █████ █   █ █████`,
	`█▓    █ ▓▓█  ▓▓█▓▓ █ █ ▓█ ▓▓█ █ ▓▓▓▓█▓▓▓▓▓██  █▓ ▓█▓▓▓`,
	`█▓░   █████▓  █░▓░░ █ ▓ █████▓█▓ ██░████░░█▓█ █▓░ █▓░░░`,
	`█▓░   █▓▓▓█▓░█ ▓ ░  █▓ ░█▓▓▓█▓█▓░ █▓█▓▓▓▓ █▓░██▓░ █▓░`,
	`█████ █▓░░█▓█████   █▓░ █▓░░█▓░███ ▓█████░█▓░ █▓░ █▓░`,
	` ▓▓▓▓▓ ▓░  ▓░▓▓▓▓▓   ▓░  ▓░  ▓░ ▓▓▓ ░▓▓▓▓▓ ▓░  ▓░  ▓░`,
	`  ░░░░░ ░   ░ ░░░░░   ░   ░   ░  ░░░  ░░░░░ ░   ░   ░`,
}

func gradientLogo() string {
	width := 0
	for _, line := range logo {
		width = max(width, len([]rune(line)))
	}
	var art strings.Builder
	for y, line := range logo {
		if y > 0 {
			art.WriteByte('\n')
		}
		for x, char := range []rune(line) {
			if char == ' ' {
				art.WriteByte(' ')
				continue
			}
			shine := 200 * x / (width - 1)
			if shine > 100 {
				shine = 200 - shine
			}
			red := 147 + 98*shine/100
			green := 159 + 89*shine/100
			blue := 177 + 75*shine/100
			if char == '▓' {
				red, green, blue = red/2, green/2, blue/2
			}
			if char == '░' {
				red, green, blue = red/4, green/4, blue/4
			}
			style := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(fmt.Sprintf("#%02x%02x%02x", red, green, blue)))
			art.WriteString(style.Render(string(char)))
		}
	}
	return art.String()
}

func lazyTheme(dark bool) *huh.Styles {
	t := huh.ThemeCharm(dark)
	accent := lipgloss.Color("#D8DFE8")
	t.Form.Base = t.Form.Base.Foreground(lipgloss.Color("#CFD5DE"))
	t.Focused.Base = t.Focused.Base.BorderForeground(lipgloss.Color("#454E5E")).PaddingLeft(1).MarginBottom(0)
	t.Blurred.Base = t.Blurred.Base.PaddingLeft(1).MarginBottom(0)
	t.Focused.Option = t.Focused.Option.Foreground(lipgloss.Color("#C1C9D4"))
	t.Focused.UnselectedOption = t.Focused.UnselectedOption.Foreground(lipgloss.Color("#C1C9D4"))
	t.Focused.Description = t.Focused.Description.Foreground(lipgloss.Color("#9BA6B5"))
	t.Focused.Title = t.Focused.Title.Foreground(accent)
	t.Focused.SelectSelector = t.Focused.SelectSelector.Foreground(accent)
	t.Focused.SelectedOption = t.Focused.SelectedOption.Foreground(accent)
	t.Focused.NextIndicator = t.Focused.NextIndicator.Foreground(accent)
	t.Focused.PrevIndicator = t.Focused.PrevIndicator.Foreground(accent)
	t.Focused.TextInput.Cursor = t.Focused.TextInput.Cursor.Foreground(accent)
	t.Focused.TextInput.Prompt = t.Focused.TextInput.Prompt.Foreground(accent)
	t.Focused.TextInput.Text = t.Focused.TextInput.Text.Foreground(accent)
	t.Focused.FocusedButton = t.Focused.FocusedButton.Background(accent).Foreground(lipgloss.Color("#171B22"))
	t.Group.Title = t.Focused.Title.MarginBottom(0)
	t.Group.Description = t.Focused.Description.MarginBottom(0)
	t.Blurred.Title = t.Focused.Title
	t.Blurred.SelectSelector = t.Blurred.SelectSelector.SetString("  ")
	t.Blurred.SelectedOption = t.Focused.UnselectedOption
	t.Blurred.UnselectedOption = t.Focused.UnselectedOption
	return t
}

func (u *ui) heading() string {
	title := u.provider
	if title == "" {
		title = "lazyagent"
	}
	if !u.plain {
		title = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#D8DFE8")).Render(title)
	}
	if u.model != "" {
		title += " · " + u.model
	}
	var right string
	if (u.provider == routerCodex || u.provider == routerAGY) && !u.agentRouter {
		usage := u.nativeUsage
		if usage == "" {
			usage = "usage not checked"
		}
		right = usage
	} else {
		current, balance := u.current, u.balance
		if current == "" {
			current = "no profile selected"
		}
		if balance == "" {
			balance = "balance not checked"
		}
		right = current + " · " + balance
	}
	heading := title + " / " + right
	if !u.plain && u.width >= 55 && (u.height == 0 || u.height >= 20) {
		heading = gradientLogo() + "\n" + heading
	}
	return heading
}

func (u *ui) header() { fmt.Fprintln(u.output, u.heading()+"\n") }

func (u *ui) report(message string) {
	u.notify(u.ctx, message)
}

func (u *ui) makeForm(fields ...huh.Field) (*huh.Form, *huh.Group) {
	keys := huh.NewDefaultKeyMap()
	keys.Quit.SetKeys("esc", "ctrl+c")
	keys.Select.Filter.SetEnabled(false)
	width := 76
	if columns, rows, err := term.GetSize(u.input.Fd()); err == nil {
		width, u.height = min(width, max(1, columns-2)), rows
	} else if out, ok := u.output.(*os.File); ok {
		if columns, rows, err := term.GetSize(out.Fd()); err == nil {
			width, u.height = min(width, max(1, columns-2)), rows
		}
	}
	u.width = width
	group := huh.NewGroup(fields...).Title(u.heading()).Description(u.noticeText())
	form := huh.NewForm(group).WithInput(u.input).WithOutput(u.output).
		WithAccessible(false).WithTheme(huh.ThemeFunc(lazyTheme)).WithKeyMap(keys).
		WithShowHelp(false).WithWidth(width).WithViewHook(func(view tea.View) tea.View {
		view.AltScreen = true
		return view
	})
	return form, group
}

func (u *ui) form(ctx context.Context, field huh.Field) error {
	form, group := u.makeForm(field)
	_, err := tea.NewProgram(noticeForm{u, form, group}, tea.WithInput(u.input), tea.WithOutput(u.output), tea.WithContext(ctx)).Run()
	if form.State == huh.StateAborted || ctx.Err() != nil {
		return errAborted
	}
	if err != nil {
		return errors.New("could not open the menu; try lazy --plain")
	}
	return nil
}

func (u *ui) line(ctx context.Context, prompt string) (string, error) {
	if ctx.Err() != nil {
		return "", errAborted
	}
	fmt.Fprint(u.output, prompt+": ")
	value, err := u.reader.ReadString('\n')
	if ctx.Err() != nil || (err != nil && (err != io.EOF || value == "")) {
		return "", errAborted
	}
	value = strings.TrimSpace(value)
	if value == "\x1b" {
		return "", errAborted
	}
	return value, nil
}

func (u *ui) selectChoice(ctx context.Context, title string, options []choice, selected int) (int, error) {
	if len(options) == 0 {
		return 0, errAborted
	}
	if !u.plain {
		items := make([]huh.Option[int], len(options))
		for i, item := range options {
			items[i] = huh.NewOption(item.label, item.value)
		}
		err := u.form(ctx, huh.NewSelect[int]().Title(title).
			Description("↑/↓ select · Enter open · Esc back").
			Options(items...).Value(&selected).Height(min(10, len(items))+3))
		return selected, err
	}
	fmt.Fprintln(u.output, title)
	defaultNumber := 1
	for i, item := range options {
		if i > 0 && options[i-1].value >= 0 && item.value < 0 {
			fmt.Fprintln(u.output, "\nActions")
		}
		fmt.Fprintf(u.output, "  %d. %s\n", i+1, item.label)
		if item.value == selected {
			defaultNumber = i + 1
		}
	}
	for {
		value, err := u.line(ctx, fmt.Sprintf("Number [Enter = %d, 0 = back]", defaultNumber))
		if err != nil {
			return 0, err
		}
		if value == "0" {
			return 0, errAborted
		}
		if value == "" {
			return options[defaultNumber-1].value, nil
		}
		n, err := strconv.Atoi(value)
		if err == nil && n > 0 && n <= len(options) {
			return options[n-1].value, nil
		}
		u.notify(ctx, "Enter a number from the list.")
	}
}

func (u *ui) confirm(ctx context.Context, title string) (bool, error) {
	var yes bool
	if !u.plain {
		err := u.form(ctx, huh.NewConfirm().Title(title).Description("←/→ select · Enter confirm · Esc cancel").
			Affirmative("Yes").Negative("No").Value(&yes))
		return yes, err
	}
	for {
		answer, err := u.line(ctx, title+" [y/N]")
		if err != nil {
			return false, err
		}
		switch strings.ToLower(answer) {
		case "да", "д", "y", "yes":
			return true, nil
		case "", "нет", "н", "n", "no":
			return false, nil
		}
		u.notify(ctx, "Enter yes or no.")
	}
}

func (u *ui) inputValue(ctx context.Context, secret bool) (string, error) {
	title, description, validate := "Profile name", "For example: work or personal key", validateName
	if secret {
		title, description, validate = "AgentRouter key", "Paste your key. Input is hidden.", validateKey
	}
	return u.inputField(ctx, title, description, secret, validate)
}

func (u *ui) inputField(ctx context.Context, title, description string, secret bool, validate func(string) error) (string, error) {
	return u.readField(ctx, title, description, secret, true, validate)
}

func (u *ui) inputPassword(ctx context.Context, title, description string) (string, error) {
	return u.readField(ctx, title, description, true, false, validateLoginPassword)
}

func (u *ui) readField(ctx context.Context, title, description string, secret, trim bool, validate func(string) error) (string, error) {
	normalize := func(value string) string {
		if trim {
			return strings.TrimSpace(value)
		}
		return value
	}
	var value string
	if !u.plain {
		field := huh.NewInput().Title(title).Description(description + " · Enter continue · Esc cancel").
			Value(&value).Validate(func(v string) error { return validate(normalize(v)) })
		if secret {
			field.EchoMode(huh.EchoModePassword)
		}
		if err := u.form(ctx, field); err != nil {
			return "", err
		}
		return normalize(value), nil
	}
	for {
		if secret {
			if !term.IsTerminal(u.input.Fd()) {
				return "", errors.New("hidden input requires an interactive terminal without redirected input")
			}
			fmt.Fprint(u.output, title+" (hidden input): ")
			data, err := term.ReadPassword(u.input.Fd())
			fmt.Fprintln(u.output)
			if err != nil || ctx.Err() != nil {
				clear(data)
				return "", errAborted
			}
			value = normalize(string(data))
			clear(data)
		} else {
			var err error
			value, err = u.line(ctx, title)
			if err != nil {
				return "", err
			}
		}
		if err := validate(value); err != nil {
			u.notify(ctx, err.Error())
			continue
		}
		return value, nil
	}
}

type balancesReady struct {
	results []balanceResult
	unit    *big.Rat
}

type balanceProgress struct {
	ctx     context.Context
	items   []profile
	heading string
	result  *balancesReady
	client  *balanceClient
}

func (m balanceProgress) Init() tea.Cmd {
	return func() tea.Msg {
		results, unit := m.client.check(m.ctx, m.items)
		return balancesReady{results, unit}
	}
}

func (m balanceProgress) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case balancesReady:
		m.result = &msg
		return m, tea.Quit
	case tea.KeyPressMsg:
		if msg.String() == "esc" || msg.String() == "ctrl+c" {
			return m, tea.Quit
		}
	}
	return m, nil
}

func (m balanceProgress) View() tea.View {
	view := tea.NewView(m.heading + "\n\nChecking balances…\n\nEsc cancel")
	view.AltScreen = true
	return view
}

func (u *ui) checkBalances(ctx context.Context, items []profile, client *balanceClient) ([]balanceResult, *big.Rat, error) {
	if u.plain || !u.inMenu {
		fmt.Fprintln(u.output, "Checking balances…")
		results, unit := client.check(ctx, items)
		return results, unit, ctx.Err()
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	model, err := tea.NewProgram(balanceProgress{ctx: ctx, items: items, heading: u.heading(), client: client},
		tea.WithInput(u.input), tea.WithOutput(u.output), tea.WithContext(ctx)).Run()
	if err != nil {
		return nil, nil, errAborted
	}
	result := model.(balanceProgress).result
	if result == nil {
		return nil, nil, errAborted
	}
	return result.results, result.unit, nil
}

func (u *ui) showBalances(ctx context.Context, results []balanceResult, unit *big.Rat) error {
	selected := 0
	options := make([]huh.Option[int], len(results))
	for i, result := range results {
		options[i] = huh.NewOption(result.profileLabel(unit), i)
	}
	err := u.form(ctx, huh.NewSelect[int]().Title("Balances").Options(options...).Value(&selected).
		DescriptionFunc(func() string { return results[selected].details(unit) + "\n\n↑/↓ profiles · Enter/Esc back" }, &selected).
		Height(min(10, len(options))))
	if errors.Is(err, errAborted) && ctx.Err() == nil {
		return nil
	}
	return err
}

func profileLabel(item profile, last string) string {
	marker := "   "
	if strings.EqualFold(item.Name, last) {
		marker = "[*]"
	}
	return marker + " " + item.Name + "  ********"
}
