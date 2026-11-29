# internal/runner/AGENTS.md

本目录负责多运行时执行协调、Hook 审批门控、进程控制与会话状态。审批策略核心规则见 [`shellpolicy/AGENTS.md`](shellpolicy/AGENTS.md) 与 [`docs/shellpolicy-spec.md`](../../docs/shellpolicy-spec.md)。

## 硬约束

1. **所有会执行 Shell 命令的工具必须走 `gateCommand`**
   - 接入新运行时或新工具（如 Claude `Bash`/`Monitor`、Gemini `run_shell_command`、agy `run_command`）前先确认其是否执行命令；走通用工具门会在 `auto`/`trusted` 下漏放 `sudo`/强推/读 `.env`。
   - 未知工具一律 `ask`，禁按工具名前缀（`read_*`/`list_*`）自动放行；网络工具视为外发走策略判定。
2. **OpenCode 权限与授权隔离**
   - OpenCode 配置的 `permission` 必须保持 `ask` 且对象规则带 `"*": "ask"` 兜底。
   - **永不向 OpenCode 发送 `always`**：发给 OpenCode 的永远是一次性批准，会话级授权仅由 Hoxi 侧内存记录（`approval_opencode_always.go` / `file_grants.go`）且严格按会话隔离、可撤销；`inline-script` 与单主机 SSH 等会话类授权严禁经远程隧道授予。
   - 审批超时永远回复 `reject`，绝不放行；`/api/hoxi/permission/deferred` 不入隧道。
3. **进程控制严禁扩大杀进程范围**
   - 停止/清理进程严格限定在**本会话自己的进程树**；找不到目标直接返回未找到，**严禁“匹配不到就杀全部候选”的回退**，绝不波及共享守护进程、PTY 或 MCP。
   - 结束本会话进程放行（`owned_process.go`）只认 Hoxi 运行时记录的进程组，任一 `pkill` 目标不属本会话或含动态参数即询问。
   - 并发安装/启动走同一锁或 `singleflight`；下载写唯一临时文件并在循环内做 SHA256 校验，校验失败绝不落到未校验安装。
4. **会话内存状态成对清理、重启可恢复与轮询幂等**
   - `runner.Service` 上按 `sessionID` / `messageID` 索引的 `sync.Map`（如 `openCodeChildParent`、`managedOpenCode`、`editedFiles`、`userSkillByMsg`、`stoppedTools`、`cliSystemDelivered`）必须在**轮次 `idle` 与会话删除**时成对清理，禁新增“只写不删”旁路 Map。
   - 影响会话归属或父子层级的关系必须持久化到 `SessionRecord` 并在启动恢复；重写子会话审批的 `sessionID` 为根会话 ID 时，必须在 `metadata` 保留 `subagentSessionID`。
   - `GET /permission`、`GET /question` 等轮询路径派生的孤儿清理必须有单次 claim/settled 幂等状态机，严禁无锁重复派生请求。
   - 跨层错误与冷却解析（`turn_retry.go`、`provider/quota_reset.go`、`web/src/store/auto-failover.ts`）须保持语义一致，避免宽泛正则误判。
