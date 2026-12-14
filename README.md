<p align="center">
  <a href="https://hoxi.ai"><img src="docs/assets/hoxi-banner.svg" alt="Hoxi" width="230" /></a>
</p>

<p align="center">
  <b>A local-first AI coding workbench for macOS, Windows and Linux</b><br />
  Run agents in parallel, review their diffs and decide which commands may run.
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

**This repository builds Hoxi Code: the desktop app and CLI under [Apache-2.0](LICENSE).** Use your own API keys (BYOK), local models or installed CLIs. You can build, modify and audit the coding and approval workflows without a Hoxi account or a private repository.

[Build from source](#build-from-source) for Code alone. [Official installers](#quick-install) can include commercial extensions such as team QA. The current mobile app is distributed separately. [Compare editions](#open-core--license).

<p align="center">
  <img src="docs/assets/screenshot-en.webp" alt="Hoxi desktop with project sessions, model selection and approvals. QA sessions shown require an extension." width="100%" />
</p>

---

## Quick Install

> Set `HOXI_OFFLINE=1` to stop [background requests to hoxi.ai](docs/telemetry.md). This does not block requests to the provider or CLI you choose.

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
- **Mobile control (optional)**: The Hoxi app is distributed separately. The desktop [pairing and encryption protocol](docs/remote-access-e2e-contract.md) remains open for review.

---

## Why Hoxi

1. **Out of Claude Code / Codex Quota? Seamless Multi-CLI Handoff + Built-In Go Engine**
   Run directly on Hoxi's zero-sidecar **Go Native Agent Engine** with your own API keys, OpenAI-compatible relays, or local Ollama/vLLM — or unify **Claude Code**, **OpenAI Codex CLI**, **OpenCode**, **Antigravity (`agy`)**, **Gemini CLI**, **Qoder**, and **CodeBuddy** in one native 3-pane workspace. Hit a rate limit or quota cap? Import your local CLI session in one click and switch runtimes mid-session without losing context or **8-dimension persistent memory**, with `hoxi-auto` circuit-breaking slow or degraded endpoints automatically. *(Qoder and CodeBuddy run read-only Plan mode only.)*
2. **Compare changes in isolated Git worktrees**
   Give each parallel session its own worktree. Send one task to **2–4 models**, compare diffs side by side and merge the result you prefer. Use `/revert` or `/fork` to revisit a turn.
3. **Review what runs on your machine**
   Inspect commands and sensitive file requests in the desktop approval queue. Steer or stop an active turn. Unattended mode requires an isolated Git worktree and an OS sandbox (macOS Seatbelt or Linux `bwrap`; no Windows OS sandbox yet). The [approval policy](docs/shellpolicy-spec.md) is part of the public code.

<details>
<summary><b>Continue a local CLI session with another model</b></summary>

- **Keep shipping when Codex / Claude Code runs out of quota**:
  1. Open your repository in Hoxi and configure your own API key, OpenAI-compatible relay, or local Ollama/vLLM.
  2. Click **Import Session** to pull in your existing local Claude Code / Codex CLI thread.
  3. Switch the runtime to **Hoxi Native** (or another CLI) and keep going with full conversation history and 8-dimension memory intact.

</details>

---

## Architecture at a Glance

<p align="center">
  <img src="docs/assets/architecture-en.svg" alt="Hoxi Architecture: Desktop and Hoxi Remote connect via loopback or 1-RTT X25519 E2EE to the local Go Gateway, unified PreToolUse safety gate, macOS Seatbelt / Linux bwrap OS sandboxes, and built-in Go Native Engine plus external CLIs." width="100%" />
</p>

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

From a clean checkout, use Go 1.25+, Node.js 22 with npm and the [Wails platform prerequisites](https://wails.io/docs/gettingstarted/installation/). Install Wails CLI v2.13.0 for `wails dev`. Linux sandboxing requires `bubblewrap`. Go fetches the public [Agent SDK](https://github.com/hoxiai/hoxi-agent) at the version pinned in [go.mod](go.mod); no sibling checkout is needed.

```bash
# Build the web assets before compiling the desktop entry point that embeds them.
npm --prefix web ci
npm --prefix web run build
go build -o hoxi ./cmd/hoxi

# Desktop dev mode (hot reload)
wails dev

# Headless daemon / browser mode
go run ./cmd/hoxi --no-desktop

# Production desktop packages
./build-desktop.sh              # macOS (.app & .dmg)
.\scripts\build-windows.ps1     # Windows (NSIS installer & .zip)

# Verify the standalone build (Python 3); see CONTRIBUTING.md for the full checks.
python3 scripts/check-oss-hygiene.py --standalone
go run ./tools/contractcheck && go test -race ./internal/...
npm --prefix web run lint && npm --prefix web test

# Run the orchestration UI regressions in headless Chrome (set CHROME_BIN for a custom installation).
npm --prefix web run test:convoy
```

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

| Distribution | What you get |
| --- | --- |
| **Code — this repository** | Desktop and CLI, native agent, BYOK, CLI handoff, parallel worktrees and diff review. Approval enforcement, sandbox rules, local browser and computer control, desktop pairing and the encrypted remote protocol remain public. |
| **Optional commercial extensions** | Official installers may add the Work surface, desktop sign-in, membership, hosted models and catalogs, cloud tools, team QA, managed automation and content production. These implementations are not part of the source build. |
| **Mobile client** | Separate installation and pairing. The desktop enforces access restrictions and approvals. |

Without the QA extension, Hoxi does not serve QA links or access the local QA ledger. With it, a project link lets testers report and retest issues, not control the desktop. See [contribution boundaries](CONTRIBUTING.md#scope-of-new-work).

**Hoxi Remote is archived.** The last [public mobile source at v0.7.16](https://github.com/hoxiai/hoxi/tree/v0.7.16/mobile) remains available under Apache-2.0. New desktop tags no longer publish Remote APKs. The current app is a separate installation: pair it again, then revoke the old pairing on the desktop.

The [Apache-2.0 license](LICENSE) permits commercial use, modification and redistribution of this repository under its terms. It does not license separately distributed extensions or services. See [NOTICE](NOTICE).

Apache-2.0 © [Hoxi (hoxi.ai)](https://hoxi.ai) · [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)
