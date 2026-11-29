# internal/gateway/AGENTS.md

本目录是 Tier 2 协调网关，负责路由注册、GoPanel 远程隧道门控、文件访问确认与内部 LLM 注入。远程契约见 [`docs/gopanel-hoxi-remote-tunnel.md`](../../docs/gopanel-hoxi-remote-tunnel.md)。

## 硬约束

1. **GoPanel 隧道白名单：只用显式「方法 + 路由」，严禁前缀放行**
   - 新增领域路由默认**不可**经隧道访问；禁止引入 `tunnelRoutePrefixes`（`tools/contractcheck` 阻断）。
   - **永不入隧道**：命令执行或写执行配置（`verify-run`、`verify-config`、Hook 安装）、`open`/启动程序、工作区外文件读写/列目录、账号/提供商/凭据/更新器/浏览器、本地回环中转 `relay`、`/api/hoxi/pty`、`/api/hoxi/permission/deferred` 及 OpenCode 原始透传（含 `/permission/*`、`/session/*/permissions/*` 直连写请求）。
   - 开放任何新隧道路由必须同步：① 更新 [`docs/gopanel-hoxi-remote-tunnel.md`](../../docs/gopanel-hoxi-remote-tunnel.md)；② 在 `TestTunnelRouteAllowlist` 补**允许用例 + 相邻路由拒绝用例**。
   - 经隧道的文件读取必须限制在已注册工作区与会话 worktree 内；手机侧确认卡片绝不能替代桌面 PreToolUse 门控。
2. **桌面敏感文件访问确认（`file_access.go`）**
   - `GET /file/content` 与 `POST /api/hoxi/file/open` 命中 `isSensitiveCredentialPath` 时，桌面端每次弹一次原生确认（永不记忆、永不入“始终允许”、并发不叠加），无对话框/超时/取消/报错一律拒绝；远程请求永远直接 403，绝不触发桌面弹窗。
3. **本地监听、代理传输与后台 LLM 外发边界**
   - 网关仅监听 `127.0.0.1`；反向代理 `Transport` 须配 `Proxy: nil` 与 `FlushInterval: -1` 并长生命周期复用；外部响应和进程输出用 `io.LimitReader` 限流。
   - **后台 LLM 调用（标题、commit message 等）严禁静默回退到用户未选择的提供商**：未显式配置该角色模型时走本地启发式或跳过；严禁在辅助外发载荷中附带提示词、代码、Diff 或会话内容。
4. **分层红线**
   - 严禁反向 `import internal/app` 或 `internal/cli`；业务领域包需要 LLM 能力时由本层注入 `internal/llm.Client`，不得让业务包直引 `internal/provider`。
