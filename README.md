# lazyagent

API key profiles for Codex and AGY (Antigravity CLI), on Windows and macOS. Each profile can also save AgentRouter console credentials and its own HTTP or HTTPS proxy.

Codex (`codex`) and/or Antigravity CLI (`agy`) must be installed in your PATH. On first launch for a router, Lazy offers to auto-configure AgentRouter in `~/.codex/config.toml` (for Codex) or `~/.gemini/antigravity-cli/agentrouter.json` (for AGY).

Download the Windows ZIP or the macOS archive for your processor from GitHub Releases or `dist/`. The macOS archives contain an executable named `lazy`.

On Windows, extract the ZIP and run `lazy.exe install` in PowerShell or CMD. On macOS, extract the archive and run `./lazy install` in Terminal. Restart your terminal after installation. macOS installation supports zsh and bash and puts the executable in `~/.local/bin`.

Run `lazy` to open the menu. **Manage profiles** contains **Add key** and **Remove profile**. **Export / Import** lets you choose either operation. With no profiles saved, the menu opens Add or Import directly.

Press `\` in the menu to switch routers (`Codex` ↔ `AGY`). Press `a` to toggle **AgentRouter** on or off — when on, the header shows your active AgentRouter profile and balance; when off, it shows your native Codex (`rate_limits` / login status) or AGY (`agy usage`) quota status and launches Codex or AGY directly with your default account. Press `m` or choose **[m] Switch model** to pick a model (fetching live models from AgentRouter `/api/pricing` with offline presets and custom model input, remembered per router and AgentRouter mode). Press `]` to toggle automatic API key failover across profiles (supported for both Codex and AGY via the local failover gateway).

Codex launches with AgentRouter enabled pass `--no-daemon` and explicit `-c model_provider=AgentRouter`, `-c model=...`, and `-c model_providers.AgentRouter.*` flags. AGY launches with AgentRouter enabled invoke `agy` directly with `--settings ~/.gemini/antigravity-cli/agentrouter.json`, `GEMINI_API_KEY`, `GOOGLE_GEMINI_BASE_URL`, and optional `--model`. Run `lazy setup [codex|agy]` anytime to set up AgentRouter configuration files automatically.

```text
lazy add work
lazy run work
lazy run work -- --search
lazy router AGY
lazy agentrouter on
lazy model deepseek-v4.1-flash
lazy setup agy
lazy balance work
lazy account work
lazy login work
lazy proxy work
lazy export profiles.lazyagent
lazy import profiles.lazyagent
lazy list
lazy remove work
```

Use quotes around names or paths containing spaces. `lazy --plain` uses numbered choices and plain text; secret prompts still require an interactive terminal. `lazy --help` lists all commands.

Notifications, including errors, clear after five seconds. A new notification gets its own five seconds. In interactive terminals, command notifications clear before returning to the prompt or launching Codex; redirected output keeps messages as ordinary log lines.

Run `lazy account work` to save the account user ID and system access token, then `lazy login work` to enable automatic daily bonus login. Enter your AgentRouter username and the password set on AgentRouter in the hidden prompt. GitHub users can set or reset an AgentRouter-specific password on the website first. Setup verifies that the login belongs to the saved user ID before storing it. Empty username input disables automatic login; changing the account user ID also clears it.

When you open `lazy`, it attempts daily bonus login once for every profile with saved login credentials, using each profile’s proxy. The menu shows a summary and refreshes balances after successful logins. If you choose a profile while claims are pending, Lazy finishes the batch before starting Codex. `lazy run work` attempts only the chosen profile. AgentRouter decides whether a login receives a bonus. Login failures allow other claims and Codex to continue. System access tokens only read balances. A provider protection page may require manual website login.

Exports include all profiles, API keys, console credentials, login usernames and passwords, proxy URLs, and the selected profile. Enter and confirm an export password of at least 12 characters in the hidden prompts. Keep that password to import the file on another computer. Exports use AES-256-GCM with PBKDF2-SHA256 and a fresh salt. Choose a new filename for each export.

Imports merge into the existing store and ask before replacing matching names. Replacement includes that profile's API key, console credentials, daily bonus login, and proxy. Other profiles and the current selection are preserved. Incorrect passwords, damaged exports, concurrent changes to matching profiles, and failed writes leave the existing store intact. Current builds read existing stores and exports; older builds may reject profiles containing the new login fields. Update all machines before sharing exports with login credentials.

`lazy extract <file>` is an alias for `lazy export <file>`.

Run `lazy proxy work` and enter a URL such as `http://127.0.0.1:7890` or `https://user:password@proxy.example:443` in the hidden prompt. Empty input removes the profile's override and restores the terminal's proxy settings. The proxy applies to Codex and balance requests. A configured proxy overrides inherited proxy exclusions; a failed proxy reports an error. Local proxy addresses may need updating after importing on a different computer. A proxy changes the route of requests; API key and account rate limits still apply.

API keys, console tokens, login passwords, and proxy URLs are encrypted with Windows DPAPI or a macOS Keychain-backed AES key. Login usernames are stored as plain text. The data file is `%LOCALAPPDATA%\lazyagent\profiles.json` on Windows and `~/Library/Application Support/lazyagent/profiles.json` on macOS. Move profiles between machines using encrypted exports. macOS may request access to your login Keychain on first use.

To build from source, install Go 1.27 or newer and run `go build -trimpath -ldflags="-s -w" -o lazy .` on macOS, or use `-o lazy.exe` on Windows. Run `go test ./...` and `go vet ./...` to check changes. Tests use synthetic credentials and temporary stores. macOS tests use a fixture encryption key without modifying your real Keychain; a live provider probe is opt-in through `LAZYAGENT_LIVE_PROBE=1`.
