# Desktop Auto-Updates (macOS & Windows)

## Client Behavior

The website JSON upgrade API (`/api/hoxi/upgrade?package=desktop&os=<macos|windows>&arch=<arm64|x64>&version=<ver>`, implemented in `internal/updater/checker.go`) supplies the in-app version badge, release notes, primary download URL, mirror map (`mirrors: {cn?, cdn?, global?}`), and expected SHA-256 digest across macOS and Windows.

- **macOS (`darwin-arm64` with Sparkle configured)**: The Update in App action opens Sparkle's localized native UI (`internal/updater/native_darwin.go`), which uses the configured official website appcast (`https://hoxi.ai/api/hoxi/appcast.xml`) for Ed25519-authenticated installation. When CDN mirroring (`HOXI_CDN_*`, e.g. `https://cdn.hoxi.dev/hoxi-desktop/v<version>/...`) is configured in CI, the published enclosure points to the official CDN while preserving the identical Ed25519 signature and byte length; users can also explicitly retry or switch download sources (`CDN` / `GitHub`), falling back to Hoxi's multi-mirror DMG self-updater when Sparkle is idle or failed. Automatic checks are enabled. Background downloads are disabled: Sparkle couples them to install-on-quit staging, which has no public veto for active agent tasks. Users confirm downloading and restarting in the native dialog.
- **macOS DMG self-updater fallback (`darwin-amd64` or bundles without Sparkle)**: On macOS release bundles without a usable Sparkle framework, Update in App uses the SHA-256 verified DMG self-updater (`internal/updater/native_darwin.go` + `internal/updater/download.go`), which honors OS system proxy settings (macOS `scutil` / Windows Internet Settings), downloads the `.dmg` with automatic multi-mirror failover (`cn` → `cdn` → `global`), slow-mirror switching, and HTTP `Range` resume, verifies its SHA-256 digest, mounts it read-only, validates the bundle signature and version, swaps `/Applications/Hoxi.app`, and relaunches.
- **Windows `.zip` self-updater (`windows-amd64` / `windows-arm64`)**: Update in App downloads the HTTPS `.zip` with the same mirror failover, resume and system-proxy transport, and verifies its SHA-256 digest against the release checksum. When the currently installed `Hoxi.exe` carries an embedded Authenticode signature, Hoxi enforces a Windows-trusted Authenticode signature with the same signing public key across the current executable and every staged executable (never downgrading a signed installation to unsigned; signing-key rotations require a manual install from the official signed installer). When the currently installed `Hoxi.exe` is unsigned (official releases built before a Windows code-signing certificate is provisioned), Hoxi allows in-app updates backed by HTTPS + SHA-256 + regular-file + PE architecture + `--version` verification; if a future update ships a signed `Hoxi.exe`, Hoxi verifies its Windows Authenticode trust and seamlessly transitions into signed-only verification for subsequent updates. Hoxi checks the staged PE architecture before running its `--version`, then launches the system PowerShell helper to replace binaries and relaunch. The helper retries file locks; multi-file rollback is not guaranteed.

For both the macOS DMG self-updater and the Windows `.zip` self-updater, `GET /api/hoxi/updater/native` returns `{available, progress?: {phase, downloadedBytes, totalBytes, error?}}` (`internal/updater/progress.go`, phases: `downloading` → `verifying` → `installing` → `restarting` / `error`) so the workspace displays download progress, verification, installation preparation, and restart separately. Downloads without a known size show bytes and an indeterminate progress bar. Failures remain visible in status, and a new install attempt clears the previous failure.

The workspace JSON check is not startup-only: it runs at launch, every 30 minutes,
and on window focus, visibility or network recovery. Automatic re-checks share a
10-minute minimum gap, never stack while one is in flight, and a failed background
check keeps the last known-good result instead of replacing it with an error. When
an unattended window discovers a new release it posts one native notification per
version (version number only, no session content); an attended window stays silent
and just shows the header badge.
Discovering, displaying, ignoring, or dismissing an available update leaves the
workspace writable. The standard UI's Install reply is intercepted before Sparkle
can download or stage an update. A busy workspace prompts a native confirmation:
the user may cancel or choose Update Anyway, which drains admission and accepts
the interruption instead of silently dismissing the update.

Only after the user selects Install, and again before relaunch, the gateway closes mutation admission
and checks local processes plus authoritative OpenCode status in known workspace
and worktree directories. Busy, unknown or unreachable runtime state denies the
update unless the user explicitly confirms Update & Resume; the confirmation forces
admission closed while keeping loopback PreToolUse/sandbox callbacks open for in-flight steps.
Before relaunch/shutdown, Hoxi drains any actively running tool step (up to a bounded grace window),
writes graceful restart checkpoints to `~/.hoxi/task-ledger.json` and orchestration plans, and automatically
resumes interrupted turns and Convoy DAGs on the next launch. New external mutations return 503 while
admission is closed. Once extraction starts,
the workspace conservatively remains restart-required even on cancellation/error;
quit/restart before starting new work. This prevents a staged install-on-quit from
interrupting newly admitted tasks. External direct daemon clients and unrelated
terminal jobs are outside this gate. A real signed-app acceptance test is required.

## Packaging Notes

macOS releases ship two DMGs: `Hoxi-<version>-darwin-arm64.dmg` and
`Hoxi-<version>-darwin-amd64.dmg` (Intel). Both are signed and notarized. Only the
arm64 bundle carries the Sparkle framework, because the published appcast has a
single arm64 enclosure; bundling Sparkle into the Intel build would push an arm64
update to an Intel Mac. The Intel bundle therefore uses the arch-aware JSON /
self-updater (the update check reports `arch=x64` and the DMG fallback selects
`darwin-amd64.dmg`), and the release payload registers the Intel DMG as a
`macos`/`x64` asset so the website can serve it. Enabling Sparkle auto-update for
Intel requires a per-arch appcast item on the website (out of this repository).

## Deployment Blocker

The website implementation lives in the separate official Hoxi website repository.
Its canonical feed is `https://hoxi.ai/api/hoxi/appcast.xml`; the code must be
deployed and verified before shipping an updater-enabled release. A generic release API success
is deliberately insufficient: publication fails without explicit Sparkle acceptance.
No releases, uploads, or private-key generation are performed by unit tests.

## Local Configuration

Use an independently verified, official Sparkle >= 2.6 distribution extracted locally:

```sh
export HOXI_SPARKLE_DIR=/absolute/path/to/extracted-sparkle
export HOXI_SPARKLE_PUBLIC_KEY='<canonical base64 Ed25519 public key, 32 bytes>'
export HOXI_SPARKLE_FEED_URL=https://hoxi.ai/api/hoxi/appcast.xml
./build-desktop.sh --release-only --no-install --notarize --version 0.2.1
```

The SDK directory must contain `Sparkle.framework` and executable `bin/sign_update`.
No SDK is downloaded by local builds. All three Sparkle settings must be present
or all absent; partial configuration fails closed, even for development builds.
Without configuration release bundles use the DMG self-updater. Development bundles always
remove the framework and updater plist keys. The native bridge dynamically loads
the framework; no Sparkle link flag or Go build tag is added.

`ditto` preserves the framework's versioned symlinks. Mach-O binaries, helper apps,
XPC bundles and the framework are signed inside out before the host app. Helpers
retain Downloader's official entitlements; other helpers receive none, per Sparkle's
manual signing guidance. Host JIT entitlements are never applied to them. Use an
official signed SDK, not a locally modified/rebuilt framework. Artifact
verification checks helper presence, support for the requested architecture
(arm64 or x86_64) and the minimum OS of every
bundled Mach-O executable, as well as the existing host/sidecar requirements.

## Update Signing

Provision the existing Sparkle Ed25519 private key through a secret store into an
absolute, owner-owned regular file with mode `0600` (or stricter). Do not put the
key in the repository, command arguments, logs or release artifacts.

```sh
export HOXI_SPARKLE_PRIVATE_KEY_FILE=/secure/location/sparkle-private-key
node scripts/sparkle.mjs sign-update build/bin/Hoxi.dmg 0.2.1 build/bin/sparkle.json
```

Use the key file format accepted by the pinned SDK's `sign_update --ed-key-file`.
The command requires Developer ID and a valid stapled DMG ticket, invokes the
official tool, captures its signature and byte length, and independently verifies
the Ed25519 signature using the configured public key. Sign only after notarization
and stapling: changing even one DMG byte afterward invalidates the signature.

`sparkle.json` is public metadata, not a private key. It contains `version`, `url`,
`feedURL`, `publicKey`, `edSignature` (64-byte canonical base64) and `length`.
The enclosure URL is the exact versioned GitHub DMG. The tag workflow uploads the
same DMG, checksum and Sparkle metadata to GitHub before publication, and the
website advertises the same GitHub-hosted installers. The publication payload also includes `minimumMacOS`, `sha256` and `size` from
artifact verification. The website pins `HOXI_SPARKLE_PUBLIC_KEY` to the same public
key as CI and the app. It verifies the public asset before persisting metadata.
Allow more than 60 seconds at the website reverse proxy; the publisher waits up to
120 seconds for Sparkle publication. The website buffers at most a 512 MiB artifact
and needs memory for both chunks and the assembled artifact plus crypto overhead.

## Website Contract

The authenticated release publication request contains the existing release fields
plus a `sparkle` object with the fields above. The server must validate these fields,
check the uploaded asset exists and matches size/hash/signature, persist them and
atomically publish the corresponding stable HTTPS appcast. Only then respond:

```json
{"success":true,"data":{"version":"0.2.1","sparkleAccepted":true,"sparkle":{"version":"0.2.1","url":"https://github.com/hoxiai/hoxi/releases/download/v0.2.1/Hoxi-0.2.1-darwin-arm64.dmg","feedURL":"https://hoxi.ai/api/hoxi/appcast.xml","publicKey":"<32-byte base64>","edSignature":"<64-byte base64>","length":1234}}}
```

The confirmation must echo the exact validated metadata. `sparkleAccepted: true`
means the feed has been deployed, not merely that unknown JSON fields were ignored.
The public feed must return RSS XML with Sparkle namespace
`http://www.andymatuschak.org/xml-namespaces/sparkle`, an item with
`sparkle:version` and `sparkle:shortVersionString` equal to the release version,
and an enclosure with the exact `url`, `length`, `sparkle:edSignature` and
`type="application/octet-stream"`. Include the verified minimum macOS as
`sparkle:minimumSystemVersion`; escape XML and serve an XML content type. Ensure
the appcast and enclosure remain publicly reachable without authentication.

Acceptance requires a real staging/deployment test of the feed and an update from
an earlier signed application. A successful local mock response cannot establish
this. GitHub's uploaded `sparkle.json` is not itself an appcast.

## CI Configuration

Configure the Apple signing and notarization secrets `MACOS_CERTIFICATE` (base64
PKCS#12 with the Developer ID identity), `MACOS_CERTIFICATE_PWD`, `APPLE_API_KEY`
(raw App Store Connect `AuthKey_*.p8` contents), `APPLE_API_KEY_ID` and
`APPLE_API_ISSUER`. Then configure repository secrets
`HOXI_SPARKLE_PUBLIC_KEY`, `HOXI_SPARKLE_PRIVATE_KEY` (raw existing key-file contents),
`HOXI_RELEASE_KEY`. Configure repository variables `HOXI_SPARKLE_FEED_URL`,
optionally `HOXI_RELEASE_API_URL`, and pinned official archive URLs and independently
verified lowercase SHA-256 values:

- `HOXI_SPARKLE_ARCHIVE_URL`, `HOXI_SPARKLE_ARCHIVE_SHA256`: official Sparkle release archive.

### Official CDN Mirror Sync (Cloudflare R2 / S3-compatible OSS & COS)

To accelerate updates for users without a proxy (e.g. via `https://cdn.hoxi.dev/hoxi-desktop/v<version>/...`, or any future official S3-compatible domestic CDN domain without changing client code), configure the following GitHub Actions secrets and variables (all present together or all absent; partial configuration fails preflight):

- Secrets: `HOXI_CDN_ENDPOINT` (S3 endpoint, e.g. `https://<account>.r2.cloudflarestorage.com`), `HOXI_CDN_BUCKET` (bucket name), `HOXI_CDN_ACCESS_KEY_ID`, and `HOXI_CDN_SECRET_ACCESS_KEY` (or `HOXI_CDN_TOKEN` for Cloudflare API token SHA-256 derivation).
- Variables: `HOXI_CDN_PUBLIC_URL` (e.g. `https://cdn.hoxi.dev`), and optionally `HOXI_CDN_REGION` (default `auto`) and `HOXI_CDN_PREFIX` (default `hoxi-desktop`).

During `publish-release`, `scripts/upload-cdn.mjs sync-release` uploads all 16 verified release artifacts (DMGs, Windows setup EXEs and self-update ZIPs, Linux tarball, `.sha256` sidecars, `checksums.txt`, and `sparkle.json`) with immutable `Cache-Control` headers and `x-amz-meta-sha256` integrity checks before registering release metadata with the CDN URL as primary and GitHub Releases as the `global` fallback mirror.

The OpenCode version, per-platform release URLs and SHA-256 digests are pinned in
`internal/opencode/opencode.lock`. Go embeds that file for auto-install, and the
release workflows read it through `node scripts/opencode-lock.mjs` instead of
repository variables, so the bundled sidecar and the runtime fallback cannot
drift. Bump the lock and the sidecar together; CI verifies both.

Missing settings fail the production job. Archives are checked before extraction
or execution. Select immutable version URLs, not latest aliases. CI signs the
final notarized/stapled DMG, uploads the DMG/checksum/public Sparkle metadata to
GitHub, then invokes website publication. Website failure leaves the release
uploaded but does not claim successful feed deployment; resolve the website blocker
before retrying metadata publication. Private-key files and Apple keychains are
removed even on failure. Do not rotate the public key without a migration plan for
already-installed clients.

The local `ai-release.sh` path also adds signed metadata when Sparkle is configured,
but does not upload assets. Maintainers must upload the matching versioned GitHub
assets before invoking it; the website must enforce asset availability.
Its legacy database publisher is not supported for Sparkle releases.
