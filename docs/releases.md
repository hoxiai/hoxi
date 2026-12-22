# Desktop release verification

Release versions use complete numeric `major.minor.patch` values. The build script
defaults to `wails.json` and accepts `--version` to override the version for a
candidate without editing the project configuration.

## Local candidate

```sh
./build-desktop.sh --release-only --no-install --dmg --identity - --version 0.2.1
```

`build-desktop.sh` accepts `--arch arm64|amd64` (default: the host architecture) and
builds the matching `darwin/<arch>` slice with the built-in Go Native Agent Engine
and embedded pure-Go SQLite (`internal/sqlitecli`)—omitting external `opencode`
sidecar bundling by default (`HOXI_BUNDLE_OPENCODE=0`, optional opt-in via
`HOXI_BUNDLE_OPENCODE=1`). Passing `--pkg` (with `--installer-identity` /
`HOXI_INSTALLER_IDENTITY` when notarizing) additionally builds a single universal
macOS `.pkg` (`scripts/package-pkg.sh`) that reads optional preset app tags
(`__app-<id>[__tab-<tab>]__`) from the installer filename at install time without
re-signing per app. Release verification is arch-aware: it asserts the
requested Mach-O slice (arm64 or x86_64) on the app, any optional sidecar, and any
Sparkle framework.

The runtime `--version`, bootstrap API, update requests, settings page, and both
bundle version fields use the embedded build version. The declared minimum macOS
is at least 13.0 and is raised if the main executable (or optional bundled sidecar)
requires a newer version. This release path verifies both arm64 and amd64 artifacts.

For Windows builds (`scripts/build-windows.ps1`),
the release pipeline builds `windows/amd64` and `windows/arm64`
with the built-in Go Native Agent Engine and embedded pure-Go SQLite
(`internal/sqlitecli`) without requiring external `opencode.exe` or `sqlite3.exe`
sidecars by default, and packages both the NSIS installer
(`Hoxi-<version>-windows-<arch>-setup.exe`) and the portable self-update archive
(`Hoxi-<version>-windows-<arch>.zip`) along with SHA-256 checksums.

To produce Authenticode-signed Windows releases, provision the Windows
code-signing key through the release signer, configure `signtool.exe` on PATH
and set `HOXI_WINDOWS_SIGN_THUMBPRINT` to its certificate thumbprint in the
current user's certificate store. The Wails Windows post-build hook signs
`Hoxi.exe` **before** NSIS embeds it. The build script signs a bundled sidecar,
if present, and the final setup executable before checksums are made. An unset
thumbprint produces unsigned Windows builds, which still support in-app `.zip`
self-updates via HTTPS + SHA-256 + PE architecture + `--version` verification
while unsigned; once a user installs or updates onto a signed release, Hoxi
enforces matching Windows-trusted Authenticode publisher keys on all subsequent
updates (and signing-key rotations require a manual install).

### Windows interactive acceptance

Use clean Windows 11 x64 and ARM64 desktops and the real signed candidates.
CI builds with the production frontend and runs native Go tests on both
architectures, but does not prove the interactive desktop path.

- Install with NSIS; validate the signer on both the installer and the
  installed executable. Run the prior signed build, update in app, and check
  that the new process has the expected version and restores task state.
  Verify unsigned and different-key packages are rejected before launch, and
  exercise a locked executable and a locked optional sidecar separately.
- Background a workspace with a pending approval or task completion. Click
  the notification from the banner and from Notification Center; it should
  focus the correct session without approving anything. Include an NSIS
  install path with spaces, then repeat with the app closed and a saved
  session. A portable copy without its own registered
  `hoxi://` handler must not send a session link to another installation.
- On an unlocked desktop, run the WebView2 download probe, complete the
  dialogs as directed by the test, and check cancellation and same-name
  behavior. Confirm the separate native Save As flow uses the Windows
  Downloads known folder, including when that folder is redirected.
  ```powershell
  $env:HOXI_WINDOWS_INTERACTIVE_TEST = '1'
  go test -tags desktop,production ./internal/app -run '^TestWindowsWebView2DownloadsInteractive$' -v -timeout 5m
  go test ./internal/computer -run '^TestWindowsInteractiveWindowInspection$' -v -timeout 2m
  ```
- Exercise non-elevated input and capture across mixed-DPI monitors, saving
  and terminal output under non-ASCII paths, and the native Agent with and
  without Git Bash installed. The interactive computer probe does not cover
  real Windows applications or mixed-DPI input by itself.

## Distribution boundary

This repository builds and tests desktop and CLI sources. Official signing, notarization, publishing and update-feed operations run separately against a tagged checkout. The public CI does not need release credentials. See [Auto-Updates](auto-updates.md) for signature and feed verification.

The last [Hoxi Remote snapshot](https://github.com/hoxiai/hoxi/tree/v0.7.16/mobile) remains available under Apache-2.0. Later desktop tags do not build or sign an Android APK.

## Multilingual release notes (English canonical)

Release notes live under `docs/release-notes/` with **English as the default canonical source**:

- `docs/release-notes/v<version>.md` — **Canonical English** (`locales.en`, also used for GitHub Releases and as the fallback when a requested locale is unavailable).
- `docs/release-notes/v<version>.zh.md` — Simplified Chinese (`locales.zh`).
- `docs/release-notes/v<version>.zh-HK.md` — Optional Traditional Chinese (`locales["zh-HK"]`, falls back to `zh` when omitted).
- `docs/release-notes/v<version>.ja.md` / `v<version>.ko.md` — Optional Japanese / Korean (`locales.ja` / `locales.ko`, fall back to `en` when omitted).

Keep release notes focused on version-specific highlights and fixes; omit repetitive generic auto-update boilerplate (e.g., v0.5.0+ in-app update / v0.4.4 manual install / running-task confirmation) unless a release introduces an actual breaking or migration requirement.

## Regression checks

```sh
node --test scripts/release.test.mjs
npm --prefix web run lint
npm --prefix web test
go test -race ./...
```
