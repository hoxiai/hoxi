<p align="center">
  <a href="https://hoxi.ai"><img src="docs/assets/hoxi-banner.svg" alt="Hoxi" width="290" /></a>
</p>

<p align="center">
  <b>Native macOS, Windows &amp; Linux workbench for parallel AI software engineering</b> — ~30 MB RAM, ~0.2s cold start, built-in Go Agent engine, multi-CLI handoff, OS sandboxing &amp; E2EE mobile control.
</p>

<p align="center">
  <a href="https://hoxi.ai"><img src="docs/assets/hoxi-pill-en.svg" alt="Desktop · Mobile · GoPanel Ops" height="50" /></a>
</p>

<p align="center">
  <a href="https://github.com/hoxiai/hoxi/blob/main/LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-2563EB?style=flat" alt="License" /></a>
  <a href="https://hoxi.ai"><img src="https://img.shields.io/badge/website-hoxi.ai-4F46E5?style=flat" alt="Website" /></a>
  <a href="https://github.com/hoxiai/gopanel"><img src="https://img.shields.io/badge/server_panel-GoPanel-0EA5E9?style=flat" alt="GoPanel" /></a>
  <a href="https://github.com/hoxiai/hoxi/releases"><img src="https://img.shields.io/github/v/release/hoxiai/hoxi?style=flat&color=2563EB" alt="Release" /></a>
  <a href="https://github.com/hoxiai/hoxi/stargazers"><img src="https://img.shields.io/github/stars/hoxiai/hoxi?style=flat&color=2563EB" alt="Stars" /></a>
</p>

<p align="center">
  <kbd><a href="README.md">English</a></kbd>
  <kbd><a href="README.zh-CN.md">中文(简体)</a></kbd>
</p>

---

## Quick Install

> **Local-first · Zero mandatory login · Offline-ready**: Bring your own API keys (Anthropic, OpenAI, Gemini, DeepSeek, Ollama/vLLM, or any OpenAI-compatible endpoint) or local CLIs — no `hoxi.ai` account required. Set `HOXI_OFFLINE=1` (or **Settings → Network & Privacy**) to disable all background sync and update checks.

- **macOS (Apple Silicon `arm64`, `>= 13.0`)**: Download `Hoxi-<version>-darwin-arm64.dmg` from [GitHub Releases](https://github.com/hoxiai/hoxi/releases), or install via CLI:
  ```bash
  curl -fsSL https://raw.githubusercontent.com/hoxiai/hoxi/main/scripts/install.sh | sh
  ```
- **Linux (`x86_64` desktop & headless host)**:
  ```bash
  curl -fsSL https://raw.githubusercontent.com/hoxiai/hoxi/main/scripts/install.sh | sh
  ```
- **Windows 10 / 11 (`x64`)**: Download `Hoxi-<version>-windows-amd64-setup.exe` from [GitHub Releases](https://github.com/hoxiai/hoxi/releases), or run in PowerShell:
  ```powershell
  irm https://raw.githubusercontent.com/hoxiai/hoxi/main/scripts/install.ps1 | iex
  ```
- **Mobile Companion (optional)**: Signed open-source **`Hoxi Remote`** Android APK (`ai.hoxi.remote`, zero-account, zero-telemetry) is attached to every [GitHub Release](https://github.com/hoxiai/hoxi/releases).

---

## Why Hoxi

1. **Built-In Native Engine + Seamless Multi-CLI Handoff**
   Run out of the box on Hoxi's zero-sidecar **Go Native Agent Engine**, or unify **Claude Code**, **OpenAI Codex CLI**, **OpenCode**, **Antigravity (`agy`)**, **Gemini CLI**, **Qoder**, and **CodeBuddy** in one native 3-pane workspace. Switch runtimes mid-session without losing context, import existing local CLI sessions in one click, and keep long refactors on track with **8-dimension persistent memory**. *(Qoder and CodeBuddy run read-only Plan mode only.)*
2. **Git Worktree Isolation & Multi-Model Arena**
   Give every agent session its own `.hoxi/worktrees/<session-id>` branch so parallel tasks never clobber uncommitted code. Dispatch one prompt to **2–4 models concurrently**, compare diffs side-by-side, merge the winner in one click, or `/revert` and `/fork` any turn (code + conversation together).
3. **Unified Safety Gate, OS Sandboxing & E2EE Remote Control**
   Destructive shell commands and sensitive file reads are intercepted across engines with inline approvals and mid-turn **Steer** corrections. **Unattended Mode** pairs isolated Git worktrees with OS-level confinement (**macOS Seatbelt** & **Linux `bwrap` bubblewrap**; Windows OS sandbox not yet available) to block credential reads, host daemon sockets, and unsafe mutations. Supervise desktop sessions and [**GoPanel**](https://github.com/hoxiai/gopanel) servers from your phone over LAN, Cloudflare Relay, or GoPanel Reverse Tunnel with **1-RTT X25519 E2EE**.

---

## Architecture at a Glance

```text
┌──────────────────────────────────────────────────────────────────────┐
│ Native Host (Wails v2 · ~30 MB RAM) + E2EE Remote (LAN/Relay/Tunnel) │
├──────────────────────────────────────────────────────────────────────┤
│ 3-Pane SolidJS Workspace (Projects · Unified Timeline · Diff/Tools)  │
├──────────────────────────────────────────────────────────────────────┤
│ Go Loopback Gateway (`internal/`) · Worktrees · Safety Gate · Sandbox│
│  • macOS Seatbelt (`sandbox-exec`) & Linux bubblewrap (`bwrap`)      │
│  • 8-CLI Session Handoff · Smart Auto-Router · Embedded Pure-Go SQLite│
├──────────────────────────────────────────────────────────────────────┤
│ Execution Layer: Built-in Go Native Engine + Pluggable External CLIs │
└──────────────────────────────────────────────────────────────────────┘
```

<details>
<summary><b>More Built-In Capabilities (Router, Relay, Browser, Computer Control, Convoy DAG…)</b></summary>

- **Smart Auto-Router (`hoxi-auto`) & Local OpenAI Relay**: Tracks live latency and failure classes per endpoint to circuit-break slow or degraded providers while keeping session-sticky prompt cache reuse. Exposes a loopback-only `/v1/chat/completions` relay (hashed `hk-*` keys, never exposed over remote tunnels) for local tools like Cline, Continue, Cherry Studio, or aider.
- **Role-Based Model Routing & Observer Audits**: Route title generation, subagents, memory compaction, and Git commit messages to fast/cheap or local models (Ollama / vLLM), plus optional independent diff review.
- **Desktop Browser & Chrome Link**: Persistent desktop Chrome window by default, optional isolated headless browser, and the MV3 Chrome Link extension (`extensions/chrome`) for controlled tab attachment and manual login/CAPTCHA takeover.
- **Native Computer Control (`hoxi_computer`)**: Session-scoped, single-app authorized GUI automation on macOS and Windows (strictly local-only; closed to tunnels, LAN, and relay).
- **Multi-Agent DAG Orchestration (Convoy) & GitHub PR Review (`forge`)**: Split a goal into a dependency DAG with per-task worktrees, and inspect GitHub PR status, checks, and review threads via `gh`.
- **Self-Contained Core**: Embedded pure-Go SQLite (`internal/sqlitecli`), BM25 + symbol code index, Agent Skills (SHA-256 verified installs), MCP OAuth 2.1 PKCE, multi-workspace profiles, `/goal` tracking, and a crash-safe child process reclaim ledger.

</details>

---

## Build from Source

**Prerequisites**: Go `>= 1.25`, Node.js `>= 20` (or Bun `>= 1.2`), [Wails CLI v2](https://wails.io) (`v2.13.0`). On Linux, install `bubblewrap` (`bwrap`) to enable OS command sandboxing and unattended mode.

```bash
# Desktop dev mode (hot reload)
wails dev

# Headless daemon / browser mode
go run ./cmd/hoxi --no-desktop

# Production desktop packages
./build-desktop.sh              # macOS (.app & .dmg)
.\scripts\build-windows.ps1     # Windows (NSIS installer & .zip)

# Verification gates
go run ./tools/contractcheck && go test -race ./internal/...
npm --prefix web run lint && npm --prefix web test && npm --prefix web run build
```

<details>
<summary><b>Mobile Companion (`mobile/`, Flutter)</b></summary>

```bash
cd mobile
flutter pub get && flutter gen-l10n
flutter analyze && flutter test
flutter run
```

</details>

---

## Documentation

- **[README.zh-CN.md](README.zh-CN.md)** — 简体中文文档
- **[GoPanel (`hoxiai/gopanel`)](https://github.com/hoxiai/gopanel)** — Lightweight server ops panel with Hoxi reverse tunnel integration
- **[docs/architecture-overview.md](docs/architecture-overview.md)** & **[DEVELOPMENT.md](DEVELOPMENT.md)** — Architecture, SSE/API contracts & Worktree state machine
- **[HANDOFF_AND_CLI_BRIDGE.md](HANDOFF_AND_CLI_BRIDGE.md)** — Cross-CLI session handoff IR & credential discovery
- **[COMPUTER.md](COMPUTER.md)** & **[BROWSER.md](BROWSER.md)** — Native computer control & browser automation boundaries
- **[docs/shellpolicy-spec.md](docs/shellpolicy-spec.md)** & **[SECURITY.md](SECURITY.md)** — Safety gate, OS sandbox & security policy
- **[CONTRIBUTING.md](CONTRIBUTING.md)** · **[docs/telemetry.md](docs/telemetry.md)** · **[AGENTS.md](AGENTS.md)**

---

## Open-Core & License

This repository (`hoxiai/hoxi`) is the **Apache-2.0 upstream development repository** for Hoxi's core `Code` desktop/CLI workbench and the open-source **`Hoxi Remote`** mobile controller (`mobile/`). Building from source produces the complete, zero-proprietary-dependency open-source build; official signed installers on [GitHub Releases](https://github.com/hoxiai/hoxi/releases) and [hoxi.ai](https://hoxi.ai) additionally bundle optional commercial extensions (such as the `Work` surface) with notarization.

Apache-2.0 © [Hoxi (hoxi.ai)](https://hoxi.ai) · [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)
