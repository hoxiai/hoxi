<p align="center">
  <a href="https://hoxi.ai"><img src="docs/assets/hoxi-banner.svg" alt="Hoxi" width="230" /></a>
</p>

<p align="center">
  <b>本地优先的 AI 编程工作台，支持 macOS、Windows 和 Linux</b><br />
  让多个 Agent 并行写代码，自己审查差异、决定哪些命令可以执行。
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

**本仓库提供按 [Apache-2.0](LICENSE) 开源的 Hoxi Code 桌面端和 CLI。** 你可以自带 API Key（BYOK）、使用本地模型或接入已有 CLI。无需 Hoxi 账号或私有仓库，就能自行构建、修改和审计从编写代码到审批执行的全过程。

只需要 Code，请[从源码构建](#从源码构建)。[官方安装包](#快速安装)可额外包含团队 QA 等商业扩展。新版手机应用单独分发。[查看版本边界](#开源核心与协议)。

<p align="center">
  <img src="docs/assets/screenshot-zh-CN.webp" alt="Hoxi 桌面工作台的项目会话、模型选择和执行审批。图中的 QA 会话需要扩展。" width="100%" />
</p>

---

## 快速安装

> 设置 `HOXI_OFFLINE=1` 可关闭[发往 hoxi.ai 的后台辅助请求](docs/telemetry.md)，不会阻断你主动选择的模型服务或 CLI 的网络请求。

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
- **手机控制（可选）**：Hoxi 手机应用单独分发，桌面端[配对与加密协议](docs/remote-access-e2e-contract.md)继续公开供审计。

---

## 核心卖点

1. **Claude Code / Codex 额度告急无缝顶上：内置 Go 原生引擎 + 跨 CLI 无损接管**
   开箱运行在进程内 **Hoxi Go Native 自研引擎**之上（零 Electron 套娃、无需常驻百兆外部 Sidecar），直接填自有 API Key、OpenAI 兼容中转站或本地 Ollama/vLLM 就能干活；同时把本机 **Claude Code**、**OpenAI Codex CLI**、**OpenCode**、**Antigravity (`agy`)**、**Gemini CLI**、**Qoder**、**CodeBuddy** 收进同一个三栏工作区。主力工具限流或额度用完时，一键导入原会话并热切换引擎继续推进，上下文与 **8 维持久记忆**不丢，`hoxi-auto` 还会自动熔断慢节点与故障中转站。（Qoder 与 CodeBuddy 仅运行只读 Plan 模式）
2. **在独立的 Git Worktree 中比较方案**
   为并行会话分别创建工作树，把同一任务交给 **2～4 个模型**，并排审阅差异后合入选中的方案。也可用 `/revert` 回退或用 `/fork` 从某轮对话分叉。
3. **自己把关本机执行**
   在桌面审查命令和敏感文件访问请求，执行中可以纠偏或停止。无人值守模式要求隔离工作树和操作系统沙箱（macOS Seatbelt 或 Linux `bwrap`，Windows 暂无系统沙箱）。[审批策略](docs/shellpolicy-spec.md)随源码公开。

<details>
<summary><b>用另一个模型继续本机 CLI 会话</b></summary>

- **Claude Code / Codex 额度用完，切换到 Hoxi 继续写**
  1. 打开项目，在设置中填入自有 API Key、中转站或本地 Ollama/vLLM。
  2. 点击左侧「导入会话」，把本机 Claude Code / Codex CLI 的上下文直接拉进来。
  3. 切到内置 **Hoxi Native** 引擎继续对话，原有上下文与 8 维记忆自动承接。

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

在干净的源码目录中准备 Go 1.25+、Node.js 22、npm 和 [Wails 系统依赖](https://wails.io/docs/gettingstarted/installation/)。运行 `wails dev` 需安装 Wails CLI v2.13.0，Linux 系统沙箱需要 `bubblewrap`。Go 按 [go.mod](go.mod) 锁定的版本获取公开的 [Agent SDK](https://github.com/hoxiai/hoxi-agent)，不需要另行检出相邻仓库。

```bash
# 桌面入口会嵌入 Web 资源，先安装依赖并构建前端
npm --prefix web ci
npm --prefix web run build
go build -o hoxi ./cmd/hoxi

# 桌面端开发模式（带热更新）
wails dev

# 无头守护进程 / 浏览器模式
go run ./cmd/hoxi --no-desktop

# 构建生产安装包
./build-desktop.sh              # macOS (.app & .dmg)
.\scripts\build-windows.ps1     # Windows (安装包 & .zip)

# 复核独立构建（需要 Python 3），完整检查见 CONTRIBUTING.md
python3 scripts/check-oss-hygiene.py --standalone
go run ./tools/contractcheck && go test -race ./internal/...
npm --prefix web run lint && npm --prefix web test

# 在无头 Chrome 中运行任务编排界面回归。自定义安装路径可通过 CHROME_BIN 指定。
npm --prefix web run test:convoy
```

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

| 交付方式 | 包含内容 |
| --- | --- |
| **Code 开源核心（本仓库）** | 桌面端和 CLI、原生 Agent、BYOK、跨 CLI 接管、并行工作树与差异审查。审批、沙箱、本地浏览器与电脑控制、桌面配对及远程加密协议都留在公开代码中。 |
| **可选商业扩展** | 官方安装包可额外提供 Work 工作台、桌面登录、会员权益、官方模型渠道与在线目录、云工具、团队 QA、托管自动化和内容生产。源码独立构建不包含这些业务实现。 |
| **手机应用** | 单独安装和配对。访问范围与最终审批由桌面端控制。 |

没有 QA 扩展时，宿主不提供协作链接服务，也不读写本机 QA 账本。启用扩展后，项目链接允许测试人员提单和复测，不授予桌面控制权限。参见[贡献边界](CONTRIBUTING.md#scope-of-new-work)。

**Hoxi Remote 已停止维护**。[v0.7.16 手机端源码](https://github.com/hoxiai/hoxi/tree/v0.7.16/mobile)仍按 Apache-2.0 提供，后续桌面版本不再附带 Remote APK。新版 Hoxi 手机应用需要单独安装并重新配对，请在桌面端撤销旧配对。

遵守 [Apache-2.0](LICENSE) 条款即可商用、修改和再分发本仓库代码。面向个人开发者是产品定位，不是用途限制。本仓库的授权不涵盖单独分发的扩展和服务，另见 [NOTICE](NOTICE)。

Apache-2.0 © [Hoxi (hoxi.ai)](https://hoxi.ai) · [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)
