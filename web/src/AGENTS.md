# web/src/AGENTS.md

前端采用 SolidJS + TypeScript，严格遵循单向分层 `components/ -> store/ -> (services/ | policy/)`（`npm --prefix web run lint` 强制校验）。策略镜像目录另见 [`policy/AGENTS.md`](policy/AGENTS.md)。

## 硬约束

1. **分层边界与单一事实源**
   - `services/` 只做 HTTP/REST/SSE 与平台桥接，严禁导入 `store/` 或 `components/`，严禁裸调无前缀上游路径（统一 `/api/hoxi/*` 且关联会话/沙箱请求带 `?directory=`）。
   - `store/` 负责状态、跨视图领域聚合（如父子会话归组）、轮询、世代号与持久化；严禁导入 `components/`，禁建 `*-storage.ts` 脚手架，禁二级 `export *`（统一在 `store/workspace.ts` 扁平重导出）。
   - `components/` 严禁访问 `localStorage`、`window.runtime`、`EventsOn/EventsOff`，严禁新建领域聚合文件复制改写 `store/` 逻辑（需要变体请参数化 `store/` 函数）；订阅 API 必须使用返回的 unsubscribe 函数。
2. **SolidJS 响应式与有界局部状态**
   - 组件内**严禁解构 `props` 或 `store`**；`/api/hoxi/event` 高频增量经 `requestAnimationFrame` 批处理合并更新。
   - 列表行/卡片展开态（如子 Agent 抽屉、`ThoughtBox`）按稳定 ID（`session.id` / `part.id`）存于 Store 或有容量上限（FIFO/LRU）的模块级集合，禁挂组件局部 Signal（重挂载丢状态）或无界累积。
   - 避免脱离 Solid 代理用平行数组或首键抽样手写脏检查；需要避开深层 Proxy 开销时在写入口递增单调 Revision Signal。
3. **成对清理、防过期响应与单一写入口**
   - `addEventListener`、`ResizeObserver`、定时器、WS/PTY 须在 `onCleanup` 销毁；按 `sessionID`/`messageID` 索引的 Store Map（如 `lastDispatchBySession`、`autoFailoverPendingAtBySession`）须在轮次 `idle` 与会话删除时成对清理。
   - 所有异步写 Store（含弹窗）须校验当前 `sessionID`/目录或请求世代号丢弃过期响应；挂起动作（pending deep link）须带切换项目/超时过期条件；派生全局状态（如 `activeProjectID`）只保留单一写入口，SSE 不得顺手覆写。
4. **i18n 规范**
   - UI 文案统一走 `t("domain.key", params)`，双语键与 `{param}` 100% 对齐，由 `i18n/types.ts` 自动推导类型（禁手写 `domain-*-types.ts`），**`zh-CN` 词条结尾严禁加中文句号「。」**。
