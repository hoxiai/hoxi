# web/src/policy/AGENTS.md

本目录是 Go 审批策略（`internal/runner/shellpolicy/`）的前端与 OpenCode 插件 JS 镜像。完整策略规格见 [`docs/shellpolicy-spec.md`](../../../docs/shellpolicy-spec.md)。

## 硬约束

1. **保持纯模块与命名规范**
   - 文件名统一小写 `kebab-case.js`；严禁导入 `services/`、`store/`、`components/`，严禁访问 `localStorage` 或 `window.runtime`（`npm --prefix web run check:lines` 强制阻断）。
   - JS 侧仅作词法说明与 UI 预判，符号链接解析、真实根目录核实与最终放行裁决始终以 Go 门控为准；缺少可信环境时必须保守返回风险/询问。
2. **与 Go 策略及共享 fixture 严格同步**
   - 严禁只改 JS 不改 Go 或只改 Go 不改 JS；新增/调整规则须同步更新 `internal/runner/shellpolicy/testdata/*.cases.json`（含绕过拒绝用例），并运行 `go test ./internal/runner/shellpolicy/...` 与 `npm --prefix web test`。
3. **改后必重编插件产物**
   - 每次修改本目录 `.js` 后，必须用根目录 `AGENTS.md` 中的 `esbuild` 命令重新生成 `internal/opencode/browser_plugin.mjs` 并运行 `go run ./tools/contractcheck` 验证字节级一致。
