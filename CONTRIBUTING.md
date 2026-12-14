# Contributing to Hoxi

Thanks for helping improve Hoxi. This guide covers the local workflow and the
rules CI enforces; the architectural rationale lives in
[DEVELOPMENT.md](DEVELOPMENT.md) and [AGENTS.md](AGENTS.md).

## License of contributions

Hoxi is licensed under Apache-2.0 (see [LICENSE](LICENSE)). By submitting a pull
request you agree that your contribution is licensed under the same terms and
that you have the right to submit it. There is currently no separate CLA; do not
contribute code you cannot license this way.

## Prerequisites

- macOS, Windows or Linux with the [Wails system dependencies](https://wails.io/docs/gettingstarted/installation/)
- Go 1.25+
- Node.js 22 with npm and Python 3.10+ for repository checks
- Wails CLI v2.13.0 for desktop development
- The [Go Agent SDK](https://github.com/hoxiai/hoxi-agent) is pinned in [go.mod](go.mod).
  Optionally install `claude`, `codex`, `opencode`, `agy`, `gemini`, `qoder`
  or `codebuddy` on `PATH` when testing external CLI runtime adapters

```bash
npm --prefix web ci
npm --prefix web run build   # the root Go package embeds web/dist
wails dev                    # desktop app with hot reload
go run ./cmd/hoxi --no-desktop   # headless gateway
./build-desktop.sh           # production .app
```

## Required checks

Pull requests target `hoxiai/hoxi` `main` directly. From a clean checkout with dependencies installed:

```bash
python3 scripts/test_oss_hygiene.py
python3 scripts/check-oss-hygiene.py
npm --prefix web run lint
npm --prefix web test
npm --prefix web run build
python3 scripts/check-oss-hygiene.py --standalone
go run ./tools/contractcheck
go vet ./... && go test -race ./... && go build ./...
node --test scripts/release.test.mjs scripts/install.test.mjs
```

`--standalone` checks the actual production web bundle, the desktop and CLI dependency
graphs with `GOWORK=off -tags oss`, and required gateway tests with extensions absent.
Use a clean checkout: a Go build tag cannot remove extensions from already built web assets.
Do not add local replacements to `go.mod`, link a sibling into the repository or rely
on a private registry. Review any new first-party module explicitly before allowing it.

`npm --prefix web run lint` also runs `check:i18n` and `check:lines`. The latter
enforces the 800-line source limit and the frontend layering boundaries.

## Scope of new work

**Would a developer using only this repository and their own model still be able to run, review and approve a coding task?** Preserve that workflow and its security guarantees without sign-in or extensions. This is a product boundary, not a restriction on commercial use under [Apache-2.0](LICENSE).

- **Upstream:** local coding, BYOK, CLI handoff, parallel worktrees, reviews, approvals, sandboxing, protocol security and maintenance of existing functionality. Remote changes need desktop allow/deny tests.
- **Extensions:** new hosted catalogs, membership benefits, team workflows, managed automation and content production. Only generic hooks and safety enforcement belong upstream. Test with the extension absent: no background probes, business data access, broken controls or fallback to the CLI proxy. An extension must not authorize itself.
- **Separate distribution:** the current mobile client, publishing orchestration and internal evaluation suites. The desktop pairing protocol remains public; the [archived controller](https://github.com/hoxiai/hoxi/tree/v0.7.16/mobile) is no longer built here.

## Engineering rules

- **Native-first & external CLI zero-fork**: Hoxi embeds `github.com/hoxiai/hoxi-agent/agent`
  through [the gateway bridge](internal/gateway/native_agent.go) (`runtime: "native"`), and drives
  external CLIs through `internal/runner` without forking upstream tools. Store
  project state and defaults under `.hoxi/` and `~/.hoxi/`; never create
  `.opencode/` in user repositories.
- **Layering**: `components/ -> store/ -> services/` in the frontend;
  `app/cli -> gateway -> domain packages -> foundation packages` in Go. Domain
  packages must not import `internal/gateway`, `internal/app` or `internal/cli`.
- **One domain per file**: put new code in the package that owns the domain, not
  in a catch-all `types.go` or `helpers.go`. Source files stay under 800 lines.
- **Gateway planes**: session operations go through `/api/hoxi/sessions`, events
  through `/api/hoxi/event`, approvals through `/api/hoxi/permission`, and host
  services through `/api/hoxi/{pty,agents,commands,lsp,file,provider}`. Requests
  tied to a session or sandbox must carry `?directory=<worktree-path>`.
- **Safety**: destructive commands must stay behind the approval gate. Never add
  an auto-approve path for `rm`, `sudo`, `chmod`, `chown`, `diskutil`, `mkfs`,
  `git push --force` or `git reset --hard`.
- **Network egress**: prompts, code, diffs and session content may only go to the
  destinations the user configured. Auxiliary calls must not include them.
- **i18n**: user-visible text goes through `t("domain.key")`; update both
  `en-US` and `zh-CN` modules with identical keys and placeholders. Chinese
  entries do not end with `。`.
- **SolidJS**: never destructure props or store state; clean up listeners,
  observers and timers in `onCleanup`; guard cross-session async reads against
  stale responses.
- **Telemetry**: any new network egress must respect the opt-out documented in
  [docs/telemetry.md](docs/telemetry.md) and must not carry user content.

## Tests

- Go: table-driven tests next to the package, under 800 lines per file.
- Frontend: Node-based tests in `web/src/__tests__/`. Register new files in
  `web/scripts/run-tests.ts`; they do not run automatically otherwise.
- Prefer a regression test that fails before the fix.

## Commits and pull requests

- Keep commits focused and write an imperative subject, for example
  `fix: scope worktree diffs to the active session`.
- Every commit developed with Hoxi must end with:

  ```text
  Co-authored-by: Hoxi <code@hoxi.ai>
  ```

- Describe the problem, the approach and the verification commands you ran.
- Link related issues, and call out user-visible or security-sensitive changes.
- Do not include secrets, tokens, personal paths or generated build artifacts.

## Reporting security issues

Do not use a public issue. Follow [SECURITY.md](SECURITY.md).
