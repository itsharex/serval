<div align="center">

<img src="resources/icon.png" width="96" alt="Serval icon">

# Serval

**A fast, lightweight, native cross-platform SSH & SFTP workbench written in Go.**

Connect via SSH, Telnet, Serial, or Local Shell with multi-tab and split-pane terminals, multi-hop jump hosts, SOCKS5 & HTTP proxies, port forwarding, a resizable dual-pane SFTP drawer, native in-terminal `rz` / `sz` (ZMODEM) transfers, RFC 6238 TOTP autofill, multi-pane broadcast input, parameterized snippets, and a docked AI Agent — all backed by an end-to-end encrypted vault with conflict-free sync over WebDAV, S3-compatible storage, or local sync folders.

[![Checks](https://github.com/jhzhang09/serval/actions/workflows/check.yml/badge.svg)](https://github.com/jhzhang09/serval/actions/workflows/check.yml)
[![Release](https://img.shields.io/github/v/release/jhzhang09/serval?include_prereleases&sort=semver)](https://github.com/jhzhang09/serval/releases)
[![Go](https://img.shields.io/github/go-mod/go-version/jhzhang09/serval)](go.mod)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)
![Platforms](https://img.shields.io/badge/platform-macOS%20%7C%20Windows%20%7C%20Linux-lightgrey)
[![Listed on Awesome MyGo](https://awesomemygo.dev/badge.svg)](https://awesomemygo.dev/apps/serval)

**English** · [简体中文](README.zh-CN.md)

</div>

![Serval Workspace](docs/screenshots/workspace.png)

## Why Serval

- **True native desktop UI, zero web view.** Built with [MyGo](https://github.com/egoist/mygo): pure Go, GPU-rendered native controls, no Electron, no WebView, no Node.js, and no external runtime dependencies. Ships as a ~5.7 MB macOS installer and idles at ~100 MB RAM across multiple live sessions with near-0% CPU.
- **End-to-end encrypted vault with conflict-free sync.** Every host, private key, password, passphrase, TOTP secret, proxy, port-forwarding rule, and snippet is encrypted per record with **XChaCha20-Poly1305** under a vault key wrapped by **Argon2id** (even hostnames and IP addresses are never stored in plaintext on disk). Built-in Hybrid Logical Clock (HLC) per-record merging syncs seamlessly across devices via **WebDAV**, **S3-compatible object storage** (AWS S3, Cloudflare R2, MinIO, Alibaba OSS, Tencent COS), or a **local sync folder** (iCloud Drive, Dropbox, Syncthing).
- **Appearance and host identification.** A sky-blue sidebar frames the white workspace, with soft gray fields and near-black primary buttons. Dark mode pairs a navy sidebar with graphite panels and light actions. Host IDs determine the icon patterns. Production hosts keep their red warnings and inactive panes are dimmed.
- **Jitter-free terminal, SFTP, and ZMODEM workflow.** Toggling the sidebar or dual-pane SFTP drawer commits geometry in a single step — never triggering dozens of `SIGWINCH` reflow storms on remote servers. The resizable dual-pane SFTP drawer tracks the active terminal directory (`OSC 7`), supports bidirectional file/folder drag-and-drop, inline remote UTF-8 editing, and clean-room pure-Go `rz` / `sz` (ZMODEM).
- **Strict host-key and credential security.** First-time connections require explicit fingerprint confirmation (encrypted in the vault and synced across devices, while `~/.ssh/known_hosts` is consulted read-only). Changed host keys are always rejected without an insecure "continue anyway" bypass.

## Features

| Area | Capabilities |
|---|---|
| **Encrypted Vault & Sync** | Per-record XChaCha20-Poly1305 encryption with Argon2id key derivation; guided master-password setup on first secret save; dedicated **Security** settings tab for idle auto-lock, OS keychain remember toggle, master-password rotation, Known Hosts, and encrypted local backup export / adopt / cross-vault merge; global password/secret reveal toggles (auto-cleared on close or lock); multi-device sync via **WebDAV**, **S3-compatible storage**, or **local sync folder** with ETag optimistic locking, draft auto-save, and one-click **Sync Now**. |
| **Home** | Add a host, open a local terminal, or search hosts and actions. Reconnect to up to five recent hosts. Names and addresses appear on separate lines with full details on hover. Scroll to reach every row in a short window. |
| **Hosts, Groups & Palette** | Collapsible, resizable host sidebar (state and width persisted locally); add, edit, duplicate, delete, and reorder hosts via drag-and-drop across persistent empty or populated custom groups (with live green dot & count when collapsed); `#tag` chips on host rows, multi-tag horizontal filter pills, and instant search clear; paste `user@host[:port]` auto-split, collapsible advanced form sections, and in-form **Test Connection** (SSH/Telnet/Serial); async SSH-banner & proxy-tunneled connectivity probing reflected directly on host icons (full color when reachable, muted gray when unreachable) while reserving the green dot strictly for open sessions; double-click an open host to launch additional tabs; **Production** host red borders and broadcast guards; `⌘K` Command Palette for quick connect and actions. |
| **Authentication, MFA & Keys** | Auto (private key → `ssh-agent` → password with optional pre-saved password), Password-only, or Key-only modes; built-in Key Manager supporting **Ed25519**, post-quantum hybrid **ML-DSA-44 + Ed25519**, pure **ML-DSA-87** (NIST L5), and **RSA 4096** generation/import, host-form inline key import, master-password re-verified private key & passphrase inspection (60s auto-hide, 30s auto-clearing clipboard, atomic `0600`/`0644` export), and multi-host batch public-key deployment (`ssh-copy-id` with search/group filters, live progress, cancel/retry, and optional key binding); post-quantum hybrid KEX (`mlkem768x25519-sha256` default) status indicator; `keyboard-interactive` (PAM / OTP) + **RFC 6238 TOTP** (`otpauth://` or Base32); optional `ssh-agent` forwarding and automatic logon scripts. |
| **Jump Hosts & Proxies** | Chain up to **8 jump hosts** with address summaries, route previews, and automatic cycle detection, plus per-hop fingerprint and secret prompts; manage **SOCKS5** and **HTTP** proxies (with encrypted proxy passwords) reusable across hosts. |
| **Port Forwarding** | Unified management of **Local**, **Remote**, and **Dynamic (SOCKS5)** port forwards; compact list actions (toggle/delete), host selector dropdown for automatic start/stop with sessions, clickable active-tunnel badges in pane headers, or manual toggle with live listener status and byte counters. |
| **Multi-Tab & Split Terminals** | Mix **SSH**, **Telnet**, **Serial**, and **Local Shell** tabs with horizontally scrollable tabs, quick `+` Local Shell button (`⌘T`), multiple tabs per host via double-click, non-occluding connection pills, drag and keyboard tab switching/reordering (`⌘1..9`, `⌘[`/`]`); arbitrary horizontal/vertical splits with keyboard focus cycling (`⌘⌥←`/`→`); in-terminal search (`⌘F`); lightweight SSH server monitor bar with CPU/memory/disk progress bars; exponential-backoff auto-reconnect; layout restore on launch; curated terminal themes and scrollback control. |
| **Broadcast Input & Snippets** | **Broadcast Input** reveals a workspace bar (`#1..N` pane chips + select all) to mirror keystrokes across chosen panes (with mandatory confirmation for Production panes); **Snippets** have a dedicated sidebar entry, instant search filter, one-click row execution, a More menu, `{{variable}}` / `{{variable=default}}` template prompts, and multi-line confirmation. |
| **Dual-Pane SFTP Drawer** | Toggle with `⌘J` (auto-swaps with AI drawer on narrow windows): side-by-side Local and Remote panes with click-to-edit path bars, symmetric filename filter, dotfile hide toggle, and name/size/time sort controls; local quick-folder menu, saved remote directory bookmarks, remote directory pin toggle, and `"cd in terminal"`; draggable drawer width and split divider; recursive folder drag-and-drop with local replace prompt, create empty file (`+ New File`), recursive local/remote delete, queue retry/remove/clear-completed controls, and conflict-checked **local & remote UTF-8 text editing** (double-click to edit, line/size/EOL status bar, and word-wrap / horizontal-scroll toggle). |
| **ZMODEM (`rz` / `sz`) & Logs** | Clean-room pure-Go ZMODEM stack: run `rz` or `sz` directly inside any remote shell to open native file/folder pickers with live progress, speed, and cancellation; optional plain-text remote session logging. |
| **AI Agent** | Toggle docked right-hand AI Agent (`⌘I`), terminal inline AI command bar (`⌘⇧I`), and pane-scoped error analysis (`⌘E`) with multi-provider management (OpenAI, Claude/Anthropic with prompt caching, DeepSeek, Qwen, Kimi, Google, MiniMax, Ollama, custom endpoints with per-profile proxy/headers/reasoning effort/multimodal images and 3-part Chat/Stream/Tools capability probing); pinned split-pane targeting (`窗格 #N`) & live permission pill, unified outbound redaction + preview, human takeover, cross-provider history isolation, minimal topology option, 4-layer OOM & read-only resource-bomb guardrails (remote `timeout`/`ionice`/`nice`/`ulimit -v` sandbox, SSH flood early-stop, soft-guard LLM self-correction, STW debugger blocking, and high-load dynamic brake), live `ssh_exec`, background jobs (`exec_start`/`exec_poll`/`exec_stop`), `sftp_grep`/`sftp_find`, `sftp_write`/`sftp_edit` with Unified Diff approval & rollback, multi-host canary batch execution & `/diff-hosts`, unknown-outcome disconnect protection, per-host AI policies (`readonly`/`disabled`/`local_only`), Fail-Closed AST guard, audit log, bidirectional MCP Server/Client with readonly/standard/full capability tiers, per-tab addressing and controlled session open, and a fixed default built-in MCP listen port (18765, configurable in Settings → AI → MCP Integration so client configs survive restarts). |

## Screenshots

| Welcome & Host Sidebar ([dark mode](docs/screenshots/welcome-dark.png)) | SSH session and AI Agent |
|---|---|
| ![Welcome and Host Sidebar](docs/screenshots/welcome.png) | ![AI Agent Drawer](docs/screenshots/ai-agent.png) |

| [Terminal settings](docs/screenshots/settings-terminal.png) | [Security and known hosts](docs/screenshots/settings-known.png) |
|---|---|
| Use the arrow keys to change the font size, line height, cursor or theme. | With more than five entries, filter by host, address or port. The scroll bar stays clear of row actions. |

## Installation

### Homebrew (macOS)

```bash
# Desktop app (macOS 13+) — installs Serval.app, links `serval`, and clears quarantine automatically
brew install --cask jhzhang09/tap/serval
```

### Manual download

Download the latest release from [**GitHub Releases**](https://github.com/jhzhang09/serval/releases).

| Platform | Package |
|---|---|
| macOS 13+ (Apple Silicon & Intel Universal) | `serval-<version>.dmg` |
| Windows 10 1809+ / Windows 11 | `serval-setup-<version>-<arch>.exe` (installer) or `serval-<version>-windows-<arch>-portable.zip` (portable) |
| Linux (glibc 2.28+, GTK 3) | `serval_<version>_<arch>.deb` or `serval-<version>-linux-<arch>.tar.gz` |

Every release includes `SHA256SUMS.txt` and a [GitHub build provenance attestation](https://docs.github.com/actions/security-for-github-actions/using-artifact-attestations) verifiable via:

```bash
gh attestation verify <file> --repo jhzhang09/serval
```

<a id="macos-gatekeeper"></a>
<details>
<summary><b>macOS (manual <code>.dmg</code> download): "Serval can't be opened"</b></summary>

Release builds are ad-hoc signed (Homebrew Cask clears quarantine automatically during installation). If you downloaded the `.dmg` manually in a browser, clear the quarantine attribute once with:

```bash
xattr -dr com.apple.quarantine /Applications/Serval.app
```

or attempt to open the app, then go to **System Settings → Privacy & Security → Open Anyway**.
</details>

<details>
<summary><b>Windows: SmartScreen warning</b></summary>

Choose **More info → Run anyway**.
</details>

<details>
<summary><b>Linux</b></summary>

```bash
sudo apt install ./serval_<version>_amd64.deb
# or run from the archive without installing (or run ./install.sh to install under ~/.local):
tar xzf serval-<version>-linux-amd64.tar.gz && ./serval
```
</details>

### Build from source

Requires Go 1.27.3 or newer on macOS 13+, Windows 10 1809+, or Linux (glibc 2.28+, GTK 3).

```bash
git clone https://github.com/jhzhang09/serval.git
cd serval
go tool mygo dev      # run in development mode
go test ./...         # run the full test suite
go tool mygo build    # package native desktop app into build/ (.app and .dmg on macOS)
go run ./cmd/genicon  # regenerate application icon
```

## Search, switch and undo

- Combine terms in the sidebar or [Command Palette](docs/screenshots/palette.png). For example, `staging #ci` matches hosts with “staging” in their details and the exact tag “ci”. Filtering temporarily expands groups. Use ↑ ↓ and Enter to open a result. Press ⌘K in the sidebar field to carry the current filters into the palette.
- Filter the palette by host, session, snippet or action. Escape clears the query first, then closes the palette. With multiple tabs open, the down arrow in the tab bar opens the session list. Numbered names distinguish duplicate sessions. Edit a host or snippet directly without connecting or sending it.
- After moving a host, choose Undo within eight seconds to restore the last move. If group membership or order has changed, the app leaves the newer arrangement in place. Closing the AI or files drawer returns focus to the terminal pane.

## Themes, Appearance & Shortcuts

- **Expandable settings**　Click the header or press Enter or Space. Use ↑ ↓ to navigate between the security rules and MCP headers in AI settings. Both can stay open. Drafts survive collapsing or switching pages. Save rules or apply the port before closing Settings. [Light](docs/screenshots/settings-mcp.png) · [Dark](docs/screenshots/settings-mcp-dark.png)

Open **Settings** from the bottom of the sidebar, press `⌘,` (`Ctrl+Shift+,` on Windows/Linux), or use the Command Palette (`⌘K`) to configure **General**, **Security**, **Terminal**, **Sync**, **AI**, and **About**.

- **Appearance & Languages**: **Light**, **Dark**, or **System** appearance (with translucent vibrancy), plus **English** and **简体中文** interface localization matching OS language preferences.
- **Terminal Themes**: System default plus **Dracula**, **Nord**, **Tokyo Night**, **Catppuccin Mocha**, **Catppuccin Latte**, **GitHub**, and **One Light**, applied live with customizable font size, line height, cursor style, copy-on-select, right-click behavior, and scrollback limit.

macOS uses `⌘`; Windows and Linux use `Ctrl+Shift` so terminal control keys (`Ctrl+D`, `Ctrl+W`, `Ctrl+K`) remain untouched:

| Action | macOS | Windows / Linux |
|---|---|---|
| Open Settings | `⌘,` | `Ctrl+Shift+,` |
| Open Command Palette, including from a terminal | `⌘K` | `Ctrl+Shift+K` |
| Select All, Hosts, Sessions, Snippets or Actions in palette search | `⌘1`–`⌘5` | `Ctrl+Shift+1`–`5` |
| Edit the selected host or snippet in palette search | `⌘E` | `Ctrl+Shift+E` |
| Add new host | `⌘N` | `Ctrl+Shift+N` |
| New local terminal | `⌘T` | `Ctrl+Shift+T` |
| Find in active terminal pane | `⌘F` | `Ctrl+Shift+F` |
| Split pane right | `⌘D` | `Ctrl+Shift+D` |
| Split pane down | `⌘⌥D` | `Ctrl+Shift+Alt+D` |
| Focus previous / next split pane | `⌘⌥←` / `⌘⌥→` | `Ctrl+Shift+Alt+←` / `→` |
| Close active pane | `⌘W` | `Ctrl+Shift+W` |
| Switch to tab 1–8 / last tab | `⌘1`–`⌘9` | `Ctrl+Shift+1`–`9` |
| Switch previous / next tab | `⌘[` / `⌘]` | `Ctrl+Shift+[` / `]` |
| Move tab left / right | `⌘⌥[` / `⌘⌥]` | `Ctrl+Shift+Alt+[` / `]` |
| Toggle dual-pane SFTP drawer | `⌘J` | `Ctrl+Shift+J` |
| Toggle AI Agent drawer | `⌘I` | `Ctrl+Shift+I` |
| Terminal inline AI command bar | `⌘⇧I` | `Ctrl+Alt+I` |
| Analyze terminal output with AI | `⌘E` | `Ctrl+Shift+E` |
| Toggle host sidebar | `⌘\` | `Ctrl+Shift+\` |
| Save local / remote text editor buffer | `⌘S` | `Ctrl+S` |

## Security & Sync Guarantees

All hosts, private keys, passwords, passphrases, TOTP secrets, proxies, port-forwarding rules, and snippets live in Serval's cross-platform encrypted `vault.json`. See [docs/storage.md](docs/storage.md) for the complete specification.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/diagrams/vault-encryption-dark.svg">
  <source media="(prefers-color-scheme: light)" srcset="docs/diagrams/vault-encryption-light.svg">
  <img alt="Serval Vault Encryption & Key Derivation Architecture" src="docs/diagrams/vault-encryption-light.svg">
</picture>

*Vault path: `%AppData%\Serval\vault.json` (Windows) · `~/Library/Application Support/Serval/vault.json` (macOS). Envelope encryption separates your master password (Argon2id → KEK, never stored) from the random 32B vault key (VK → per-record XChaCha20-Poly1305 + AAD). OS credential stores hold only VK for launch auto-unlock, and password rotation re-wraps VK without re-encrypting records.*

- **Per-record encryption.** Your master password derives a wrapping key via **Argon2id** to protect a random vault key, and every record is encrypted independently with **XChaCha20-Poly1305**. On disk, only record IDs, types, and versions appear in plaintext — hostnames, IP addresses, usernames, passwords, and private keys are never exposed.
- **Zero-compromise host verification.** Serval consults `~/.ssh/known_hosts` read-only and stores trusted host keys encrypted in the vault so verified fingerprints roam across devices. Changed host keys are unconditionally rejected.
- **Opt-in OS keychain unlock.** By default, "Remember on this device" stores only the local vault key (never your data) inside macOS Keychain, Windows Credential Manager, or Linux Secret Service, and gracefully falls back to master-password prompts on headless Linux setups.
- **Conflict-free multi-device merge.** Every record carries a Hybrid Logical Clock (HLC) version with 90-day tombstones so concurrent edits on different devices or app versions merge safely without dropping newer fields. Sync supports **WebDAV**, **S3-compatible object storage** (AWS S3, Cloudflare R2, MinIO, Alibaba OSS, Tencent COS via pure-Go AWS SigV4), and **local sync folders** (iCloud Drive, OneDrive, Syncthing).
- Serval intentionally does not read `~/.ssh/config` or import credentials from external clients.

## Verification Results (Apple M2 Max, MyGo v0.10.0)

| Metric | Result |
|---|---|
| Bundle size | `Serval.app` 20.1 MB, `.dmg` disk image 6.3 MB |
| 2 sessions, 3 terminals | ~116 MB RSS; ~0.1% idle CPU (settled), 0.15% with no active sessions |
| 10 idle sessions | ~100 MB RSS, ~0% CPU |
| 1M lines (~66 MB output) | 1.62 s (loopback throughput benchmark) |
| 6 repeated open/close cycles | Flat memory footprint, all TCP sockets released cleanly |
| Terminal rendering | 24-bit true color, CJK wide glyphs, `vim` splits, full-screen `top` |
| Vault & key security | Encrypted key import, Argon2id KDF, XChaCha20-Poly1305 storage; zero plaintext hosts/IPs/secrets in `vault.json` |
| Jump hosts, proxies & tunnels | Verified multi-hop prompts, SOCKS5/HTTP proxies, and Local/Remote/Dynamic forwarding round-trips |

> **MyGo 1.0 (`v1.0.0-beta.15`, upgraded from `v1.0.0-beta.4` baseline)**: In the v1.0.0-beta.4 retained reactive UI migration (headless Linux amd64 VM), switching to retained reactive trees (`Signal`/`Memo`/`Watch`/`Show`/`For`/`DynamicOn`), adaptive color tokens, declarative `style`, native `Menu` styling, and native `ui/markdown` improved `BenchmarkUIFrameRender` (50 hosts, steady-state UI frame render) from ~**1.30 ms/op, 101,661 B/op, 1,563 allocs/op** (v0.11.1 immediate rebuilds) to **9,123–9,190 ns/op (~9.2 µs), 0 B/op, 0 allocs/op**, with zero `go tool mygo vet .` diagnostics and zero reactive leak counters. `v1.0.0-beta.7` introduced `ui.ZStack`, CSS Grid (`Columns`/`RepeatAutoFit`), and `Size`/`Insets` shorthands alongside `golang.org/x/crypto v0.60.0` post-quantum KEX and `ML-DSA` keys.

With `beta.11`, AI replies stay in view as output grows or the window shrinks. Scroll up to pause and return to the bottom to resume. Host, proxy and forwarding forms request alphanumeric or numeric input for addresses and ports. With `beta.15`, terminal right-click behavior applies live to open sessions (`SetRightClick`), copying excludes SGR 8 concealed text (`CopyVisibleOnly`), secret/numeric/ASCII inputs disable IME composition (`InputMethod(false)`), AI error explain (`⌘E` / `Ctrl+Shift+E`) prioritizes the active terminal selection, and Markdown `#anchor` links defer to built-in scrolling.

## Documentation

| Document / Package | Description |
|---|---|
| [AGENTS.md](AGENTS.md) | Engineering conventions, commands, hard constraints, and testing rules |
| [docs/architecture.md](docs/architecture.md) | Package boundaries, threading model, data flow, and extension points |
| [docs/storage.md](docs/storage.md) | Encrypted vault format, HLC versioning, and record merge specification |
| [docs/roadmap.md](docs/roadmap.md) | Feature roadmap, completed milestones, and acceptance criteria |
| [docs/releasing.md](docs/releasing.md) | GitHub Actions release pipeline and Homebrew Cask workflow |
| [docs/review-checklist.md](docs/review-checklist.md) | Pre-delivery self-check and review criteria |
| `core/sshconn` | SSH transport, multi-hop jump hosts, proxies, host-key verification, shell, and SFTP (UI-free) |
| `core/vault` | Encrypted vault, Argon2id key derivation, HLC versioning, and per-record merge (UI-free) |
| `core/syncer` | WebDAV, S3-compatible (SigV4), and sync-folder engines (UI-free) |
| `core/keys` | Private-key parsing, Ed25519 / RSA 4096 / ML-DSA-44+Ed25519 / ML-DSA-87 generation, and fingerprints (UI-free) |
| `core/hosts` | Host, proxy, port-forward models, OS/distro detection, and route resolution (UI-free) |
| `core/totp` | RFC 6238 TOTP code generation (UI-free) |
| `core/zmodem` | Clean-room pure-Go ZMODEM (`rz` / `sz`) protocol implementation (UI-free) |
| `core/ai` | OpenAI/Anthropic SSE streaming client, multimodal support, Fail-Closed AST safety guard, secret redaction, and Markdown parser (UI-free) |
| `core/aimcp` | Pure-Go loopback JSON-RPC 2.0 MCP Server (Bearer auth) and HTTP/stdio MCP Client (UI-free) |
| `core/telnet` / `core/serial` | Telnet protocol and cross-platform Serial port transports (UI-free) |
| `design/` | Design tokens, colors, typography, Lucide icons, animations, and host coats |

## Contributing

Contributions, bug reports, and feature requests are welcome! Please review [AGENTS.md](AGENTS.md) and [docs/review-checklist.md](docs/review-checklist.md) before opening a pull request, and verify all checks pass locally:

```bash
go vet ./... && gofmt -l .                      # gofmt must produce no output
go tool mygo vet .
go test -race -count=1 ./core/... ./design/... && go test -count=1 .
```

## Acknowledgements

Special thanks to the open-source projects and authors that make Serval possible:

- **[MyGo](https://github.com/egoist/mygo)** by [@egoist](https://github.com/egoist) — the pure-Go native desktop UI framework powering Serval's GPU-rendered windows, virtual lists, terminal views, and glass vibrancy across macOS, Windows, and Linux.
- **[Netcatty](https://github.com/binaricat/Netcatty)** and **[Kero](https://github.com/egoist/kero)** for workflow and visual design inspiration (Serval is written from scratch under the MIT license without any GPL code).
- **[golang.org/x/crypto](https://pkg.go.dev/golang.org/x/crypto)** and **[pkg/sftp](https://github.com/pkg/sftp)** for SSH, Argon2id, XChaCha20-Poly1305, and SFTP protocol support.
- **[JetBrains Mono](https://www.jetbrains.com/lp/mono/)** (SIL OFL 1.1) and **[Lucide Icons](https://lucide.dev/)** (ISC).

## Author & License

Created and maintained by **[jhzhang09](https://github.com/jhzhang09)** ([github.com/jhzhang09/serval](https://github.com/jhzhang09/serval)).

Licensed under the [MIT License](LICENSE).
