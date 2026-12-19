package main

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"

	"github.com/charmbracelet/x/term"
)

const help = `lazyagent — API key profiles for Codex and AGY (Antigravity CLI)

  lazy                      Open the profile menu
  lazy add <name>           Save a key using hidden input
  lazy list                 List profiles; [*] marks the last used profile
  lazy run [name] [-- ...]  Run a profile (or last used); pass extra flags after --
  lazy router [Codex|AGY]   Show or switch router (Codex or AGY)
  lazy agentrouter [on|off] Show or toggle AgentRouter usage (alias: ar)
  lazy model [name]         Choose or set model for the active mode ("default" clears)
  lazy setup [codex|agy]    Configure AgentRouter for Codex and/or AGY
  lazy balance [name]       Check one profile or all profiles
  lazy account <name>       Add console credentials for account balance
  lazy login <name>         Set up automatic daily bonus login
  lazy proxy <name>         Set a profile proxy; empty input clears it
  lazy remove <name>        Remove a profile after confirmation
  lazy export <file>        Export all profiles with a hidden password
  lazy import <file>        Import profiles from an encrypted export
  lazy install              Install lazy and update your user PATH
  lazy --help               Show this help

Names with spaces: lazy add "personal key"
Plain text mode: lazy --plain or lazy --plain add work
Enter keys and passwords only in hidden prompts, never as arguments.
`

type app struct {
	store       store
	ui          *ui
	console     consoleState
	balances    map[string]cachedBalance
	client      *balanceClient
	logins      map[profile]loginAttempt
	models      []modelInfo
	nativeUsage map[string]string
}

func (a *app) refreshNativeUsageHeader() {
	if a.ui == nil {
		return
	}
	if a.ui.agentRouter || (a.ui.provider != routerCodex && a.ui.provider != routerAGY) {
		a.ui.nativeUsage = ""
		return
	}
	if cached, ok := a.nativeUsage[a.ui.provider]; ok && cached != "" {
		a.ui.nativeUsage = cached
		return
	}
	if a.client != nil {
		a.ui.nativeUsage = "checking usage…"
	} else {
		a.ui.nativeUsage = ""
	}
}

type cachedBalance struct {
	profile profile
	result  balanceResult
	unit    *big.Rat
}

func (a *app) profileChoiceLabel(item profile, current string) string {
	label := (balanceResult{Name: item.Name}).profileLabel(nil)
	if cached, ok := a.balances[item.Name]; ok && cached.profile == item {
		label = cached.result.profileLabel(cached.unit)
	}
	if strings.EqualFold(item.Name, current) {
		return "[*] " + label
	}
	return "    " + label
}

func (a *app) refreshHeader(p profiles) {
	a.ui.current, a.ui.balance = "", ""
	if len(p.Profiles) == 0 {
		return
	}
	i := max(0, p.find(p.Last))
	item := p.Profiles[i]
	a.ui.current = item.Name
	if cached, ok := a.balances[item.Name]; ok && cached.profile == item {
		a.ui.balance = cached.result.summary(cached.unit)
	}
}

func main() { os.Exit(entry(os.Args[1:])) }

func entry(args []string) int {
	console := captureConsole()
	defer console.restore()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	plain := len(args) > 0 && args[0] == "--plain"
	if plain {
		args = args[1:]
	}
	u := newUI(plain)
	u.ctx = ctx
	errorUI := *u
	errorUI.output = os.Stderr
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Fprint(u.output, help)
		return 0
	}
	if !validArgs(args) {
		errorUI.notify(ctx, "Error: invalid command or argument count. See lazy --help.")
		return 2
	}
	if len(args) == 1 && args[0] == "install" {
		path, err := install(ctx)
		if err != nil {
			errorUI.notify(ctx, "Error: "+err.Error())
			return 1
		}
		u.notify(ctx, "Installed: "+path+"\nRestart your terminal to use lazy.")
		return 0
	}
	s, err := defaultStore()
	if err != nil {
		errorUI.notify(ctx, "Error: "+err.Error())
		return 1
	}
	a := app{store: s, ui: u, console: console, client: newBalanceClient()}
	code, err := a.execute(ctx, args)
	if errors.Is(err, errAborted) || errors.Is(err, context.Canceled) {
		return 130
	}
	if err != nil {
		errorUI.notify(ctx, "Error: "+err.Error())
		return 1
	}
	return code
}

func splitPassthroughArgs(args []string) ([]string, []string) {
	for i, arg := range args {
		if arg == "--" {
			return args[:i], args[i+1:]
		}
	}
	return args, nil
}

func validArgs(args []string) bool {
	cmdArgs, extra := splitPassthroughArgs(args)
	if len(extra) > 0 {
		if len(cmdArgs) == 0 || cmdArgs[0] != "run" {
			return false
		}
	}
	if len(cmdArgs) == 0 {
		return true
	}
	switch cmdArgs[0] {
	case "add", "remove", "account", "proxy", "login":
		return len(cmdArgs) == 2 && validateName(cmdArgs[1]) == nil
	case "run", "balance":
		return len(cmdArgs) == 1 || (len(cmdArgs) == 2 && validateName(cmdArgs[1]) == nil)
	case "model":
		if len(cmdArgs) == 1 {
			return true
		}
		if len(cmdArgs) != 2 {
			return false
		}
		v := strings.ToLower(strings.TrimSpace(cmdArgs[1]))
		return v == "default" || v == "clear" || v == "-" || validateModelName(cmdArgs[1]) == nil
	case "router":
		if len(cmdArgs) == 1 {
			return true
		}
		if len(cmdArgs) != 2 {
			return false
		}
		_, ok := parseRouterName(cmdArgs[1])
		return ok
	case "agentrouter", "ar":
		if len(cmdArgs) == 1 {
			return true
		}
		if len(cmdArgs) != 2 {
			return false
		}
		switch strings.ToLower(strings.TrimSpace(cmdArgs[1])) {
		case "on", "off", "toggle", "true", "false":
			return true
		}
		return false
	case "setup":
		if len(cmdArgs) == 1 {
			return true
		}
		if len(cmdArgs) != 2 {
			return false
		}
		_, ok := parseRouterName(cmdArgs[1])
		return ok || strings.EqualFold(strings.TrimSpace(cmdArgs[1]), "all")
	case "list", "install":
		return len(cmdArgs) == 1
	case "export", "extract", "import":
		return len(cmdArgs) == 2 && validateFilePath(cmdArgs[1]) == nil
	}
	return false
}

func (a *app) execute(ctx context.Context, args []string) (int, error) {
	cmdArgs, extra := splitPassthroughArgs(args)
	if len(cmdArgs) == 0 {
		return a.menu(ctx)
	}
	name := ""
	if len(cmdArgs) == 2 {
		name = cmdArgs[1]
	}
	switch cmdArgs[0] {
	case "add":
		return 0, a.add(ctx, name)
	case "remove":
		return 0, a.remove(ctx, name)
	case "run":
		return a.run(ctx, name, extra...)
	case "model":
		return 0, a.setModelCommand(ctx, name)
	case "router":
		return 0, a.setRouterCommand(ctx, name)
	case "agentrouter", "ar":
		return 0, a.setAgentRouterCommand(ctx, name)
	case "setup":
		return 0, a.setupCommand(ctx, name)
	case "balance":
		return 0, a.balance(ctx, name)
	case "account":
		return 0, a.account(ctx, name)
	case "login":
		return 0, a.configureLogin(ctx, name)
	case "proxy":
		return 0, a.setProxy(ctx, name)
	case "export", "extract":
		return 0, a.exportProfiles(ctx, name)
	case "import":
		return 0, a.importProfiles(ctx, name)
	case "list":
		p, err := a.store.load(ctx)
		if err != nil {
			return 1, err
		}
		a.refreshHeader(p)
		a.ui.header()
		if len(p.Profiles) == 0 {
			a.ui.report("No profiles yet. Add a key with: lazy add work")
		}
		for _, item := range p.Profiles {
			fmt.Fprintln(a.ui.output, profileLabel(item, p.Last))
		}
		return 0, nil
	}
	return 2, errors.New("unknown command; see lazy --help")
}

func (a *app) add(ctx context.Context, name string) error {
	var err error
	if name == "" {
		name, err = a.ui.inputValue(ctx, false)
		if err != nil {
			return err
		}
	}
	p, err := a.store.load(ctx)
	if err != nil {
		return err
	}
	a.refreshHeader(p)
	var previous *profile
	if i := p.find(name); i >= 0 {
		previous = &p.Profiles[i]
		yes, err := a.ui.confirm(ctx, "Replace the key for \""+previous.Name+"\"?")
		if err != nil {
			return err
		}
		if !yes {
			return nil
		}
	}
	key, err := a.ui.inputValue(ctx, true)
	if err != nil {
		return err
	}
	err = a.store.save(ctx, name, key, previous)
	key = ""
	if err != nil {
		return err
	}
	if !a.ui.inMenu {
		a.ui.report("Profile saved: " + name)
	}
	return nil
}

func (a *app) remove(ctx context.Context, name string) error {
	p, err := a.store.load(ctx)
	if err != nil {
		return err
	}
	a.refreshHeader(p)
	i := p.find(name)
	if i < 0 {
		return errNoProfile
	}
	yes, err := a.ui.confirm(ctx, "Remove profile \""+p.Profiles[i].Name+"\"?")
	if err != nil {
		return err
	}
	if !yes {
		return nil
	}
	if err := a.store.remove(ctx, p.Profiles[i]); err != nil {
		return err
	}
	delete(a.balances, p.Profiles[i].Name)
	delete(a.logins, p.Profiles[i])
	if !a.ui.inMenu {
		a.ui.report("Profile removed: " + p.Profiles[i].Name)
	}
	return nil
}

func (a *app) account(ctx context.Context, name string) error {
	p, err := a.store.load(ctx)
	if err != nil {
		return err
	}
	i := p.find(name)
	if i < 0 {
		return errNoProfile
	}
	a.refreshHeader(p)
	item := p.Profiles[i]
	if item.ConsoleToken != "" {
		yes, err := a.ui.confirm(ctx, "Replace console credentials for \""+item.Name+"\"?")
		if err != nil {
			return err
		}
		if !yes {
			return nil
		}
	}
	value, err := a.ui.inputField(ctx, "AgentRouter user ID", "Numeric ID of the same account as this API key.", false, func(v string) error {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil || id <= 0 {
			return errors.New("enter a positive numeric user ID")
		}
		return nil
	})
	if err != nil {
		return err
	}
	userID, _ := strconv.ParseInt(value, 10, 64)
	token, err := a.ui.inputField(ctx, "Console / system access token", "AgentRouter personal settings → Access token. Use the same account.", true, validateKey)
	if err != nil {
		return err
	}
	err = a.store.setAccount(ctx, item, userID, token)
	token = ""
	if err != nil {
		return err
	}
	if !a.ui.inMenu {
		a.ui.report("Console credentials saved for " + item.Name + ".")
	}
	if item.LoginUsername != "" && item.ConsoleUserID != userID {
		a.ui.report("Daily bonus login cleared because the account user ID changed.")
	}
	return nil
}

func (a *app) maybeSetupAgentRouter(ctx context.Context) error {
	if os.Getenv("LAZYAGENT_TEST_CHILD") != "" || a.ui == nil || a.ui.input == nil || !term.IsTerminal(a.ui.input.Fd()) {
		return nil
	}
	path, status, _ := codexAgentRouterStatus()
	if !status.ValidTOML || status.Ready() {
		return nil
	}
	yes, err := a.ui.confirm(ctx, "AgentRouter is not configured in "+path+". Set it up automatically?")
	if err != nil || !yes {
		return err
	}
	if _, err := ensureAgentRouterConfig(ctx); err != nil {
		return err
	}
	a.ui.agentRouter = true
	return nil
}

func (a *app) maybeSetupAGY(ctx context.Context) (string, error) {
	path, status, _ := agyAgentRouterStatus()
	if status.Ready {
		return path, nil
	}
	if os.Getenv("LAZYAGENT_TEST_CHILD") != "" || a.ui == nil || a.ui.input == nil || !term.IsTerminal(a.ui.input.Fd()) {
		return "", nil
	}
	if !status.ValidJSON {
		return "", fmt.Errorf("AGY config %s contains invalid JSON", path)
	}
	yes, err := a.ui.confirm(ctx, "AgentRouter is not configured for AGY in "+path+". Set it up automatically?")
	if err != nil {
		return "", err
	}
	if !yes {
		return "", nil
	}
	return ensureAGYConfig(ctx)
}

func codexAgentRouterArgs(baseURL, model string, extraArgs ...string) []string {
	args := []string{
		"--no-daemon",
		"-c", "model_provider=AgentRouter",
		"-c", "model_providers.AgentRouter.name=AgentRouter",
		"-c", "model_providers.AgentRouter.base_url=" + baseURL,
		"-c", "model_providers.AgentRouter.env_key=" + keyEnvironment,
		"-c", "model_providers.AgentRouter.wire_api=responses",
	}
	if model != "" {
		args = append(args, "-c", "model="+model)
	}
	return append(args, extraArgs...)
}

func codexDirectArgs(model string, extraArgs ...string) []string {
	args := []string{"--no-daemon"}
	if model != "" {
		args = append(args, "-m", model)
	}
	return append(args, extraArgs...)
}

func (a *app) run(ctx context.Context, name string, extraArgs ...string) (int, error) {
	loaded, loadErr := a.store.load(ctx)
	router := routerCodex
	useAR := providerStatus() == legacyRouterAgentRouter
	model := ""
	autoFailover := true
	if loadErr == nil {
		router = loaded.activeRouter()
		useAR = loaded.useAgentRouter()
		model = loaded.modelFor(router, useAR)
		autoFailover = loaded.failoverEnabled()
	}
	if router == routerAGY {
		return a.runAGY(ctx, name, useAR, model, autoFailover, extraArgs...)
	}
	path, err := findCodex()
	if err != nil {
		return 1, err
	}
	item, err := a.store.selectProfile(ctx, name)
	if err != nil {
		return 1, err
	}
	if useAR {
		if err := a.maybeSetupAgentRouter(ctx); err != nil {
			return 1, err
		}
	}
	key, err := item.decrypt()
	if err != nil {
		return 1, err
	}
	defer clear(key)
	var (
		cmd *exec.Cmd
		gw  *failoverGateway
	)
	isTestChild := os.Getenv("LAZYAGENT_TEST_CHILD") != ""
	if autoFailover && !isTestChild && useAR {
		if started, gwErr := startFailoverGateway(a.store, item, agentRouterBaseURL(), a.balances, nil); gwErr == nil {
			gw = started
			defer gw.Close()
			args := codexAgentRouterArgs(gw.BaseURL(), model, extraArgs...)
			cmd, err = codexCommand(path, gw.sessionToken, args...)
			if err != nil {
				return 1, err
			}
			cmd.Env = loopbackNoProxyEnvironment(cmd.Env)
		}
	}
	if cmd == nil {
		var args []string
		if !isTestChild {
			if useAR {
				args = codexAgentRouterArgs(agentRouterBaseURL(), model, extraArgs...)
			} else {
				args = codexDirectArgs(model, extraArgs...)
			}
		} else {
			args = extraArgs
		}
		cmd, err = codexCommand(path, string(key), args...)
		if err != nil {
			return 1, err
		}
		proxy, err := item.proxy()
		if err != nil {
			return 1, err
		}
		cmd.Env = proxyEnvironment(cmd.Env, proxy)
	}
	defer func() { cmd.Env = nil }()
	if a.pendingLogin(item) {
		attempt := a.tryLogin(ctx, item)
		if ctx.Err() != nil {
			return 130, errAborted
		}
		launchUI := *a.ui
		launchUI.inMenu = false
		launchUI.notify(ctx, item.Name+": "+attempt.message())
	}
	if ctx.Err() != nil {
		return 130, errAborted
	}
	a.console.restore()
	return runChild(cmd, os.Stdin, os.Stdout, os.Stderr)
}

func (a *app) runAGY(ctx context.Context, name string, useAR bool, model string, autoFailover bool, extraArgs ...string) (int, error) {
	path, err := findAGY()
	if err != nil {
		return 1, err
	}
	if !useAR {
		cmd, err := agyDirectCommand(path, model, extraArgs...)
		if err != nil {
			return 1, err
		}
		if item, selErr := a.store.selectProfile(ctx, name); selErr == nil {
			if proxy, pErr := item.proxy(); pErr == nil {
				cmd.Env = proxyEnvironment(cmd.Env, proxy)
			}
		}
		defer func() { cmd.Env = nil }()
		if ctx.Err() != nil {
			return 130, errAborted
		}
		a.console.restore()
		return runChild(cmd, os.Stdin, os.Stdout, os.Stderr)
	}
	item, err := a.store.selectProfile(ctx, name)
	if err != nil {
		return 1, err
	}
	settingsPath, err := a.maybeSetupAGY(ctx)
	if err != nil {
		return 1, err
	}
	key, err := item.decrypt()
	if err != nil {
		return 1, err
	}
	defer clear(key)
	var (
		cmd *exec.Cmd
		gw  *failoverGateway
	)
	if autoFailover && os.Getenv("LAZYAGENT_TEST_CHILD") == "" {
		if started, gwErr := startFailoverGateway(a.store, item, agentRouterOrigin, a.balances, nil); gwErr == nil {
			gw = started
			defer gw.Close()
			cmd, err = agyCommand(path, gw.sessionToken, gw.BaseURL(), settingsPath, model, extraArgs...)
			if err != nil {
				return 1, err
			}
			cmd.Env = loopbackNoProxyEnvironment(cmd.Env)
		}
	}
	if cmd == nil {
		cmd, err = agyCommand(path, string(key), agentRouterOrigin, settingsPath, model, extraArgs...)
		if err != nil {
			return 1, err
		}
		proxy, err := item.proxy()
		if err != nil {
			return 1, err
		}
		cmd.Env = proxyEnvironment(cmd.Env, proxy)
	}
	defer func() { cmd.Env = nil }()
	if a.pendingLogin(item) {
		attempt := a.tryLogin(ctx, item)
		if ctx.Err() != nil {
			return 130, errAborted
		}
		launchUI := *a.ui
		launchUI.inMenu = false
		launchUI.notify(ctx, item.Name+": "+attempt.message())
	}
	if ctx.Err() != nil {
		return 130, errAborted
	}
	a.console.restore()
	return runChild(cmd, os.Stdin, os.Stdout, os.Stderr)
}

func modelChoiceLabel(model string) string {
	if model == "" {
		return "[m] Switch model (default)"
	}
	return "[m] Switch model (" + model + ")"
}

func (a *app) cycleRouter(ctx context.Context) error {
	current := a.ui.provider
	if !isValidRouter(current) {
		current = routerCodex
	}
	next := nextRouter(current)
	if a.store.path != "" {
		if err := a.store.setRouter(ctx, next); err != nil {
			return err
		}
		if p, err := a.store.load(ctx); err == nil {
			a.ui.agentRouter = p.useAgentRouter()
			a.ui.model = p.modelFor(next, a.ui.agentRouter)
		}
	}
	a.ui.provider = next
	return nil
}

func (a *app) toggleAgentRouter(ctx context.Context) (bool, error) {
	var next bool
	if a.store.path != "" {
		var err error
		next, err = a.store.toggleAgentRouter(ctx)
		if err != nil {
			return false, err
		}
		syncCodexProvider(ctx, next)
		if p, err := a.store.load(ctx); err == nil {
			a.ui.provider = p.activeRouter()
			a.ui.model = p.modelFor(a.ui.provider, next)
		}
	} else {
		next = !a.ui.agentRouter
		syncCodexProvider(ctx, next)
	}
	a.ui.agentRouter = next
	return next, nil
}

func (a *app) selectModel(ctx context.Context) error {
	p, err := a.store.load(ctx)
	if err != nil {
		return err
	}
	router := p.activeRouter()
	useAR := p.useAgentRouter()
	currentModel := p.modelFor(router, useAR)
	a.refreshHeader(p)
	a.ui.provider = router
	a.ui.agentRouter = useAR
	a.ui.model = currentModel

	if len(a.models) == 0 && a.client != nil && useAR {
		if fetched, fetchErr := a.client.fetchModels(ctx, p.Profiles); fetchErr == nil && len(fetched) > 0 {
			a.models = fetched
		}
	}

	opts := modelsForRouter(router, useAR, a.models, codexConfigModels())
	// Ensure the currently saved custom model appears in the picker if not already listed.
	if currentModel != "" {
		found := false
		for _, opt := range opts {
			if strings.EqualFold(opt.ID, currentModel) {
				found = true
				break
			}
		}
		if !found {
			opts = append(opts, modelOption{ID: currentModel, Label: currentModel + "  (current)"})
		}
	}

	const customModelChoice = -100
	choices := make([]choice, 0, len(opts)+1)
	selected := 0
	for i, opt := range opts {
		label := opt.Label
		if strings.EqualFold(opt.ID, currentModel) {
			label = "[*] " + label
			selected = i
		} else {
			label = "    " + label
		}
		choices = append(choices, choice{label: label, value: i})
	}
	choices = append(choices, choice{label: "[+] Custom model…", value: customModelChoice})

	targetTitle := router
	if useAR {
		targetTitle += " (AgentRouter)"
	}
	picked, err := a.ui.selectChoice(ctx, "Model for "+targetTitle, choices, selected)
	if err != nil {
		return err
	}
	var chosen string
	if picked == customModelChoice {
		chosen, err = a.ui.inputField(ctx, "Model ID for "+targetTitle, "For example: deepseek-v4.1-flash or gemini-4-neon", false, validateModelName)
		if err != nil {
			return err
		}
	} else {
		chosen = opts[picked].ID
	}
	if err := a.store.setModel(ctx, router, useAR, chosen); err != nil {
		return err
	}
	a.ui.model = chosen
	if !a.ui.inMenu {
		if chosen == "" {
			a.ui.report("Model for " + targetTitle + " reset to default.")
		} else {
			a.ui.report("Model for " + targetTitle + " set to " + chosen + ".")
		}
	}
	return nil
}

func (a *app) setModelCommand(ctx context.Context, name string) error {
	if name == "" {
		return a.selectModel(ctx)
	}
	p, err := a.store.load(ctx)
	if err != nil {
		return err
	}
	router := p.activeRouter()
	useAR := p.useAgentRouter()
	chosen := strings.TrimSpace(name)
	switch strings.ToLower(chosen) {
	case "default", "clear", "-":
		chosen = ""
	}
	if err := a.store.setModel(ctx, router, useAR, chosen); err != nil {
		return err
	}
	targetTitle := router
	if useAR {
		targetTitle += " (AgentRouter)"
	}
	if chosen == "" {
		a.ui.report("Model for " + targetTitle + " reset to default.")
	} else {
		a.ui.report("Model for " + targetTitle + " set to " + chosen + ".")
	}
	return nil
}

func (a *app) setRouterCommand(ctx context.Context, name string) error {
	p, err := a.store.load(ctx)
	if err != nil {
		return err
	}
	if name == "" {
		router := p.activeRouter()
		useAR := p.useAgentRouter()
		model := p.modelFor(router, useAR)
		arLabel := "direct"
		if useAR {
			arLabel = "AgentRouter"
		}
		if model == "" {
			fmt.Fprintf(a.ui.output, "%s (%s, default model)\n", router, arLabel)
		} else {
			fmt.Fprintf(a.ui.output, "%s (%s, %s)\n", router, arLabel, model)
		}
		return nil
	}
	target, ok := parseRouterName(name)
	if !ok {
		return errors.New("unknown router; choose Codex or AGY")
	}
	if err := a.store.setRouter(ctx, target); err != nil {
		return err
	}
	a.ui.report("Router set to " + target + ".")
	return nil
}

func (a *app) setAgentRouterCommand(ctx context.Context, arg string) error {
	p, err := a.store.load(ctx)
	if err != nil {
		return err
	}
	if arg == "" {
		if p.useAgentRouter() {
			fmt.Fprintln(a.ui.output, "AgentRouter: on")
		} else {
			fmt.Fprintln(a.ui.output, "AgentRouter: off")
		}
		return nil
	}
	var next bool
	switch strings.ToLower(strings.TrimSpace(arg)) {
	case "on", "true":
		next = true
	case "off", "false":
		next = false
	case "toggle":
		next = !p.useAgentRouter()
	default:
		return errors.New("use on, off, or toggle")
	}
	if err := a.store.setAgentRouter(ctx, next); err != nil {
		return err
	}
	syncCodexProvider(ctx, next)
	if next {
		a.ui.report("AgentRouter enabled.")
	} else {
		a.ui.report("AgentRouter disabled.")
	}
	return nil
}

func (a *app) setupCommand(ctx context.Context, target string) error {
	runCodex, runAGY := true, true
	if target != "" && !strings.EqualFold(strings.TrimSpace(target), "all") {
		router, ok := parseRouterName(target)
		if !ok {
			return errors.New("unknown target; choose codex, agy, or all")
		}
		runCodex = router == routerCodex
		runAGY = router == routerAGY
	}
	var done []string
	if runCodex {
		path, err := ensureAgentRouterConfig(ctx)
		if err != nil {
			return err
		}
		done = append(done, "Codex: "+path)
	}
	if runAGY {
		path, err := ensureAGYConfig(ctx)
		if err != nil {
			return err
		}
		done = append(done, "AGY: "+path)
	}
	a.ui.report("AgentRouter configured (" + strings.Join(done, " · ") + ").")
	return nil
}

func (a *app) balance(ctx context.Context, name string) error {
	p, err := a.store.load(ctx)
	if err != nil {
		return err
	}
	a.refreshHeader(p)
	items := p.Profiles
	if name != "" {
		i := p.find(name)
		if i < 0 {
			return errNoProfile
		}
		items = p.Profiles[i : i+1]
	}
	if len(items) == 0 {
		a.ui.report("No profiles yet. Add a key with: lazy add work")
		return nil
	}
	results, unit, err := a.ui.checkBalances(ctx, items, a.client)
	if err != nil {
		return err
	}
	if a.balances == nil {
		a.balances = make(map[string]cachedBalance)
	}
	for i, result := range results {
		a.balances[result.Name] = cachedBalance{items[i], result, unit}
		if !a.ui.inMenu || a.ui.plain {
			fmt.Fprintf(a.ui.output, "%s\n%s\n", result.Name, result.details(unit))
		}
	}
	a.refreshHeader(p)
	if a.ui.inMenu && !a.ui.plain {
		a.ui.setNotice("")
		if err := a.ui.showBalances(ctx, results, unit); err != nil {
			return err
		}
	}
	return nil
}

const (
	manageProfiles = -(iota + 1)
	accountSettings
	transferProfiles
	dailyBonus
	modelSwitch
	providerSwitch
	agentRouterSwitch
	failoverSwitch
)

func (a *app) manage(ctx context.Context, p profiles, options []choice, selected int) error {
	if len(p.Profiles) == 0 {
		return a.add(ctx, "")
	}
	action, err := a.ui.selectChoice(ctx, "Manage profiles", []choice{{"Add key", 0}, {"Remove profile", 1}}, 0)
	if err != nil {
		return err
	}
	if action == 0 {
		return a.add(ctx, "")
	}
	index, err := a.ui.selectChoice(ctx, "Remove profile", options, selected)
	if err != nil {
		return err
	}
	return a.remove(ctx, p.Profiles[index].Name)
}

func (a *app) menu(ctx context.Context) (int, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	a.ui.inMenu = true
	defer func() { a.ui.inMenu = false }()
	var startup *loginBatch
	for first := true; ; first = false {
		p, err := a.store.load(ctx)
		if err != nil {
			return 1, err
		}
		if first {
			startup = a.startLogins(ctx, p.Profiles)
		}
		if a.ui.plain && startup != nil && !startup.reported {
			if startup.wait(ctx) != nil {
				return 130, errAborted
			}
			message, successful := a.finishLogins(startup)
			a.ui.report(message)
			if successful {
				if err := a.balance(ctx, ""); err != nil {
					return 0, err
				}
			}
		}
		a.refreshHeader(p)
		a.ui.provider = p.activeRouter()
		a.ui.agentRouter = p.useAgentRouter()
		a.ui.model = p.modelFor(a.ui.provider, a.ui.agentRouter)
		if a.ui.plain && !a.ui.agentRouter && a.client != nil {
			if a.nativeUsage == nil {
				a.nativeUsage = make(map[string]string)
			}
			if _, ok := a.nativeUsage[a.ui.provider]; !ok {
				a.nativeUsage[a.ui.provider] = fetchNativeUsage(ctx, a.ui.provider)
			}
		}
		a.refreshNativeUsageHeader()
		if a.ui.plain {
			a.ui.header()
		}
		options := make([]choice, 0, len(p.Profiles)+6)
		for i, item := range p.Profiles {
			options = append(options, choice{a.profileChoiceLabel(item, a.ui.current), i})
		}
		selected := max(0, p.find(p.Last))
		if len(p.Profiles) == 0 {
			options = append(options, choice{"[+] Add key", manageProfiles}, choice{"[↔] Export / Import", transferProfiles}, choice{modelChoiceLabel(a.ui.model), modelSwitch})
			selected = manageProfiles
		} else {
			options = append(options, choice{"[±] Manage profiles", manageProfiles}, choice{"[=] Set up account balance", accountSettings}, choice{"[↔] Export / Import", transferProfiles}, choice{"[!] Set up daily bonus", dailyBonus}, choice{modelChoiceLabel(a.ui.model), modelSwitch})
		}
		action, err := a.selectMain(ctx, p, options, selected, startup)
		if err != nil {
			return 0, err
		}
		a.ui.setNotice("")
		switch action {
		case manageProfiles:
			err = a.manage(ctx, p, options[:len(p.Profiles)], selected)
		case transferProfiles:
			err = a.transferProfiles(ctx)
		case modelSwitch:
			err = a.selectModel(ctx)
		case providerSwitch:
			err = a.cycleRouter(ctx)
		case agentRouterSwitch:
			_, err = a.toggleAgentRouter(ctx)
		case failoverSwitch:
			_, err = a.store.toggleAutoFailover(ctx)
		case accountSettings, dailyBonus:
			options = options[:len(p.Profiles)]
			title := "Set up account balance"
			configure := a.account
			if action == dailyBonus {
				title = "Set up daily bonus"
				configure = a.configureLogin
			}
			var index int
			index, err = a.ui.selectChoice(ctx, title, options, selected)
			if err == nil {
				err = configure(ctx, p.Profiles[index].Name)
			}
		default:
			if startup != nil && !startup.reported {
				if startup.wait(ctx) != nil {
					return 130, errAborted
				}
				message, _ := a.finishLogins(startup)
				launchUI := *a.ui
				launchUI.inMenu = false
				launchUI.notify(ctx, message)
			}
			return a.run(ctx, p.Profiles[action].Name)
		}
		if ctx.Err() != nil {
			return 130, errAborted
		}
		if err != nil && !errors.Is(err, errAborted) {
			a.ui.report("Error: " + err.Error())
		}
	}
}
