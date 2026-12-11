<p align="center">
  <a href="https://hoxi.ai"><img src="docs/assets/hoxi-banner.svg" alt="Hoxi" width="230" /></a>
</p>

<p align="center">
  <b>原生 macOS、Windows &amp; Linux 多 Agent 并行研发与本地远程协同工作台</b> —— Go + Wails + SolidJS 编写（约 30 MB 内存、0.2 秒冷启动），内置 Go 自研引擎、多 CLI 额度无缝接力、受控远程协同、OS 进程沙箱与手机 E2EE 遥控。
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

<p align="center">
  <img src="docs/assets/screenshot-zh-CN.webp" alt="Hoxi 桌面工作台界面 —— 多项目并行侧栏、待审批任务提醒、QA 远程协同 Worktree 会话、模型与思考强度切换及权限门控。" width="100%" />
</p>

---

## 快速安装

> **本地优先 · 零强制登录 · 一键纯离线**：直接填入自有 API Key（Anthropic、OpenAI、Gemini、DeepSeek、本地 Ollama/vLLM 或任意 OpenAI 兼容中转站）或接入本机外部 CLI 即可开工，无需注册 `hoxi.ai` 账号。设置 `HOXI_OFFLINE=1`（或在 **设置 → 网络与隐私** 开启）即可彻底关闭后台同步与更新检查。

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

1. **Claude Code / Codex 额度告急无缝顶上：内置 Go 原生引擎 + 跨 CLI 无损接管**
   开箱运行在进程内 **Hoxi Go Native 自研引擎**之上（零 Electron 套娃、无需常驻百兆外部 Sidecar），直接填自有 API Key、OpenAI 兼容中转站或本地 Ollama/vLLM 就能干活；同时把本机 **Claude Code**、**OpenAI Codex CLI**、**OpenCode**、**Antigravity (`agy`)**、**Gemini CLI**、**Qoder**、**CodeBuddy** 收进同一个三栏工作区。主力工具限流或额度用完时，一键导入原会话并热切换引擎继续推进，上下文与 **8 维持久记忆**不丢，`hoxi-auto` 还会自动熔断慢节点与故障中转站。（Qoder 与 CodeBuddy 仅运行只读 Plan 模式）
2. **架构师托底，非研发安全远程协同（目录边界保护 + 审批闭环）**
   你提前搭好项目骨架、数据库设计与工程规范，把单项目协作链接（`/qa/<token>`，支持局域网 / Tailscale、Cloudflare Tunnel 或 GoPanel 反向隧道）发给产品、测试或客户。对方无需配开发环境、不暴露本地源码，直接贴截图提问题并实时看脱敏修复进度；你通过**目录边界保护**（只读保护核心目录 / 仅允许修改指定目录）兜底，所有执行先审批后在本地沙箱/Worktree 运行，修完一键标记**待复测**，对方直接在页面**打回重修**或点**复测通过**形成闭环。
3. **Git Worktree 物理隔离 + 多模型同台赛马**
   每个会话独立运行在 `.hoxi/worktrees/<session-id>` 分支，多开 Agent 并行改代码互不污染；一条指令可同时派发 **2～4 个模型并发解题**，并排审阅 Diff 后一键合并，任意一步支持代码与对话同步回退（`/revert`）或分叉（`/fork`）。
4. **统一安全门控 + OS 沙箱（macOS Seatbelt / Linux `bwrap`）+ 手机 E2EE 遥控**
   跨引擎统一拦截破坏性命令与敏感凭据读取，执行中随时 **Steer 中途纠偏**。开启**无人值守模式**后强制运行在「隔离 Worktree + 操作系统级进程沙箱（macOS Seatbelt / Linux `bwrap`；Windows 暂不支持 OS 沙箱）」内，阻断凭据目录与容器套接字逃逸。外出可通过局域网、Cloudflare 中继或 [**GoPanel**](https://github.com/hoxiai/gopanel) 反向隧道，经 **1-RTT X25519 端到端加密**随时审批任务、看 Diff 与巡检服务器。

<details>
<summary><b>两个 3 分钟高频上手场景（额度接力 / 远程协同交付）</b></summary>

- **场景 1：Claude Code / Codex 额度用完，零断档切 Hoxi 继续写**
  1. 打开项目，在设置中填入自有 API Key、中转站或本地 Ollama/vLLM。
  2. 点击左侧「导入会话」，把本机 Claude Code / Codex CLI 的上下文直接拉进来。
  3. 切到内置 **Hoxi Native** 引擎继续对话，原有上下文与 8 维记忆自动承接。
- **场景 2：你搭架子把控质量，远程带产品 / 测试驱动 AI 落地**
  1. 先把工程结构与核心规范搭好，在项目任务栏打开「测试协作链接」。
  2. 设好「只读保护目录」（如 `internal/auth, migrations`）或「仅允许修改指定目录」（如 `web/src/pages, docs`），复制局域网或隧道链接发给协作者。
  3. 对方在页面提交需求/问题并附截图，你在桌面端把关审批并查看 Diff，修完标记「待复测」，对方验收后点击「复测通过」或「打回重修」。

</details>

---

## 架构一览

<p align="center">
  <img src="docs/assets/architecture-zh-CN.svg" alt="Hoxi 架构一览：桌面端与 Hoxi Remote 手机端经本地回环或 1-RTT X25519 端到端加密连接本地 Go 网关、统一安全门控、macOS Seatbelt / Linux bwrap 沙箱以及内置 Go Native 引擎与外部 CLI。" width="100%" />
</p>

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

# 在无头 Chrome 中运行任务编排界面回归。自定义安装路径可通过 CHROME_BIN 指定。
npm --prefix web run test:convoy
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

本仓库（`hoxiai/hoxi`）是 Hoxi 核心工程工作台（`Code` 模式）与开源移动端控制器（`mobile/`，**`Hoxi Remote`**）的 **Apache-2.0 上游研发主仓**，源码完整包含内置 Go 自研引擎、跨 CLI 接管、Git Worktree 隔离、OS 进程沙箱以及**单项目测试协作门户**（`/qa` 协作链接、目录边界保护、审批执行与复测闭环）。

源码自编译即可获得零闭源依赖的完整开源构建；发布在 [GitHub Releases](https://github.com/hoxiai/hoxi/releases) 与 [hoxi.ai](https://hoxi.ai) 的官方公证安装包额外联编可选商业扩展（如 `Work` 工作台模式及多角色 PM / QA 远程协同接入视图）。

Apache-2.0 © [Hoxi (hoxi.ai)](https://hoxi.ai) · [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)
