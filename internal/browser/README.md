# Browser Service (`internal/browser`)

Package `browser` implements Hoxi's Chromium-based workspace (`window` persistent desktop window, `chrome` Chrome Link MV3 extension bridge, `background` persistent headless, and `headless` isolated temporary contexts). The inspector, native agent and OpenCode plugin use `/api/hoxi/browser/*`; external CLI runtimes (Antigravity, Claude Code, Gemini CLI, Codex, CodeBuddy, Qoder) access `hoxi_browser` over the desktop-only per-turn loopback MCP endpoint `/api/hoxi/browser/mcp` authenticated by a short-lived single-session bearer token.

Only the desktop UI may opt in via `{"action":"mode","window":false,"background":true}`. The state returns `mode: "background"` even after an idle close. The existing `{"action":"mode","window":false}` selects Temporary, and `window:true` selects Desktop. Neither action deletes saved login data. Preview scopes are never eligible for persistent background storage.

For full user-facing behavior, mode semantics, and plugin build instructions, see [`../../BROWSER.md`](../../BROWSER.md).

## Initialization & Origin Trust

- `New()` creates a service without launching Chrome. The initial agent token is random and undisclosed; callers must invoke `SetAgentToken(token)` to enable agent tool access (an empty token disables agent access).
- HTTP UI access requires exact origin configuration via `SetUIOrigins(origins ...string)`. Built-in native Wails origins (`wails://wails`, `wails://wails.localhost`, `wails://app.wails.localhost`) are always trusted on loopback/Wails hosts.
- Origin-less UI requests must send `X-Hoxi-Browser: true` and `Sec-Fetch-Site: same-origin` (or empty `Sec-Fetch-Site` on native Wails hosts).
- Agent requests must send `Authorization: Bearer <token>` and `X-Hoxi-Agent: true`, and must not include browser `Origin`, `Sec-Fetch-Site`, or `X-Hoxi-Browser` headers. During takeover, `action: diagnostics` returns ownership only (`manual: true`, `manualReason`, empty tabs, no logs); all other agent requests including snapshots are denied with the same reason. Reasons: `user_takeover`, `user_stop`, `control_pending`, `needs_login`, `needs_human_verify`. Idle cleanup skips manual and pending scopes. Restart restores window/profile preferences, not the previous process's control lock.

## Engine and desktop control

- `engines.go` resolves Chrome → Edge → Chromium at process startup. A pinned browser never falls back. Custom executables require a local native picker, a recognized name and native binary header, and a matching stored SHA-256 on subsequent launches. These checks do not verify the publisher. Existing scopes keep their executable; a temporary scope cannot join a pool running another executable.
- Desktop profile roots retain Chrome's default path, with `-edge`, `-chromium` or `-custom/<path hash>/profile` for other installations. Background profile identities incorporate the engine namespace; conversation cleanup covers all variants.
- macOS builds with cgo check the default file keychain's status before cold-starting Desktop or Background. A failed check returns `409` without acquiring a profile or changing manual ownership. Concurrent checks share a single native call; each waiter has a two-second limit. macOS Go integration tests and the DOM test runner use `--use-mock-keychain` with disposable profiles. Neither `HOXI_BROWSER_TEST` nor browser settings can enable mock storage on persistent profiles in a production build. Non-cgo builds retain native browser behavior without the preflight.
- `activity.go` tracks the resolved caller before waiting for a shared scope. Only agent actions in a desktop window or Chrome Link start control feedback. The native gateway overlay consumes `ControlChanges` and `ControlActivities`; `ControlFromDesktop` uses an opaque generation handle, never an HTTP route. Never wait for `scope.gate` while holding `activity.mu`. Stop leaves manual mode on; the UI's `control` action can release it. `outline.go` uses the target's CDP Overlay domain, not a page script.
- Agent tab lists, state and frame reads exclude other conversations' private tabs. A shared store portal remains usable. A deleted conversation's pages are left open for the user but aren't automatically reassigned. Chrome Link pairing belongs to a dedicated caller scope. Saved credentials never reconnect to arbitrary idle browsers; ambiguous pairings require the one-use code. Extension 0.3.2 uses `agentActivity` on agent commands and optional `activeTab` / `detachedTab` on heartbeat frames, outside the ordered reply stream.

## HTTP & WebSocket Endpoints

All session-scoped endpoints under `/api/hoxi/browser/` (except the extension handshake and global settings) require query parameters `directory` (canonicalized existing directory) and `sessionID` (1–128 alphanumeric/`_`/`.`/`-`). Up to 8 scopes coexist; unused scopes are reaped after 30 minutes of inactivity by default (configurable via browser settings) when their owning sessions are idle (`idleClosed: true`).

| Route | Method | Audience | Description |
| :--- | :--- | :--- | :--- |
| `/api/hoxi/browser/settings` | `GET` / `PUT` / `POST` | Desktop only | Gateway-managed lifecycle settings and `engine`, `detected`, `effective`, `customName?`. `{"engine":"custom"}` opens the native picker; executable paths and hashes are neither accepted nor returned. |
| `/api/hoxi/browser/state` | `GET` | UI & Agent | Returns `{mode, url, title, tabs:[{id,title,url}], tabID, manual, navigation?, idleClosed?, idleMinutes?, canFitPanel?}`. `canFitPanel` is a desktop UI capability for the current tab. |
| `/api/hoxi/browser/frame` | `GET` | UI & Agent | Standalone JPEG screenshot of the current viewport (`404` if not started) |
| `/api/hoxi/browser/stream` | `GET` (WS) | UI only | Continuous JPEG frame stream (`{image, width, height, tabID}`) with client `"ack"` backpressure. Quality is **92** for CDP screencast (`window` / `headless`) and **80** for Chrome Link periodic capture (`~750ms`) and standalone `capture`/`screenshot` actions |
| `/api/hoxi/browser/action` | `POST` | UI & Agent | Executes browser actions (`navigate`, `back`, `forward`, `reload`, `stop_loading`, `click`, `hover`, `drag`, `type`, `select`, `key`, `scroll`, `wait`, `dialog`, `upload`, `pointer`, `wheel`, `zoom`, `context`, `copy`, `paste`, `snapshot`, `screenshot`, `evaluate`, `tab_new`, `tab_select`, `tab_close`, `control`, `pair`, `resize`, `viewport_reset`, `upload_cancel`, `close`) |
| `/api/hoxi/browser/workflows` | `GET` / `POST` | UI only | `GET` returns `{upload?, dialog?, downloads:[], error?}`; `POST` accepts/dismisses active JS dialogs (`{requestID, accept, text?}`) |
| `/api/hoxi/browser/mcp` | `POST` / `DELETE` | External CLI MCP | Desktop-only Streamable HTTP JSON-RPC 2.0 MCP server (`hoxi-browser`) exposing `hoxi_browser` to non-read-only external CLI turns via a per-turn scoped bearer token (revoked on turn end and session delete; never exposed on tunnels or remote listeners) |
| `/api/hoxi/browser/upload` | `POST` | UI only | Multipart file upload for an intercepted file chooser (up to 50 MiB per request, 1 GiB per-scope transfer cap) |
| `/api/hoxi/browser/download-{save,open,reveal,cancel}` | `POST` | UI only | Saves, opens, reveals in Finder/Explorer, or cancels a tracked browser download (`{requestID}`) |
| `/api/hoxi/browser/diagnostics` | `GET` / `POST` | UI only | Returns (and on `POST`, clears) up to 100 console error/warning, uncaught exception, and failed network request diagnostics for the active tab |
| `/api/hoxi/browser/extension` | `GET` (WS) | Chrome Link | Accepts only `chrome-extension://<32-char-id>` Origin on loopback Host. Authenticates first frame `{token, features}` via either a 2-minute one-time `pairToken` or the persisted 64-hex `linkToken` (`~/.hoxi/browser-profile/.hoxi-extension-token`), supports multi-tab (`tab_new`, `tab_select`, `tab_close`), child/popup auto-attach (`openerTabId`), and `viewport` emulation |

Desktop previews may opt into temporary tab reflow by adding `panelTabID`, `panelWidth` and `panelHeight` together to the stream URL. The service checks the caller's tab binding and active target under the scope gate, enforces the `resize` limits at 1×, and clears the override on stream teardown. These parameters never change the shared window size or the scope's saved viewport. Other modes use the ordinary stream without these parameters.

## Verification

```sh
go test -race ./internal/browser
node --test extensions/chrome/*.test.mjs
HOXI_BROWSER_TEST=1 go test -race ./internal/browser ./internal/gateway -run 'Test(ChromeDesktopActivity|ChromeActivity|BrowserHUDChromeBridge)' -v -count=1
HOXI_BROWSER_TEST=1 go test -race ./internal/browser -run '^TestBackground' -v -count=1
node web/scripts/run-browser-test.mjs src/__tests__/background-control.browser.tsx
HOXI_BROWSER_TEST=1 go test -race ./internal/browser -count=1
```
