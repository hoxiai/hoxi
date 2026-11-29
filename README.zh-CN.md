<p align="center">
  <a href="https://hoxi.ai"><img src="docs/assets/hoxi-banner.svg" alt="Hoxi" width="290" /></a>
</p>

<p align="center">
  <b>原生 macOS、Windows &amp; Linux 多 Agent 并行研发工作台</b> —— 约 30 MB 内存、0.2 秒冷启动，内置 Go 自研引擎、跨 CLI 无损接管、OS 进程沙箱与手机 E2EE 远程控制。
</p>

<p align="center">
  <a href="https://hoxi.ai"><img src="docs/assets/hoxi-pill-zh.svg" alt="多 Agent 研发工作台 & 手机服务器管家" height="50" /></a>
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

## 快速安装

> **本地优先 · 零强制登录 · 一键纯离线**：直接填入自有 API Key（Anthropic、OpenAI、Gemini、DeepSeek、本地 Ollama/vLLM 或任意 OpenAI 兼容网关）或接入本机外部 CLI 即可开工，无需注册 `hoxi.ai` 账号。设置 `HOXI_OFFLINE=1`（或在 **设置 → 网络与隐私** 开启）即可彻底关闭后台同步与更新检查。

- **macOS（Apple Silicon `arm64`，`>= 13.0`）**：前往 [GitHub Releases](https://github.com/hoxiai/hoxi/releases) 下载 `Hoxi-<version>-darwin-arm64.dmg`，或命令行一键安装：
  ```bash
  curl -fsSL https://raw.githubusercontent.com/hoxiai/hoxi/main/scripts/install.sh | sh
  ```
- **Linux（`x86_64` 桌面端 / 无头宿主）**：
  ```bash
  curl -fsSL https://raw.githubusercontent.com/hoxiai/hoxi/main/scripts/install.sh | sh
  ```
- **Windows 10 / 11（`x64`）**：下载 `Hoxi-<version>-windows-amd64-setup.exe` 双击安装，或在 PowerShell 执行：
  ```powershell
  irm https://raw.githubusercontent.com/hoxiai/hoxi/main/scripts/install.ps1 | iex
  ```
- **配套移动端（可选）**：每个 [GitHub Release](https://github.com/hoxiai/hoxi/releases) 均附带预签名的开源版 **`Hoxi Remote`** Android APK（`ai.hoxi.remote`，零账号、零遥测）。

---

## 核心卖点

1. **内置零依赖原生引擎 + 跨 CLI 无损接管**
   开箱运行在进程内 **Hoxi Go Native 自研引擎**之上（无需常驻百兆外部 Sidecar），同时把本机 **Claude Code**、**OpenAI Codex CLI**、**OpenCode**、**Antigravity (`agy`)**、**Gemini CLI**、**Qoder**、**CodeBuddy** 收进同一个三栏工作区。同会话可热切换引擎，一键导入外部 CLI 历史并提炼 **8 维持久记忆**，限流或卡死时无缝换工具续干。（Qoder 与 CodeBuddy 仅运行只读 Plan 模式）
2. **Git Worktree 物理隔离 + 多模型同台赛马**
   每个会话独立运行在 `.hoxi/worktrees/<session-id>` 分支，多开 Agent 并行改代码互不污染；一条指令可同时派发 **2～4 个模型并发解题**，并排审阅 Diff 后一键合并，任意一步支持代码与对话同步回退（`/revert`）或分叉（`/fork`）。
3. **统一安全门控 + OS 沙箱（macOS Seatbelt / Linux `bwrap`）+ 手机 E2EE 遥控**
   跨引擎统一拦截破坏性命令与敏感凭据读取，执行中随时 **Steer 中途纠偏**。开启**无人值守模式**后强制运行在「隔离 Worktree + 操作系统级进程沙箱（macOS Seatbelt / Linux `bwrap`；Windows 暂不支持 OS 沙箱）」内，阻断凭据目录与容器套接字逃逸。外出可通过局域网、Cloudflare 中继或 [**GoPanel**](https://github.com/hoxiai/gopanel) 反向隧道，经 **1-RTT X25519 端到端加密**随时审批任务、看 Diff 与巡检服务器。

---

## 架构一览

```text
┌──────────────────────────────────────────────────────────────────────┐
│ 原生宿主 (Wails v2 · ~30 MB 内存) + E2EE 远程通道 (局域网/中继/隧道) │
├──────────────────────────────────────────────────────────────────────┤
│ 三栏 SolidJS 工作区 (项目树 · 统一时间线与子代理 · Diff/记忆/工具)    │
├──────────────────────────────────────────────────────────────────────┤
│ Go 本地网关 (`internal/`) · Worktree 隔离 · 统一安全门控 · OS 沙箱   │
│  • macOS Seatbelt (`sandbox-exec`) 与 Linux bubblewrap (`bwrap`)     │
│  • 8 大 CLI 会话接管 · 智能熔断选模 · 纯 Go 进程内 SQLite            │
├──────────────────────────────────────────────────────────────────────┤
│ 执行层：内置 Go Native 自研引擎 + 按需接入外部 CLI 运行时             │
└──────────────────────────────────────────────────────────────────────┘
```

<details>
<summary><b>展开查看全部内置能力（智能选模、本机中转、浏览器、电脑控制、DAG 编排等）</b></summary>

- **智能路由熔断（`hoxi-auto`）与本机 OpenAI 兼容中转**：实时统计延迟与失败分类，自动跳过慢节点与故障中转站并维持会话粘性以保住 Prompt 缓存；在回环地址暴露 `/v1/chat/completions`（独立哈希密钥，不入远程隧道），供 Cline、Continue、Cherry Studio、aider 等工具复用模型池；本地回环网关强制绕过系统代理，彻底告别代理 502。
- **角色化模型路由与独立审码（Observer）**：主对话用旗舰模型，标题、子代理、8 维记忆压缩与 Git Commit 可分别指定轻量或本地模型（Ollama / vLLM），并支持独立裁判模型审阅 Diff。
- **桌面浏览器窗口 / 无头模式 / Chrome Link 扩展**：默认打开登录态持久化的桌面 Chrome 窗口，支持人工接管登录与验证码，也可通过 Chrome Link 扩展（`extensions/chrome`）受控接管日常标签页。
- **原生电脑控制（`hoxi_computer`）**：支持 macOS 与 Windows 会话级单应用授权控制（严格本机独占，不对远程隧道、局域网或中继开放）。
- **多 Agent DAG 编排（Convoy）与 GitHub PR 审查（`forge`）**：一句话拆解任务 DAG 并为各子任务分配独立 Worktree；工作区内经 `gh` 直接查看 PR 状态、检查项与评论线程。
- **零外部依赖底座**：内置纯 Go SQLite（`internal/sqlitecli`）、BM25 + 符号代码索引、SHA-256 校验的 Agent Skills、MCP OAuth 2.1 PKCE、多工作区 Profile、`/goal` 目标追踪以及崩溃安全子进程回收账本。

</details>

---

## 从源码构建

**环境要求**：Go `>= 1.25`、Node.js `>= 20`（或 Bun `>= 1.2`）、[Wails CLI v2](https://wails.io)（`v2.13.0`）。Linux 如需启用操作系统级命令沙箱与无人值守模式，请安装 `bubblewrap`（`bwrap`）。

```bash
# 桌面端开发模式（带热更新）
wails dev

# 无头守护进程 / 浏览器模式
go run ./cmd/hoxi --no-desktop

# 构建生产安装包
./build-desktop.sh              # macOS (.app & .dmg)
.\scripts\build-windows.ps1     # Windows (安装包 & .zip)

# 门禁校验与测试
go run ./tools/contractcheck && go test -race ./internal/...
npm --prefix web run lint && npm --prefix web test && npm --prefix web run build
```

<details>
<summary><b>配套移动端源码构建（`mobile/`，Flutter）</b></summary>

```bash
cd mobile
flutter pub get && flutter gen-l10n
flutter analyze && flutter test
flutter run
```

</details>

---

## 文档索引

- **[README.md](README.md)** — English Documentation
- **[GoPanel (`hoxiai/gopanel`)](https://github.com/hoxiai/gopanel)** — 轻量级服务器运维与远程 AI 编程面板（支持 Hoxi 反向隧道）
- **[docs/architecture-overview.md](docs/architecture-overview.md)** & **[DEVELOPMENT.md](DEVELOPMENT.md)** — 架构总览、SSE/API 契约与 Worktree 状态机
- **[HANDOFF_AND_CLI_BRIDGE.md](HANDOFF_AND_CLI_BRIDGE.md)** — 跨 CLI 会话接管 IR 与本机凭据发现规范
- **[COMPUTER.md](COMPUTER.md)** & **[BROWSER.md](BROWSER.md)** — 原生电脑控制与浏览器自动化安全边界
- **[docs/shellpolicy-spec.md](docs/shellpolicy-spec.md)** & **[SECURITY.md](SECURITY.md)** — 审批策略规格、OS 沙箱与本地安全模型
- **[CONTRIBUTING.md](CONTRIBUTING.md)** · **[docs/telemetry.md](docs/telemetry.md)** · **[AGENTS.md](AGENTS.md)**

---

## 开源核心与协议

本仓库（`hoxiai/hoxi`）是 Hoxi 桌面端 / CLI 核心工程工作台（`Code` 模式）与开源移动端控制器（`mobile/`，**`Hoxi Remote`**）的 **Apache-2.0 上游研发主仓**。源码自编译即可获得零闭源依赖的完整开源构建；发布在 [GitHub Releases](https://github.com/hoxiai/hoxi/releases) 与 [hoxi.ai](https://hoxi.ai) 的官方签名安装包额外联编可选商业扩展（如 `Work` 模式）并完成公证签名。

Apache-2.0 © [Hoxi (hoxi.ai)](https://hoxi.ai) · [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)
