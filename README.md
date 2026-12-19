<div align="center">

# lazyagent

**Encrypted API key profiles, live model switching, and seamless failover for Codex & AGY (Antigravity CLI).**

[![Release](https://img.shields.io/github/v/release/LioK251/lazyagent?style=flat-square&color=30363d&labelColor=161b22)](https://github.com/LioK251/lazyagent/releases/latest)
[![Platform](https://img.shields.io/badge/platform-macOS%20%7C%20Windows-30363d?style=flat-square&labelColor=161b22)](https://github.com/LioK251/lazyagent/releases)
[![Go](https://img.shields.io/badge/go-1.27+-30363d?style=flat-square&labelColor=161b22)](https://go.dev/)

<br />

<img src="assets/terminal-preview.png" alt="lazyagent terminal preview" width="840" />

</div>

---

## Highlights

- **Codex & AGY Routers** — Switch between `Codex` and `AGY` (`Antigravity CLI`) with a single keystroke (`\`), and toggle **AgentRouter** on or off independently (`a`).
- **Live Model Switcher** — Press `m` or select **[m] Switch model** to fetch live models from AgentRouter (`/api/pricing`) with pricing ratios, offline presets, custom model entry, and per-mode memory.
- **Seamless API Key Failover** — Built-in local loopback gateway (`]` toggle) automatically rotates to your next funded profile on quota exhaustion for both **Codex** (`Authorization: Bearer`) and **AGY** (`x-goog-api-key` / `?key=`), preserving SSE streaming.
- **Live Native Quota Status** — When AgentRouter is toggled off, the header displays real-time **Codex** (`account/rateLimits/read` 5h/7d remaining + reset countdown) or **AGY** (`agy usage`) account status and launches with your default account.
- **Zero-Friction Auto-Setup** — Automatically configures AgentRouter for Codex (`~/.codex/config.toml`) and AGY (`~/.gemini/antigravity-cli/agentrouter.json`) on first launch or via `lazy setup`.
- **Daily Bonus, Balances & Per-Profile Proxies** — Background balance checks, automatic daily bonus check-ins, and isolated HTTP/HTTPS proxy overrides per profile.
- **OS-Native Encryption & Portable Exports** — Secrets are protected with **Windows DPAPI** or **macOS Keychain** and transferable across machines via **AES-256-GCM + PBKDF2-SHA256** encrypted archives.

---

## Install

Download the latest archive for your platform from [GitHub Releases](https://github.com/LioK251/lazyagent/releases/latest).

### macOS (Apple Silicon / Intel)

```bash
# Apple Silicon (arm64) — use lazy-macos-amd64.tar.gz for Intel
curl -fsSL https://github.com/LioK251/lazyagent/releases/latest/download/lazy-macos-arm64.tar.gz -o lazy.tar.gz
tar -xzf lazy.tar.gz
./lazy install
```

Installs to `~/.local/bin/lazy` and updates your `zsh` / `bash` profile. Restart your terminal afterward.

### Windows

1. Download and extract `lazy-windows-amd64.zip` from [Releases](https://github.com/LioK251/lazyagent/releases/latest).
2. Run in PowerShell or CMD:
   ```powershell
   .\lazy.exe install
   ```
3. Restart your terminal, then run `lazy`.

> [!NOTE]
> Make sure `codex` and/or `agy` are installed on your `PATH`.

---

## Interactive Menu & Shortcuts

Run `lazy` to open the TUI (or `lazy --plain` for accessible numbered plain-text mode).

| Shortcut | Action |
| :---: | :--- |
| `↑` / `↓` | Navigate profiles and actions (`Tab` jumps between sections) |
| `Enter` | Launch the selected profile or open the selected action |
| `\` | Switch active router (`Codex` ↔ `AGY`) |
| `a` | Toggle **AgentRouter** `● on` / `○ off` |
| `m` | Open the **Model Switcher** for the active router & mode |
| `]` | Toggle automatic API key **failover** `● on` / `○ off` |
| `Esc` | Go back or exit |

---

## CLI Reference

```bash
lazy                           # Open the interactive TUI menu
lazy add <name>                # Save an API key via hidden prompt
lazy run [name] [-- args...]   # Launch active router (pass extra flags after --)
lazy router [Codex|AGY]        # Show or switch router
lazy agentrouter [on|off]      # Show or toggle AgentRouter (alias: lazy ar)
lazy model [name|default]      # Pick or set model for active router & mode
lazy setup [codex|agy|all]     # Auto-configure AgentRouter for Codex and/or AGY
lazy balance [name]            # Check balance for one or all profiles
lazy account <name>            # Save AgentRouter user ID & console token
lazy login <name>              # Enable automatic daily bonus check-in
lazy proxy <name>              # Set per-profile HTTP(S) proxy (empty clears)
lazy export <file>             # Export all profiles encrypted (alias: extract)
lazy import <file>             # Merge profiles from an encrypted export
lazy list                      # List saved profiles ([*] marks last used)
lazy remove <name>             # Remove a profile after confirmation
lazy install                   # Install binary and update user PATH
```

> Quote profile names or file paths containing spaces (e.g. `lazy add "personal key"`). Secrets are always read through hidden prompts, never passed as CLI arguments.

---

## How Routers & Setup Work

| Router | AgentRouter **ON** | AgentRouter **OFF** |
| :--- | :--- | :--- |
| **Codex** | Launches `codex --no-daemon` with explicit `-c model_provider=AgentRouter`, `-c model=...`, and `-c model_providers.AgentRouter.*` flags (routed through the local failover gateway when failover is on). | Launches `codex --no-daemon [-m <model>]` directly with your built-in OpenAI / ChatGPT account and displays live `rate_limits` in the header. |
| **AGY** | Launches native `agy` with `--settings ~/.gemini/antigravity-cli/agentrouter.json`, `GEMINI_API_KEY`, `GOOGLE_GEMINI_BASE_URL`, and optional `--model` (routed through the local failover gateway when failover is on). | Strips `GEMINI_API_KEY` / `GOOGLE_GEMINI_BASE_URL`, displays live `agy usage`, and launches `agy` directly with your default Google Antigravity account. |

---

## Daily Bonus, Proxies & Security

- **Daily Bonus & Balances** — Configure `lazy account <name>` (user ID + system access token), then `lazy login <name>` to enable automatic daily check-ins on startup. Setup verifies the login belongs to the saved user ID before storing it.
- **Per-Profile Proxies** — `lazy proxy <name>` accepts `http://` or `https://` URLs (with optional credentials) and scopes them to Codex, AGY, balance, and login requests for that profile.
- **Local Encryption** — API keys, console tokens, login passwords, and proxy URLs are encrypted via **Windows DPAPI** (`%LOCALAPPDATA%\lazyagent\profiles.json`) or a **macOS Keychain-backed AES key** (`~/Library/Application Support/lazyagent/profiles.json`).
- **Encrypted Exports** — `lazy export` seals all profiles with **AES-256-GCM** and **PBKDF2-SHA256** (12+ char password, fresh salt). `lazy import` merges cleanly and prompts before replacing matching profiles.

---

## Build from Source

Requires **Go 1.27+**.

```bash
# macOS
go build -trimpath -ldflags="-s -w" -o lazy ./cmd/lazy

# Windows
go build -trimpath -ldflags="-s -w" -o lazy.exe ./cmd/lazy

# Verify
go vet ./...
go test ./...
```

> Tests use synthetic credentials and temporary stores without modifying your real Keychain or profiles. Opt-in live probing is available via `LAZYAGENT_LIVE_PROBE=1`.
