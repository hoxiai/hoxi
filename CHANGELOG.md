# Changelog

All notable releases of **Hoxi Desktop** are documented below. Full per-version release notes are archived under [`docs/release-notes/`](docs/release-notes/).

## [v0.8.5](docs/release-notes/v0.8.5.md) — 2026-12-27

- **Add work without interrupting a turn**: Append a task to a running native session or add dependent subtasks to an active plan. Follow the parent session's wrap-up through completion or failure.
- **Safer merges and commits**: Pin each repository's starting commit, reject missing or detached task worktrees, and protect partial staging and concurrent Git writes during selective commits.
- **Drafts and attachments**: Preserve attachments when copying messages, switching sessions or sending to a new isolated worktree. Failed goal submissions no longer leave a new goal running.
- **Browser and CLI controls**: Use Hoxi's approval-gated browser from supported external CLIs, cancel pending calls, collapse the floating toolbar and wait for new tabs to load reliably. Improved Antigravity compatibility and reduced unnecessary approval prompts.

## [v0.8.4](docs/release-notes/v0.8.4.md) — 2026-12-25

- **Browser Automation Engine Selection, Session-Aware Takeover & Desktop Control Ownership**: Detect Chrome, Edge, and Chromium with pinned local executables; display controlling project, session, and tab across browser and computer controls with handoff/stop actions, stale-grant rejection, opt-in browser preview, and macOS keychain preflight recovery guidance.
- **Cross-Workspace Reply Forwarding & Local CLI Side Chat**: Forward assistant replies to existing chats across workspaces as drafts or queued messages without interrupting active turns; guarded CJK IME composition keys in Side Chat and added strictly read-only local CLI model support to Side Chat and `/btw`.
- **Native Engine `hoxi-agent v0.1.23`, Stream & Resume Reliability, and Accurate Task Cancellation**: Upgraded `hoxi-agent` to `v0.1.23`, bounded stream header waits separately from body stalls, preserved byte-identical prompt-cache parity across restarts/resumes, passed authorized `--add-dir` workspace roots to CLI runtimes, added structured out-of-workspace subtask scope recovery, and stopped killed or aborted tasks/subagents from settling as completed.
- **macOS WKWebView Hang Watchdog, Media Capability & UI Polish**: Added a macOS WKWebView responsiveness watchdog with non-blocking reload recovery, exposed a desktop-only capability-scoped local Range media streaming hook, hardened session MCP overrides and credential path guards, reduced renderer/verification/search overhead, and refined read tool cards, Work result-file previews, and frosted-glass turn hover footers.

## [v0.8.3](docs/release-notes/v0.8.3.md) — 2026-12-22

- **Computer Control — Isolated Virtual Desktop, BYOK Visual Grounding & Cross-Platform Parity**: Added an isolated network-disabled Virtual Desktop sandbox alongside Linux AT-SPI2/X11 and warm Windows UIA worker parity, cross-app HUD with `Esc×2` kill switch, two-stage BYOK visual grounding with password masking, Set-of-Mark annotations, native OCR, macOS Retina zoom, attached sheets, native menus, and fail-fast action batching.
- **Browser Precision Engine — Controlled Uploads, Closed Shadow DOM & Headless Pool**: Upgraded `hoxi_browser` with actionability checks, drag/dialog/select/wait workflows, controlled file uploads (strict sensitive-path blocks and mandatory one-time approvals across Native, OpenCode, and CLI hooks), closed Shadow DOM AXTree probing, project-scoped background profiles, and pooled headless contexts.
- **Session-Confined Persistent LSP, Interactive CLI & `hoxi-agent v0.1.22`**: Enabled OS-sandboxed persistent language servers (`workspace/symbol`, hover, definition, implementations, diagnostics) with code-index enrichment and session-scope invalidation, added an interactive raw-TTY CLI line editor with turn-only `Ctrl+C`, and upgraded the native engine to `hoxi-agent v0.1.22`.
- **Cross-Workspace Delegation, Independent Diff Review, Selective Commit & Recall**: Added user-approved cross-workspace task delegation with composer result return, independent cross-model diff review, pre-merge verification gate, isolated-index selective file commits, cross-workspace `Cmd+K` recall, redesigned Side Chat with HTTP model picker, multi-session focus retention, and single-package preset app launch parameters.

## [v0.8.2](docs/release-notes/v0.8.2.md) — 2026-12-19

- **Multi-folder workspace subtasks & atomic cross-repo merge**: Convoy subtasks can target configured additional workspace folders with server-side scope validation, per-repo worktree isolation, cross-repo dependency propagation, isolated-session sibling write-grant guards, and atomic multi-repo merge with full rollback on conflict.
- **Composer folder drag-and-drop**: Drag folders from OS or the file tree into the chat composer with timeline chips, draft restore, `.env` protection, and clean stripping from titles, routing, and share exports.
- **Native engine `hoxi-agent v0.1.21`, model compatibility & CLI failover**: Upgraded `hoxi-agent` to `v0.1.21` (400 param compat fallback, Gemini schema sanitization, open-ended model version matching, paged MCP discovery), added live Codex/Antigravity quota indicators, Antigravity circuit breaker & CLI auto-failover, immediate retry after region errors, and PreToolUse `.git` read pre-denial.
- **Scoped development grants & sandbox hardening**: Added scoped dev approval grants and reason analytics, private loopback Seatbelt broker scoping with per-partition port snapshots, hardened MCP guard snapshots/audits/asset guards, and generic launch profiles with `--app` startup hooks.

## [v0.8.1](docs/release-notes/v0.8.1.md) — 2026-12-15

- **SSH & Data settings**: Dedicated **SSH & Data** tab with native key/certificate file picker, PEM paste/upload, `ssh-agent` and OpenSSH `CertificateFile` support, Save & Test verification, and `@profile` composer shortcuts.
- **Trusted-mode approval accuracy**: Eliminated false-positive prompts across `edit_file`, quoted non-shell heredocs, `.hoxi/skills`/`.agents/skills` boundaries, literal command variables, `git -C` doom-loop tracking, and opt-in exec-flag exemptions.
- **macOS Seatbelt sandbox & overlays**: Enabled on-device Apple Vision/Metal/ANE read-only compute and scoped local-loopback rendering + Chromium Mach rendezvous for `NetworkLocal` partitioned services, and hardened floating overlay `service.fetch` path/query validation.

## [v0.8.0](docs/release-notes/v0.8.0.md) — 2026-12-14

- **Projects and conversations**: Archive and restore projects, ask follow-up questions in side chats, undo individual turns and preview videos at full size. Added the Studio Neutral theme, adjustable thread width and desktop overlays on macOS and Windows.
- **Audio generation**: Added music and sound generation (`hoxi_music` / `hoxi_sound`) with dedicated model roles, BYOK and opt-in cloud adapters in the optional audio extension, per-request desktop approval, validated MP3 delivery and inline timeline playback.
- **Remote tools**: Connect to remote MCP servers with OAuth PKCE or bearer tokens, import SSH profiles and review changes to tool definitions. Updated the native engine to `hoxi-agent v0.1.20`.
- **Reliability and isolation**: Reduced macOS background memory use, improved concurrent streaming and tightened Linux sandbox write scopes. Linux now requests approval instead of relying on automatic containment for opaque commands.
- **Distribution**: Standalone local coding remains available without sign-in. Hosted services are optional extensions. Desktop releases no longer bundle a Hoxi Remote APK.

## [v0.7.16](docs/release-notes/v0.7.16.md) — 2026-12-13

- **Background Browser & Computer Control**: Added persistent per-conversation Background browser mode with isolated local profiles and read-only previews until takeover, inspector-fitted previews with on-demand tab reflow, and a global Computer background-only lock with sandbox/shellpolicy protection.
- **Native Agent (`hoxi-agent v0.1.18`) & Video Analysis**: Upgraded the built-in Go native engine to `v0.1.18` with approval-gated Astra video analysis (`video_read`), live compaction progress, provider quota-exhaustion reporting, and preserved concurrent session notices.
- **Timeline, Composer, Tasks & Performance**: Refined chat streaming reveal and scroll hygiene, added timeline shell command purposes, pre-send media attachment previews, inline subtask execution in Tasks, monthly check-in cap status, background stream isolation, and fixes for Markdown inline links, `video_read`, compaction state, and preview scrolling.

## [v0.7.15](docs/release-notes/v0.7.15.md) — 2026-12-11

- **Parallel Tasks & Worktree Delivery**: Improved inline task-group recovery, launch validation, event ordering, and archive/restore. Worktree delivery handles nested repositories and submodules more reliably and rejects empty deliveries.
- **Project Collaboration**: Added live task updates and pending counts, in-portal questions, and stronger recovery after reconnect or restart. Hoxi Remote adds web projects to the workbench.
- **Session & Runtime Reliability**: Improved default model resolution, replay of tool notices, approval scoping, and cleanup of native runtime processes. Kept session and subagent state consistent across switches and reconnects.

## [v0.7.14](docs/release-notes/v0.7.14.md) — 2026-12-07

- **Windows Auto-Updates & CDN Mirrors**: Restored Windows in-app `.zip` self-updates for unsigned official releases (backed by HTTPS, SHA-256, PE architecture, and `--version` verification while preserving strict Authenticode publisher pinning on signed installs) and enabled automatic CDN mirror sync to `cdn.hoxi.dev`. Windows `v0.7.9`–`v0.7.13` users should install `v0.7.14` manually once to re-enable in-app updates.
- **Cleaner Subagent Sidebar**: Surface only live, approval-waiting, actively viewed, or search-matched subagents in the left sidebar with simplified semantic glyph rows and auto-retracting drawers.

## [v0.7.13](docs/release-notes/v0.7.13.md) — 2026-12-07

- **Subagent Delegation**: Delegate to subagents with `@agent`, see which runtimes support delegation, and identify built-in agents by their distinct avatars and localized descriptions.
- **Workspace Checks**: Keep post-edit checks on the existing CLI path; persistent language servers are not enabled in this release. QA tasks now discover read-only workspace references.
- **Desktop Reliability & Usage**: Improve macOS single-instance and WebView recovery, pause Work polling while hidden, show compact relative time in the session sidebar, and report cache-hit rates only when the reported token totals support them.

## [v0.7.12](docs/release-notes/v0.7.12.md) — 2026-12-03

- **GPT-5 / GPT-6 / Codex Native Coding Upgrade (`hoxi-agent v0.1.11`)**: Aligned OpenAI Responses protocol replay (`phase`, interleaved `blockOrder`, stateless `encrypted_content`, native freeform `apply_patch`, `strict: false`, and `parallel_tool_calls`), fixed OpenAI/Codex effort defaults and clamping, raised fallback output limits to 32K with a 360s anti-stall timeout, hardened `apply_patch` matching and `commentary`-only recovery, and added the built-in `review` subagent and cross-turn cache probing.
- **Busy Queueing, Step-Boundary Steer & Recall**: Defaulted busy `Enter` to queued sends with `Alt+Enter` step-boundary steering, added a pending steer indicator and race-free recall to the composer, and resolved end-of-turn steer-drop races, late-steer part collisions, and steer-aborted tool replay boundaries.
- **Local Codex Handoff, System Proxy & Performance**: Defaulted local Codex integration to `codex-runner` CLI without copying credentials, wired macOS/Windows OS system proxies into native web/MCP transports, improved SSE streaming/TTFT/HTTP 499 reporting, included Go toolchain bin dirs in GUI `PATH`, allowed cross-folder workspace globs, and eliminated diff fan-out and hot-path transcript clone churn.

## [v0.7.11](docs/release-notes/v0.7.11.md) — 2026-12-01

- **Immediate Steering by Default & Live Config Sync**: Busy native sessions now steer immediately instead of queueing, runtime config changes apply mid-turn without restart, completed steps show rounded durations, and the turn footer is simplified.
- **Shell Approval Refinement & Sandbox Hardening**: Isolated quoted non-shell heredocs from shell-syntax checks, hardened interpreter opacity detection, allowed read-only `.git` marker checks in expanded literal loops, added opt-in high-risk command exemptions, and reused queued session shell grants instead of re-prompting.
- **Scoped Skills, Token Accounting & Provider Failover**: Scoped global skill auto-exposure per workspace with a new `tokenaudit` CLI, tracked lossless token usage while preserving prompt cache, recovered provider failures via a reasoning-disable downgrade chain with hardened effort caching, and polished error copying, compact timestamps, and custom endpoint auto-save with navigation guards.

## [v0.7.10](docs/release-notes/v0.7.10.md) — 2026-11-30

- **Modular Native Engine & Multi-Runtime Subagent Isolation**: Adopted the standalone `github.com/hoxiai/hoxi-agent v0.1.0` core module; aligned subagent lifecycle attribution, approval and question routing, doom-loop scoping, cross-turn wake guards, PascalCase `DeniedTools` matching, and parallel sibling file edit leases across Native, Claude Code, OpenCode, and Antigravity runtimes.
- **Linux Bubblewrap Sandbox & Shell Approval Hardening**: Added a Linux `bubblewrap (bwrap)` OS sandbox backend with root scanning, symlink mount resolution, rename-escape pinning, XDG/1Password secret masking, and `PathScope` propagation; reduced read-only approval false positives and de-noised the approval popover while closing inline-write executor-chain bypasses and SQLite `fsdir`/`zipfile` masking gaps.
- **Windows Borderless Installer, Sidebar Polish & Mobile Release Fixes**: Refreshed the Windows NSIS installer with a borderless dot-matrix branded UI, fixed Windows WebView2 zero-byte EOF asset reads, `https`/`app.wails.localhost` desktop origins, and duplicate updater release titles; decluttered the left sidebar, upgraded README dot-matrix brand and architecture diagrams, and restored the `ai.hoxi.remote` Android application ID and composer test stability in `mobile/`.

## [v0.7.9](docs/release-notes/v0.7.9.md) — 2026-11-29

- **Approval Noise Reduction, Awaiting-Reply State & Workspace Polish**: Reduced unnecessary Full Trust approval prompts while preserving hard safety floors, added an in-place sidebar quick-review popover, introduced multilingual awaiting-reply session confirmation, desktop layer reclamation, 24h idle transcript eviction, and configurable auto-archive; unified default model and reasoning-effort reuse on new sessions, decluttered default composer controls with frecency ghost completion, and prioritized default/recent models in pickers.
- **Orchestration Auto-Finalize, Fast Off-LAN Pairing & Mobile Sync**: Auto-merged and finalized parent sessions on convoy completion while cleaning up merged subtask worktrees (preserving transcripts), added sliding-window scheduling and scannable subtask titles; accelerated off-LAN QR pairing with relay readiness indicators and HTTP/2 ALPN / failover fixes; synced the open-source mobile controller with floating approval overlays, awaiting-reply sync, Git branch sheets, reasoning effort tiers, and reviewed-ref merge binding.
- **Native Engine, Patch Permissions & Cross-Platform Hardening**: Hardened native patch file validation and permission gates, background bash promotion, relay stream disconnect recovery, desktop input target binding, local MCP authorization header preservation, Windows updater publisher verification and notification navigation, regional build configuration, and OSS hygiene gates.

## [v0.7.8](docs/release-notes/v0.7.8.md) — 2026-11-27

- **Native Prompt Cache Preservation & Telemetry**: Eliminated native GPT prompt-cache misses and false modality triggers, rebuilt diverged Gemini caches with hardened host proxy and retention matching, trimmed native coding context, surfaced omitted-zero cache drops and partial cache telemetry in the UI, and updated agent evals to report measured cache usage against original test suites.
- **Collaborative Operations, Approval Isolation & Cross-Surface Deep Links**: Added generic OP session tool guards, state protection, and UI hooks with tab authorization and remote image-editor collaboration; isolated pending approval queues across surfaces and added cross-surface deep links with automatic pending scope re-resolution after session index updates.
- **Native Downloads, Share Cards & Path Guard Hardening**: Handled macOS `WKWebView` downloads via the native save panel with atomic staging before rename, unified native file save feedback with reveal support, structured quoted content in share cards with batched multi-page PNG saves and partial-save reporting, stripped quoted context XML from previews/search, and hardened session path-scope guards.

## [v0.7.7](docs/release-notes/v0.7.7.md) — 2026-11-26

- **One-Click CLI Onboarding & Runtime Discovery**: Added one-click free OpenCode setup, WorkBuddy CLI discovery, and Qoder authentication detection, and moved media routing directives onto per-turn delivery instead of the system prompt.
- **Scoped Collaboration Portals & Origin-Locked Live Preview**: Enforced read-only and writable path boundaries for QA and external collaboration sessions, shipped origin-locked headless live preview with directory browsing, cold-start navigation recovery, popup blocking, and resize resilience; denoised portal cards and collaborator prompts with sanitized file diff counts, portal-safe Markdown charts/rich cards, desktop-to-portal QA session sync, and relay device-ID / affinity isolation.
- **Approval Ergonomics, Security Hardening & Open-Core Workflow**: Eliminated approval prompts for verified read-only heredocs while blocking nested rule-file creation, heredoc suffix bypasses, portal card source/secret leaks, and cross-device scope gaps; fixed non-git session path checks, edit tool error rendering, and external collab plan hangs/ghost resumes, and adopted the upstream-first open-core workflow with CI hygiene gates.

## [v0.7.6](docs/release-notes/v0.7.6.md) — 2026-11-26

- **Native Agent Context Budget, Cache Reuse & Token Efficiency**: Anchored context budgets to provider-reported usage with warm-cache compaction reuse, preserved OpenAI/Codex prompt cache keys through proxies, fixed UTF-8 compaction overestimation and oversized-segment re-summarization, hardened streaming disconnects/HTTP2 keepalive/timeout bash promotion and cross-model history, trimmed unnecessary token overhead across MCP discovery, rules, project memory, subtasks, and helper LLM calls, and surfaced truncated hit counts and diagnostic scopes in `codeindex`.
- **Remote Collaboration Portal, `hoxi.ui/v1` Rich Views & Sharing**: Added generic public portal and relay extension hooks, remote co-development portal, floating composers, short-code relay routing, universal host interop bus, and cross-site OAuth 2.1 one-click authorization; shipped `hoxi.ui/v1` chat rich views, auto media gallery, inline local video transport, local session share image export with the dot-matrix Hoxi brand mark, conversation attachment context menu and clipboard copy, streamlined desktop sign-in with real cancel, and busy-composer toolbar overflow fixes.
- **Security Hardening & DevPulse Accuracy**: Enforced desktop token auth, blocked spoofed Wails headers on intake, aggregated IPv6 `/64` rate limits, added relay proxy warnings, hardened Seatbelt sandboxing and repo MCP env isolation, bounded tunnel streams to 24MiB while rejecting headerless E2EE bodies, and fixed deterministic daily code +/- counting in DevPulse and revert persistence.

## [v0.7.5](docs/release-notes/v0.7.5.md) — 2026-11-24

- **Usage History Performance & Daily Token Accounting Accuracy**: Persisted lightweight per-session usage summaries (`turns.usage.json`), added response/Git-history caching, inflight coalescing, cancellation, parallel worktree Git scans, and instant disk-cached pricing reads to eliminate Usage History slowness and UI jank; fixed token double-counting in Codex (`cached_input_tokens`/`reasoning_output_tokens`), Gemini CLI (`cached`/`thoughts` and multi-model mixed schemas), and Antigravity (`thinking_tokens` across parent and subagents), excluded imported handoff history turns from Daily Pulse, Usage History, and Request Log while retaining post-import Hoxi turns, and upgraded frontend live delta merging across top-level sessions.
- **Unified Model Capabilities, Media Slots & Image Proxy**: Unified model capability schemas and media business slots, added async image-edit task support and an image-translation proxy with protocol-relative URL normalization and header forwarding, preserved `mediaModels` on custom/OAuth provider saves, routed non-chat model probes via `/models`, and tightened bare-baseURL/SSRF safeguards.
- **Display Layer, `hoxi-context v1` & Mobile Polish**: Upgraded timeline and inspector rendering with unit-aware interactive charts, live preview canvas, rich code/file inspection, `JsonTreeView` expand-all, and SVG isolation/Escape hardening; shipped `hoxi-context v1` structured reference chips and collapsible quote cards across desktop and mobile, allowed declared desktop iframe bridges on cross-site WebView navigation, fixed mobile follow-up prompt queueing on completed sessions, and published `Hoxi-Remote-0.7.5-android.apk` (`ai.hoxi.remote`).

## [v0.7.4](docs/release-notes/v0.7.4.md) — 2026-11-23

- **Orchestrator + Executor Dual-Model Mode**: Added dual-model orchestration on the native Go engine pairing a planner/reviewer Orchestrator with a dedicated Executor model, sticky Executor threads, factual execution receipts, fail-closed routing, revert cleanup, and dedicated model selector UI.
- **Workspace-Scoped Scheduled Tasks & `hoxi_schedule`**: Added a local-only scheduler (`internal/scheduler`) supporting cron/interval triggers, timezones, next-run previews, bounded run history, auto-pause on consecutive failures, race-safe concurrent updates, CLI `hoxi schedule`, desktop management modal, and desktop-gated `hoxi_schedule` tool (strictly rejected on remote tunnels).
- **Multi-Mirror Resumable Updater & System Proxy**: Added `cdn.hoxi.dev` and GitHub Releases failover with HTTP Range resume, Content-Range offset validation, slow/stalled mirror failover, same-filename checksum isolation, OS system proxy detection, and download-source controls in settings and update modals.
- **Trusted Explicit Denylist & Interactive Approval Floor Alignment**: Switched `trusted` mode to a low-friction explicit high-risk denylist backed by dynamic execution parsing (`trusted_dynamic.go`) while sharing explicit high-risk gates across `smart`, `auto`, and `trusted` modes; synchronized Go and JS credential path floors (`.claude.json`, `.config/gh`, `.config/gcloud`, `Library/Keychains`, browser credential stores), added single-host SSH grants and scoped subdir-glob loop support, and rebuilt `browser_plugin.mjs`.
- **Desktop Browser, Computer Control, Performance & Hardening**: Switched desktop Chrome window mode to an explicit loopback debugging port (avoiding unsupported-flag banners while keeping `navigator.webdriver` false), made store browser open/navigation resilient, eliminated cross-project Recent Tasks UI jank and PR request storms, hardened macOS AX/occlusion and `/goal` workflows, added native agent eval suite, JS/JSON diagnostics, `outcome_unknown` recovery UI, `PaneErrorBoundary`, `maskDataUrl` inpainting, and SSRF/proxy/hook security guards; published `Hoxi-Remote-0.7.4-android.apk` (`ai.hoxi.remote`).

## [v0.7.3](docs/release-notes/v0.7.3.md) — 2026-11-22

- **Shell Approval Noise Reduction, Reason Banner & Inline-Script Grants**: Added Go/JS approval policy support for fail-fast `set` options, quoted `mktemp` + `trap` cleanup idioms, safe value-class substitutions (`gofmt -l`, `realpath`, checksums), non-arithmetic `[[ ... ]]`, read-only piped `xargs`, and literal path brace lists with rebuilt `browser_plugin.mjs` and expanded bypass-denial fixtures; added a sanitized trigger reason banner to `ApprovalGateCard` (`approval-reason.js`); added desktop-only, session-memory, revocable inline-script class grants under strict lexical/capability hard floors.
- **Remote App Overview, Scoped Session Creation & Mobile File Workflows**: Added `GET /api/hoxi/work/apps-overview`, enriched `GET /api/hoxi/work/app-sessions/{appId}` with launchpad metadata, pending approval counts, and sanitized read-only `hasAccountBinding`/`activeAccountLabel` display labels, and added `POST /api/hoxi/work/app-sessions/{appId}` with strict JSON allowlisting, singleflight `clientRequestId` idempotency, and bind-failure rollback; upgraded mobile clients with native document attachments, workspace binary file viewing/system share export, and published `Hoxi-Remote-0.7.3-android.apk` (`ai.hoxi.remote`).
- **Release Pipeline Hardening**: Added target repository tag pre-checks and hardened cross-platform desktop release workflows and open-source mirror release isolation.

## [v0.7.2](docs/release-notes/v0.7.2.md) — 2026-11-22

- **Windows Frameless Top Bar & Native Window Controls**: Integrated a frameless Windows title bar with native-style minimize/maximize/close controls, header double-click maximize hit-testing, active canvas background sync, and z-index layering above onboarding overlays.
- **Windows Updater, CLI Shims, Shell & Path Hardening**: Ordered `Hoxi.exe` replacement before sidecars with strict `ErrorActionPreference=Stop` retry cleanup; unwrapped standard `npm`/`pnpm`/`yarn` `.cmd`/`.bat` and extensionless Node shebang shims directly to `node.exe` so `cmd.exe` never mangles JSON/TOML quotes; extracted shared `subproc.ResolveWindowsBash` preferring Git Bash over WSL stubs with case-insensitive askpass/mixed-case env handling; fixed Explorer `/select` for paths with spaces and drive roots, normalized Windows paths, and prevented spurious native sessions.
- **Cross-Platform Path Normalization & Approval Policy Parity**: Added shared `stripRootPrefix` for Windows backslash/drive-casing normalization across Inspector, ToolCard, ShellSummary, Diffs, and CommandPalette; aligned Go and JS shell approval policy (`policy-paths.js`) on Windows drive paths, temp directories, sensitive system paths, and variable-width Unicode case-folding with shared parity fixtures and rebuilt `browser_plugin.mjs`.
- **Cross-Platform Build & Release Pipeline**: Hardened Windows `amd64`/`arm64` cross-arch binary verification in `build-windows.ps1`, resolved `gofmt` and frontend layering checks, and published `Hoxi-Remote-0.7.2-android.apk` (`ai.hoxi.remote`).

## [v0.7.1](docs/release-notes/v0.7.1.md) — 2026-11-22

- **Native Agent Engine & Orchestration**: Added built-in `web_search`, proactive context-window compaction, history-aware subdirectory rule deduplication, refined step loop guards and graceful finalization, session-scoped Fast Mode across native and CLI runtimes, PageRank RepoMap indexing, foreground bash promotion on Steer, dynamic per-session MCP injection, read-only turn inspection, long-line read/grep guards, and isolated subagent cache keys.
- **Multimodal Media Workflows & Inline Previews**: Added `hoxi_video` video generation, `hoxi_speech` TTS, native/local capability self-checks, media role defaults with inline setup cards, unified loopback workspace media staging with video playback modal previews, <=20MB native video inlining, automatic staged audio ASR, inline generated media & local SVG previews, inline Mermaid diagrams, on-demand document/HTML preview overlays, and SSRF + binary MIME hardening for remote media fetches.
- **Cross-App Protocol, 6-Digit Pairing & Task Workflows**: Implemented `hoxi-app/v1` loopback discovery, PKCE grants, host MCP exposure, and desktop approval UI; added zero-knowledge 6-digit one-time pairing codes with countdown/cancel and standalone `cmd/hoxi-pairing-relay`; shipped the scoped QA task intake portal with Markdown and sanitized live progress; added dismiss/undo controls to Task Overview, a dedicated Recent Tasks sidebar tab, and a sensitive-directory-guarded native directory picker API.
- **Brand Icons, CLI Installers & Runtime Hardening**: Unified desktop, web, status bar, and mobile apps on the crisp dot-matrix H mark (10x11 / 7x8 without moire), upgraded lossless companion art, fixed dark terminal backgrounds under wallpaper mode, added cross-platform CLI install scripts with managed-update detection and auto-upgrading symlinks, enforced 4-tier Go DAG / transport / plugin `contractcheck` gates, hardened OAuth refresh rotation, system proxy inheritance, Codex model catalogs, and Antigravity hook self-healing, and published `Hoxi-Remote-0.7.1-android.apk` (`ai.hoxi.remote`).

## [v0.7.0](docs/release-notes/v0.7.0.md) — 2026-11-18

- **Go Native Agent Engine**: Default in-process Go native execution engine and pure-Go SQLite store without external sidecar processes; built-in `build`/`plan`/`ask`/`debug` modes, `general`/`explore`/`scout` subagents, heterogeneous subagent model routing with economy auto-selection, custom Markdown/JSON agents and slash commands, in-turn `plan_consent` Plan-to-Build promotion, reactive context-overflow compaction, revision-checked file edit leases, background bash streaming, `.gitignore` doublestar search, multi-language post-edit diagnostics (Go, TypeScript, Vue, offline Rust, PHP, Dart), and Stdio MCP startup budgets with circuit breaking.
- **Native Project Config & Policy Modularity**: Shared repository-root `hoxi.json` execution configuration isolated from local `.hoxi/models.json` credentials (read-only overlay without relaxing host approval), unified `.hoxi/` skill/command/agent roots, retired root `.opencode/`, and modularized `internal/runner` into 6 unidirectional subpackages with shared `shellpolicy` + `web/src/policy/` test suites.
- **Zero-Credential Data Profiles, Headless Host & X25519 E2EE**: Added `hoxi_data` zero-credential profiles for HTTP, read-only gated `sqlite`/`postgres`/`mysql`, and allowlisted `ssh` with automatic secret redaction; added `hoxi host` headless daemon pairing, health probes, and streaming reverse proxy; shipped `hoxi-e2ee-v1` (`v1-sse`) directional AES-256-GCM encryption, 1-RTT X25519 ECDH key exchange, monotonic `seq` SSE replay, and a durable 3-state request admission ledger.
- **Desktop Personalization & UX**: Added ACG color palettes, adaptive optical frosted-glass wallpaper engine, 2x lossless companion standees over vector SVG backdrops, screen work-area adaptive initial window geometry, denoised `AssistantErrorCard` and account menu, and lower Wails dev/idle CPU and memory overhead.
- **Security, Runtime Hardening & Open-Source Mobile**: Blocked `~/.codex/`, `~/.local/share/opencode/`, and private key/certificate reads (`*.pem`/`*.key`/`*.p12`/`*.pfx`), made `hoxi -p` EOF fail-closed, hardened native on-demand Seatbelt tickets and symlink guards, defaulted telemetry off in source builds with silent offline mode, preserved thinking signatures on unified proxies, fixed Antigravity 2.0 subagent routing and daemon-free SQLite session deletion tombstones, and published the open-source Flutter mobile controller (`mobile/`) with signed `Hoxi-Remote-0.7.0-android.apk` (`ai.hoxi.remote`) alongside the full `Hoxi` mobile app (`ai.hoxi.app`).

## [v0.6.19](docs/release-notes/v0.6.19.md) — 2026-11-17

- **Native Engine & Lean Packaging**: Ship the in-process Go native execution engine by default and omit bundled OpenCode sidecars across macOS, Windows, and Linux installers (over 70% smaller desktop bundle; ~52 MB unpacked / ~16 MB compressed on macOS), treating OpenCode as an optional external CLI alongside Claude Code and Codex.
- **Models & Routing**: Align 2026 frontier model params, modalities and context limits; preserve runtime reasoning tiers; require explicit evidence for free models; multimodal pool routing, auto-ASR fallback, persistent vectors and multi-protocol relay; Gemini and `/v1/responses` parity.
- **Approval**: Reduce read-only false positives (bounded numeric loops, quoted directories, composite heredoc chains, test filters, value lookups); keep OpenCode always-allow in Hoxi with per-file session grants; tighten command-sandbox sessions to the on-demand profile.
- **Browser & Runtime**: Configurable Chrome idle auto-close (30m default), graceful close and SingletonLock guards; rotate poisoned OpenCode sessions and preserve failed turn errors; support standalone `antigravity-cli` and surface local CLI subscription quota.
- **Performance**: Lossless startup, memory and GPU compositing optimizations; indexed history and batched stream persistence; faster project switching and worktree polling; offloaded transcript search/highlighting.

## [v0.6.18](docs/release-notes/v0.6.18.md) — 2026-11-10

- **Sandbox Hardening**: Deny every loopback TCP/UDP port already listening when an on-demand profile is written (refusing to confine when the snapshot fails), allow outbound Unix sockets only under the workspace, and deny other agents' sign-in tokens and IDE credential locks.
- **Cross-Restart Resume**: Persist in-flight turns and idempotent `prompt_async`/approval receipts, drain the current tool step before a graceful restart, resume OpenCode turns with a byte-stable system prompt and native CLIs by `ExternalID`, and resume convoy DAGs without double-merging.
- **Approval & Sandbox Fallback**: Fall back to an on-demand Seatbelt sandbox for opaque commands in auto mode; match literal approval rules without regex so thousands of always-allow rules stay fast.
- **Attachments & Docs**: Native `.xls` parsing, inline spreadsheet cell editing, PDF/spreadsheet previews, lossless xlsx/csv edits, a `hoxi doc` CLI and clickable timeline previews.
- **Runtime & Provider**: Resume split-brain Antigravity conversations, repair torn JSONL tails, keep the OpenCode system prompt byte-stable across steer/handoff, route official models by category, list Google/Anthropic models and align reasoning-effort variants.
- **Tunnel, Skills & Perf**: Auto-register the default relay with token auth; expose skills by fit and slim the per-request context; confirm desktop access to sensitive credential files; move busy spinners to the WebKit compositor and release the chime's audio device.

## [v0.6.17](docs/release-notes/v0.6.17.md) — 2026-11-06

- **Steer & Approval**: Enable in-run steering for Antigravity with a rebuilt record after the steer abort; keep `always` grants the gate actually honors and refuse unattended before allowing; gate Claude Monitor as a command and fix trusted-mode misjudgments.
- **Official Models**: Route official account models by category and carry category, modality and default flags through the platform API.
- **Timeline & Stability**: Remove the follow-up send layout/scroll flash and the macOS transcript blink; simplify the thought header; backfill Antigravity reasoning; preserve the latest assistant turn and Path edits on handoff fallback; fix prompt dispatch, AGY thinking, stall watchdog, Windows UTF-8 and Git NUL path edge cases.

## [v0.6.16](docs/release-notes/v0.6.16.md) — 2026-11-05

- **Dev Pulse**: Count commits on every local branch for a project root while a worktree stays scoped to its own branch; key file sets and the cache by repo root; dedupe uncommitted files and skip Hoxi snapshot commits on every target.
- **Antigravity & Terminal**: Clear a stale result error once a later step completes the final response, live and on transcript hydration; repair CP936/Latin-1 mojibake in Windows terminal records.
- **Views**: Surface provider health and telemetry in the usage and pulse views; stop the layout flash when sending a follow-up after a completed task.
- **Structure**: Extract daily and history aggregation into `internal/devpulse` so both share one git-target and caching model.

## [v0.6.15](docs/release-notes/v0.6.15.md) — 2026-11-05

- **Approval**: Remove the AI review pass so risky commands prompt for manual confirmation immediately instead of blocking on a synchronous model call.
- **Dev Pulse & Usage**: Resolve pulse directories from the session worktree plus project root, count today's uncommitted tracked and untracked changes, bucket by committer date, dedupe and skip snapshot commits; narrow the ignore rule to `build/bin/`.
- **Hot Paths & Updater**: Force the session-message-part index join order with time bounds, cache global daily usage, and stop re-cloning session records; add a Windows busy-update confirmation, widen the status probe timeout, and clear stale subagent busy state.

## [v0.6.14](docs/release-notes/v0.6.14.md) — 2026-11-05

- **Theme & Sidebar**: Align light surface, border and elevation tokens with the default blue palette; use lucide folder icons, selected-surface active rows, accent user-turn cards and a quiet completed badge.
- **Timeline**: Stop yanking the viewport back to an older activity group after sending while the transcript follows the live tail; restore the floating changed-files pill in the composer shelf while busy; add a send-scroll-anchor browser regression.
- **Runtime & Storage**: Decode CP936/GB18030 to fix garbled Windows terminal output; wait for OpenCode turn teardown in `CloseAll` and cancel process scans on forget; tighten session cleanup, atomic persistence and store boundaries.

## [v0.6.13](docs/release-notes/v0.6.13.md) — 2026-11-05

- **Turn Retry Bounds**: Abort engine retry events beyond 15s, 3 attempts or a permanent/quota fault, stamp the error on the last assistant message, and stop auto-retrying long quota resets; keep `Retry-After` inside the retry ceiling.
- **Computer & Pairing**: Tighten computer-control grants per session and app with inspector state; harden the pairing poll lifecycle and surface progress in the settings menu.
- **Bundled Skills**: Seed built-in default skills automatically on startup with version-gated updates.

## [v0.6.12](docs/release-notes/v0.6.12.md) — 2026-11-04

- **Hotfix**: Fix the blank window on launch after upgrading to v0.6.11 — the workspace sidebar read `isLoaded` before initialization (TDZ) when persisted workspace state existed.
- **Tests**: Pin `core.autocrlf` off in the worktree merge fixture so it passes on Windows runners.

## [v0.6.11](docs/release-notes/v0.6.11.md) — 2026-11-04

- **Timeline**: Keep only the active execution group expanded and auto-collapse earlier completed groups; add entrance transitions for streamed steps and thinking indicators; de-noise Level-2 tool and thought rows; fold brief pre-tool narration into the activity group; compact non-document markdown; fix blank screens when scrolling up in long sessions by skipping zero-height folded turns and prefetching history.
- **Runtime & Storage**: Gate same-model retry on the auto pool so non-auto sessions stop silently re-sending; recover stale `index.lock`; deep-copy and atomically persist provider telemetry; invalidate relay-key cache on file change; preserve custom `.env`, guard `.git/info/exclude`, include untracked binaries in diffs, and clean discovered repo caches.
- **Safety & Cleanup**: Guard local file open against symlink swap, skip body buffering for runner-owned routes, reject oversized archives, and clear subagent links, diff revisions and deleted-session timers in the store.

## [v0.6.10](docs/release-notes/v0.6.10.md) — 2026-11-04

- **Updater**: Align cross-architecture update URLs to the running host arch for Darwin DMG and Windows ZIP; resolve the checksum from the sibling `checksums.txt` by filename; keep polling native install progress after the install API returns; report a failed user-initiated install instead of ending silently; reuse a pending install reply on a repeated click.
- **Gate, Skills & Release**: Block updates while a permission approval is pending as well as while a session runs; honor the service `baseURL` and default `hoxi.ai` catalog host in `marketplaceHostAllowed` when `HOXI_SERVER_URL` is overridden; publish per-DMG `.sha256` files with each release.

## [v0.6.9](docs/release-notes/v0.6.9.md) — 2026-11-02

- **Approval**: Stop treating `$"` / `$'` inside double quotes as ANSI-C or locale quoting; allow safe `python3 -m` pipelines while blocking REPL, code-exec and publish modules; mask data arguments after benign literal prefixes; avoid duplicate pending-approval broadcasts when AI review falls back to manual confirmation.
- **Window & Dev Server**: Fall back to embedded assets when `assetdir` lacks `index.html`; bypass the system proxy for loopback hosts; restore original Host/URL and response headers after a failed Vite proxy; accept the macOS WKWebView Host in the Vite dev server and allow repo-root assets.

## [v0.6.8](docs/release-notes/v0.6.8.md) — 2026-11-02

- **Fault Classification & Failover**: Classify stream EOF and network interruptions as retryable faults so automatic failover retries transient errors instead of failing the turn; align candidate health and failover on one shared fault structure.
- **Timeline & Approval**: Remove streaming markdown stalls and hidden context rescans; animate step groups and thoughts on first expand; tighten static approval gates and isolate browser profile directories; guard runaway duplicate tool loops and dedupe shell command headers.
- **Engineering Gates**: Enforce Wails host isolation, gateway/CLI layering and gofmt checks in CI; keep Windows version metadata and the root CHANGELOG in sync with release notes.

## [v0.6.7](docs/release-notes/v0.6.7.md) — 2026-11-02

- **Approval Gate**: Treat read-only `manage_task` / `manage_subagents` (`status`, `list`) and wait tools (`wait`, `wait_5_seconds`) as read-only without triggering confirmation or doom-loop false positives; parse quoted `Action` fields accurately and allow "Always allow" on doom-loop cards.
- **Session & Timeline**: Scope message jump and deep-link navigation strictly to the originating session and directory; fetch full live transcript snapshots before session export; preserve transition animations on sandbox merge card collapse; guard smart commit message drafts against stale responses; auto-expand subagent drawers by default.

## [v0.6.6](docs/release-notes/v0.6.6.md) — 2026-11-01

- **Updater & Timeline**: Display live download and installation progress for in-app updates; eliminate timeline jump when assistant replies replace the thinking indicator; synchronize pending question cards across workspaces.
- **Runtime & Approval**: Ignore stale Antigravity trajectory errors on session resume; mask literal data inside subshells and `bash -c` before destructive command checks; raise open-file limits (`RLIMIT_NOFILE`) and skip oversized home/system roots in code indexing.

## [v0.6.5](docs/release-notes/v0.6.5.md) — 2026-11-01

- **Subagent Grouping & Turn Retry**: Group non-archived subagent and convoy sessions under their root parent session in the sidebar; automatically retry native CLI turns on transient network/timeout/5xx/429 errors.
- **Approval & AI Review**: Expand safe read-only loop and constant substitution rules; allow inline interpreter scripts via AI review with automatic fallback when the configured review model is unavailable; clean up stale pending approvals/questions at turn end.

## [v0.6.4](docs/release-notes/v0.6.4.md) — 2026-10-31

- **Single-Instance & Windows Hygiene**: Hand off repeat launches to the running desktop instance before starting any daemon; route `hoxi://` deep links to the desktop app on Windows and tie `opencode.exe` to a kill-on-close Job Object.
- **Quota Failover & History Paging**: Classify HTTP 402 and insufficient-balance errors as quota exhaustion with automatic candidate failover; page long session histories (`limit` / `before`) while preserving reading position.

## [v0.6.3](docs/release-notes/v0.6.3.md) — 2026-10-30

- **Windows ARM64 Release Gate**: Verify cross-compiled `windows/arm64` binaries via embedded Go build metadata (`go version -m`) and PE machine headers when running on x64 CI hosts.

## [v0.6.2](docs/release-notes/v0.6.2.md) — 2026-10-30

- **Windows on ARM & Official Channel**: Ship native `windows/arm64` NSIS installers and portable archives alongside `windows/amd64`; auto-heal official provider configurations after provider ID migration; require native per-session confirmation for computer control.

## [v0.6.1](docs/release-notes/v0.6.1.md) — 2026-10-30

- **Intel macOS Release Verification**: Validate `darwin-amd64` DMGs via Mach-O slice, Developer ID signature, `Info.plist` metadata, and pinned `opencode.lock` SHA-256 checksums without cold-starting the x86_64 sidecar under Rosetta in CI.

## [v0.6.0](docs/release-notes/v0.6.0.md) — 2026-10-30

- **Intel macOS & Session-Owned Process Control**: Ship notarized `darwin-amd64` DMGs alongside `darwin-arm64`; auto-approve `kill` / `pkill` when every target belongs to process groups spawned by the requesting session; introduce paginated session history loading.

## Earlier Releases

- **[v0.5.6](docs/release-notes/v0.5.6.md)** · **[v0.5.5](docs/release-notes/v0.5.5.md)** · **[v0.5.4](docs/release-notes/v0.5.4.md)** · **[v0.5.3](docs/release-notes/v0.5.3.md)** · **[v0.5.2](docs/release-notes/v0.5.2.md)** · **[v0.5.1](docs/release-notes/v0.5.1.md)** · **[v0.5.0](docs/release-notes/v0.5.0.md)**
- **[v0.4.4](docs/release-notes/v0.4.4.md)** · **[v0.4.3](docs/release-notes/v0.4.3.md)** · **[v0.4.2](docs/release-notes/v0.4.2.md)** · **[v0.4.1](docs/release-notes/v0.4.1.md)** · **[v0.4.0](docs/release-notes/v0.4.0.md)**
- **[v0.3.3](docs/release-notes/v0.3.3.md)** · **[v0.3.2](docs/release-notes/v0.3.2.md)** · **[v0.3.1](docs/release-notes/v0.3.1.md)** · **[v0.3.0](docs/release-notes/v0.3.0.md)**
- **[v0.2.12](docs/release-notes/v0.2.12.md)** · **[v0.2.11](docs/release-notes/v0.2.11.md)** · **[v0.2.10](docs/release-notes/v0.2.10.md)** · **[v0.2.9](docs/release-notes/v0.2.9.md)** · **[v0.2.8](docs/release-notes/v0.2.8.md)** · **[v0.2.7](docs/release-notes/v0.2.7.md)** · **[v0.2.6](docs/release-notes/v0.2.6.md)**
