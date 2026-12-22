import { test } from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import os from "node:os";
import { fileURLToPath } from "node:url";
import { spawnSync } from "node:child_process";
import {
  normalizeVersion, maximumMacOS, minimumFromMachO, sidecarPolicy, configureApp, verifyApp,
  validateAppMetadata, validatePublication,
} from "./release-artifact.mjs";
import { sparkleConfig, validateSparkleApp, frameworkFiles, verifyUpdateSignature } from "./sparkle.mjs";
import { loadOpenCodeLock, parseOpenCodeVersion, verifyBinaryVersion } from "./opencode-lock.mjs";
import { verifySQLiteArchive, sqliteAsset } from "./sqlite-tools.mjs";

test("SQLite release archive rejects a mismatched digest", () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "hoxi-sqlite-lock-"));
  try {
    const file = path.join(dir, "sqlite.zip");
    fs.writeFileSync(file, "not the pinned SQLite archive");
    assert.throws(() => verifySQLiteArchive(file), /checksum mismatch/);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test("SQLite pins both Windows amd64 and arm64 tools archives", () => {
  const amd64 = sqliteAsset("amd64");
  const arm64 = sqliteAsset("arm64");
  assert.match(amd64.url, /sqlite-tools-win-x64-/);
  assert.match(arm64.url, /sqlite-tools-win-arm64-/);
  assert.match(amd64.sha3, /^[a-f0-9]{64}$/);
  assert.match(arm64.sha3, /^[a-f0-9]{64}$/);
  assert.notEqual(amd64.sha3, arm64.sha3);
  assert.throws(() => sqliteAsset("ia64"), /Unsupported/);
});

test("release versions accept only complete numeric releases", () => {
  for (const version of ["0.2.1", "1.0.0", "v2.3.4"]) {
    assert.equal(normalizeVersion(version), version.replace(/^v/, ""));
  }
  for (const version of ["", "0.2.0garbage", "0.2", "01.2.3", "0.2.3-beta", "0.2.3+meta",
    "0. 2.3", "0.2.3/../x", "0.2.3\nother"]) {
    assert.throws(() => normalizeVersion(version), /complete/);
  }
});

test("macOS floor follows every Mach-O slice and required sidecar, not the SDK", () => {
  assert.equal(minimumFromMachO("cmd LC_BUILD_VERSION\n cmdsize 32\n platform 1\n minos 11.0\n sdk 26.5\n"), "11.0");
  assert.equal(minimumFromMachO("cmd LC_BUILD_VERSION\n minos 11.0\ncmd LC_BUILD_VERSION\n minos 14.0\n"), "14.0");
  assert.equal(minimumFromMachO("cmd LC_VERSION_MIN_MACOSX\n cmdsize 16\n version 10.15\n sdk 14.0"), "10.15");
  assert.equal(maximumMacOS(["13.0", "11.0", "13.2.1"]), "13.2.1");
  assert.throws(() => minimumFromMachO("sdk 26.5"));
});

test("artifact metadata rejects wrong releases, wrong bundle and insufficient OS requirements", () => {
  const info = { CFBundleIdentifier: "ai.hoxi.desktop", CFBundleVersion: "2001",
    CFBundleShortVersionString: "0.2.1", LSMinimumSystemVersion: "13.0",
    CFBundleURLTypes: [{ CFBundleURLSchemes: ["hoxi"] }] };
  validateAppMetadata(info, "0.2.1", "13.0");
  assert.throws(() => validateAppMetadata({ ...info, CFBundleURLTypes: undefined }, "0.2.1", "13.0"), /URL scheme/);
  assert.throws(() => validateAppMetadata({ ...info, CFBundleURLTypes: [{ CFBundleURLSchemes: ["other"] }] }, "0.2.1", "13.0"), /URL scheme/);
  assert.throws(() => validateAppMetadata(info, "0.2.2", "13.0"), /display version/);
  assert.throws(() => validateAppMetadata({ ...info, CFBundleVersion: "2000" }, "0.2.1", "13.0"), /build version/);
  assert.throws(() => validateAppMetadata({ ...info, CFBundleIdentifier: "ai.hoxi.desktop.dev" }, "0.2.1", "13.0"));
  assert.throws(() => validateAppMetadata({ ...info, LSMinimumSystemVersion: "10.13" }, "0.2.1", "13.0"), /minimum macOS/);
});

test("publication requires explicit success; skipped and dry-run cannot become releases", () => {
  for (const result of [{ publication: "skipped" }, {}, { success: false, mode: "api" },
    { success: true, mode: "build" }, { success: true, mode: "api", dryRun: true },
    { success: true, mode: "db", publication: "skipped" }]) {
    assert.throws(() => validatePublication(result));
  }
  validatePublication({ success: true, mode: "api" });
  validatePublication({ success: true, mode: "db" });
});

const scripts = path.dirname(fileURLToPath(import.meta.url));

test("opencode.lock pins every platform and installers support sidecar-free bundles", () => {
  const lock = loadOpenCodeLock();
  assert.match(lock.version, /^\d+\.\d+\.\d+$/);
  assert.equal(Object.keys(lock.assets).length, 6);

  const nsisProject = fs.readFileSync(path.join(scripts, "../build/windows/installer/project.nsi"), "utf8");
  assert.match(nsisProject, /!define WAILS_INSTALL_SCOPE "user"/);
  assert.match(nsisProject, /!define REQUEST_EXECUTION_LEVEL "user"/);
  assert.match(nsisProject, /!include "MUI2\.nsh"/);
  assert.match(nsisProject, /!include "nsDialogs\.nsh"/);
  assert.match(nsisProject, /Page custom HoxiQuickInstallPageCreate HoxiQuickInstallPageLeave/);
  assert.match(nsisProject, /Page custom HoxiFinishPageCreate HoxiFinishPageLeave/);
  assert.match(nsisProject, /ShowInstDetails nevershow/);
  assert.doesNotMatch(nsisProject, /!error "Hoxi installer requires opencode\.exe/);
  assert.doesNotMatch(nsisProject, /!error "Hoxi installer requires the verified sqlite3\.exe sidecar"/);
  assert.match(nsisProject, /!ifdef ARG_HOXI_OPENCODE_BINARY/);
  assert.match(nsisProject, /File "\/oname=opencode\.exe"/);
  assert.match(nsisProject, /Delete "\$INSTDIR\\opencode\.exe"/);
  assert.match(nsisProject, /!ifdef ARG_HOXI_SQLITE_BINARY/);
  assert.match(nsisProject, /File "\/oname=sqlite3\.exe"/);
  assert.match(nsisProject, /Delete "\$INSTDIR\\sqlite3\.exe"/);
  assert.match(nsisProject, /!insertmacro wails\.webview2runtime/);
  assert.match(nsisProject, /WriteRegStr SHCTX "Software\\Classes\\hoxi" "URL Protocol" ""/);
  assert.match(nsisProject, /DeleteRegKey SHCTX "Software\\Classes\\hoxi"/);
  for (const bmp of ["banner.bmp", "btn_primary.bmp", "btn_secondary.bmp", "input_box.bmp", "divider.bmp", "chk_on.bmp", "chk_off.bmp", "header.bmp", "wizard.bmp"]) {
    const bmpPath = path.join(scripts, "../build/windows/installer", bmp);
    assert.equal(fs.existsSync(bmpPath), true, `Missing Windows installer asset: ${bmp}`);
    assert.equal(fs.readFileSync(bmpPath).subarray(0, 2).toString("ascii"), "BM");
  }
  // Upgrading from an older sidecar-bundled install must still stop any legacy
  // $INSTDIR\opencode.exe child before deleting it, matched by full path rather
  // than by process name so user-installed external opencode binaries stay intact.
  assert.equal(nsisProject.match(/^\s*!insertmacro hoxi\.stopInstalledProcesses\s*$/gm)?.length, 2);
  assert.match(nsisProject, /'opencode\.exe', 'sqlite3\.exe'/);
  assert.match(nsisProject, /GetDirectoryName\(\$\$_\.ExecutablePath\) -ieq \$\$root/);
  assert.doesNotMatch(nsisProject, /taskkill[^\n]*opencode/i);

  const macBuild = fs.readFileSync(path.join(scripts, "../build-desktop.sh"), "utf8");
  assert.match(macBuild, /opencode-lock\.mjs verify-binary/);
  assert.match(macBuild, /opencode-lock\.mjs verify-archive/);
  const winBuild = fs.readFileSync(path.join(scripts, "build-windows.ps1"), "utf8");
  assert.match(winBuild, /\[switch\]\$BundleOpenCode/);
  assert.match(winBuild, /\$env:HOXI_BUNDLE_OPENCODE = \$BundleMode/);
  assert.match(winBuild, /opencode-lock\.mjs verify-binary/);
  assert.match(winBuild, /opencode-lock\.mjs verify-archive/);
  assert.match(winBuild, /\[ValidateSet\("amd64", "arm64"\)\]/);
  assert.match(winBuild, /windows\/\$Arch/);
});

test("verifyBinaryVersion accepts only the pinned OpenCode version and rejects drift or failing binaries", { skip: process.platform === "win32" }, (t) => {
  assert.equal(parseOpenCodeVersion("\x1b[33mWarning: test\x1b[0m\nopencode v1.19.3\n"), "1.19.3");
  assert.equal(parseOpenCodeVersion("1.19.3\n"), "1.19.3");
  assert.equal(parseOpenCodeVersion("noise line\n"), "");

  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "hoxi-opencode-bin-"));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const lock = loadOpenCodeLock();
  const goodBin = path.join(dir, "opencode-good");
  fs.writeFileSync(goodBin, `#!/bin/sh\necho "opencode ${lock.version}"\n`, { mode: 0o755 });
  assert.equal(verifyBinaryVersion(goodBin), lock.version);

  const driftedBin = path.join(dir, "opencode-drifted");
  fs.writeFileSync(driftedBin, "#!/bin/sh\necho 'opencode 0.0.1'\n", { mode: 0o755 });
  assert.throws(() => verifyBinaryVersion(driftedBin), /version mismatch/);

  const brokenBin = path.join(dir, "opencode-broken");
  fs.writeFileSync(brokenBin, "#!/bin/sh\nexit 1\n", { mode: 0o755 });
  assert.throws(() => verifyBinaryVersion(brokenBin), /failed to execute/);
});

const sparkle = {
  version: "0.2.1", url: "https://github.com/hoxiai/hoxi/releases/download/v0.2.1/Hoxi-0.2.1-darwin-arm64.dmg",
  feedURL: "https://hoxi.ai/updates/macos/appcast.xml", publicKey: Buffer.alloc(32, 1).toString("base64"),
  edSignature: Buffer.alloc(64, 2).toString("base64"), length: 1234,
};

test("artifact validation enforces Sparkle bridge policy keys as strict plist booleans", () => {
  const info = { CFBundleIdentifier: "ai.hoxi.desktop", CFBundleVersion: "2001",
    CFBundleShortVersionString: "0.2.1", LSMinimumSystemVersion: "13.0",
    CFBundleURLTypes: [{ CFBundleURLSchemes: ["hoxi"] }],
    SUFeedURL: sparkle.feedURL, SUPublicEDKey: sparkle.publicKey,
    SUEnableAutomaticChecks: true, SUAllowsAutomaticUpdates: false, SUAutomaticallyUpdate: false };
  validateAppMetadata(info, "0.2.1", "13.0");
  for (const [key, expected] of [["SUEnableAutomaticChecks", true],
    ["SUAllowsAutomaticUpdates", false], ["SUAutomaticallyUpdate", false]]) {
    for (const value of [undefined, !expected, String(expected), Number(expected), null]) {
      assert.throws(() => validateAppMetadata({ ...info, [key]: value }, "0.2.1", "13.0"), new RegExp(key));
    }
  }
  assert.throws(() => validateSparkleApp({ SUAllowsAutomaticUpdates: false }), /metadata/);
  assert.throws(() => validateSparkleApp({ ...info, CFBundleIdentifier: "ai.hoxi.desktop.dev" }), /Development/);
  const config = sparkleConfig({ HOXI_SPARKLE_DIR: ".", HOXI_SPARKLE_PUBLIC_KEY: sparkle.publicKey,
    HOXI_SPARKLE_FEED_URL: sparkle.feedURL });
  assert.throws(() => validateSparkleApp({}, config), /metadata/);
  assert.throws(() => validateSparkleApp({ ...info, SUFeedURL: "https://hoxi.ai/other.xml" }, config), /feed differs/);
  assert.equal(validateSparkleApp({}), null);
});

test("configure writes bridge policy booleans and strips updater from development bundles", { skip: process.platform !== "darwin" }, (t) => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "hoxi-sparkle-config-"));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));
  const app = path.join(root, "Hoxi.app");
  const sdk = path.join(root, "sdk");
  fs.mkdirSync(path.join(app, "Contents"), { recursive: true });
  fs.mkdirSync(path.join(sdk, "Sparkle.framework/Versions/B"), { recursive: true });
  fs.mkdirSync(path.join(sdk, "bin"));
  for (const file of ["Sparkle", "Autoupdate", "Updater", "Installer", "Downloader"]) {
    fs.writeFileSync(path.join(sdk, "Sparkle.framework/Versions/B", file), "fixture");
  }
  fs.symlinkSync("Versions/B/Sparkle", path.join(sdk, "Sparkle.framework/Sparkle"));
  fs.writeFileSync(path.join(sdk, "bin/sign_update"), "#!/bin/sh\nexit 1\n", { mode: 0o755 });
  const plist = path.join(app, "Contents/Info.plist");
  fs.writeFileSync(plist, '<?xml version="1.0"?><plist version="1.0"><dict><key>CFBundleIdentifier</key><string>ai.hoxi.desktop</string></dict></plist>');
  const env = { ...process.env, HOXI_SPARKLE_DIR: sdk, HOXI_SPARKLE_PUBLIC_KEY: sparkle.publicKey,
    HOXI_SPARKLE_FEED_URL: sparkle.feedURL };
  const configure = (enabled, overrides = {}) => {
    const result = spawnSync(process.execPath, [path.join(scripts, "sparkle.mjs"), "configure", app, enabled],
      { env: { ...env, ...overrides }, encoding: "utf8" });
    assert.equal(result.status, 0, result.stderr);
    const converted = spawnSync("plutil", ["-convert", "json", "-o", "-", plist], { encoding: "utf8" });
    assert.equal(converted.status, 0, converted.stderr);
    return JSON.parse(converted.stdout);
  };
  validateSparkleApp(configure("1"));
  assert.ok(fs.lstatSync(path.join(app, "Contents/Frameworks/Sparkle.framework/Sparkle")).isSymbolicLink());
  for (const disabled of [configure("0"), configure("1", {
    HOXI_SPARKLE_DIR: "", HOXI_SPARKLE_PUBLIC_KEY: "", HOXI_SPARKLE_FEED_URL: "" })]) {
    assert.equal(Object.keys(disabled).some((key) => key.startsWith("SU")), false);
  }
  assert.equal(fs.existsSync(path.join(app, "Contents/Frameworks/Sparkle.framework")), false);
});

test("Sparkle is opt-in, rejects partial config and only accepts explicit official HTTPS feeds", () => {
  assert.equal(sparkleConfig({}), null);
  for (const env of [{ HOXI_SPARKLE_DIR: "/tmp/sdk" }, { HOXI_SPARKLE_PUBLIC_KEY: sparkle.publicKey }]) {
    assert.throws(() => sparkleConfig(env), /Partial/);
  }
  const env = { HOXI_SPARKLE_DIR: "/tmp/sdk", HOXI_SPARKLE_PUBLIC_KEY: sparkle.publicKey,
    HOXI_SPARKLE_FEED_URL: sparkle.feedURL };
  assert.equal(sparkleConfig(env).feedURL, sparkle.feedURL);
  assert.equal(
    sparkleConfig({ ...env, HOXI_SPARKLE_FEED_URL: "https://hoxi.work/api/hoxi/appcast.xml" }).feedURL,
    "https://hoxi.work/api/hoxi/appcast.xml",
  );
  for (const url of ["http://hoxi.ai/feed", "http://hoxi.work/feed", "https://other.test/feed", "https://hoxi.ai/", "https://hoxi.work/", "https://user@hoxi.ai/feed"]) {
    assert.throws(() => sparkleConfig({ ...env, HOXI_SPARKLE_FEED_URL: url }));
  }
  assert.throws(() => sparkleConfig({ ...env, HOXI_SPARKLE_PUBLIC_KEY: "bad" }), /32 bytes/);
});

test("Sparkle framework validation requires executable and helpers, and follows distribution symlinks", (t) => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "hoxi-sparkle-test-"));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));
  assert.throws(() => frameworkFiles(root));
  fs.mkdirSync(path.join(root, "Versions/B"), { recursive: true });
  for (const file of ["Sparkle", "Autoupdate", "Updater", "Installer", "Downloader"]) {
    fs.writeFileSync(path.join(root, "Versions/B", file), "fixture");
  }
  fs.symlinkSync("Versions/B/Sparkle", path.join(root, "Sparkle"));
  assert.equal(frameworkFiles(root).length, 5);
  fs.unlinkSync(path.join(root, "Versions/B/Installer"));
  assert.throws(() => frameworkFiles(root), /Installer/);
});

test("signature is checked against the configured public key and exact final DMG bytes", () => {
  // RFC 8032 test vector 1: public data only; no key generation or private material.
  const bytes = Buffer.alloc(0);
  const metadata = { publicKey: Buffer.from("d75a980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f707511a", "hex").toString("base64"),
    edSignature: Buffer.from("e5564300c360ac729086e2cc806e828a84877f1eb8e5d974d873e065224901555fb8821590a33bacc61e39701cf9b46bd25bf5f0595bbe24655141438e7a100b", "hex").toString("base64") };
  verifyUpdateSignature(bytes, metadata);
  assert.throws(() => verifyUpdateSignature(Buffer.from("modified"), metadata), /does not match/);
});

test("desktop builds configure Sparkle before signing and never run remote installers", () => {
  const build = fs.readFileSync(path.join(scripts, "../build-desktop.sh"), "utf8");
  assert.ok(build.indexOf('sparkle.mjs configure') < build.indexOf('sparkle.mjs sign-framework'));
  assert.doesNotMatch(build, /opencode.ai\/install/);
});

test("release version metadata, release notes and root CHANGELOG stay synchronized", () => {
  const repoRoot = path.join(scripts, "..");
  const wails = JSON.parse(fs.readFileSync(path.join(repoRoot, "wails.json"), "utf8"));
  const webPkg = JSON.parse(fs.readFileSync(path.join(repoRoot, "web/package.json"), "utf8"));
  const winInfo = JSON.parse(fs.readFileSync(path.join(repoRoot, "build/windows/info.json"), "utf8"));
  const buildInfoGo = fs.readFileSync(path.join(repoRoot, "internal/buildinfo/version.go"), "utf8");
  const changelog = fs.readFileSync(path.join(repoRoot, "CHANGELOG.md"), "utf8");

  const version = normalizeVersion(wails?.info?.productVersion || "");
  assert.equal(webPkg.version, version, "web/package.json version must match wails.json");
  assert.equal(winInfo.productVersion, `${version}.0`, "build/windows/info.json productVersion must match wails.json");
  assert.equal(winInfo.fileVersion, `${version}.0`, "build/windows/info.json fileVersion must match wails.json");
  assert.match(buildInfoGo, new RegExp(`var\\s+Version\\s*=\\s*"${version.replace(/\./g, "\\.")}"`));

  const notesPath = path.join(repoRoot, `docs/release-notes/v${version}.md`);
  assert.equal(fs.existsSync(notesPath), true, `Missing release notes: docs/release-notes/v${version}.md`);
  assert.ok(fs.readFileSync(notesPath, "utf8").trim().length > 0);

  for (const entry of fs.readdirSync(path.join(repoRoot, "docs/release-notes"))) {
    if (!/^v\d+\.\d+\.\d+\.md$/.test(entry)) continue;
    assert.equal(
      changelog.includes(`docs/release-notes/${entry}`),
      true,
      `CHANGELOG.md must index docs/release-notes/${entry}`
    );
  }
});

test("build-desktop.sh skips incomplete work/ directories and preserves valid fallback for Vite", () => {
  const repoRoot = path.join(scripts, "..");
  const buildScript = fs.readFileSync(path.join(repoRoot, "build-desktop.sh"), "utf8");
  const start = buildScript.indexOf("resolve_work_repo_dir() {");
  const end = buildScript.indexOf("\nif [[ ! -d web/node_modules ]]; then", start);
  assert.ok(start > 0 && end > start, "Expected resolve_work_repo_dir block in build-desktop.sh");
  const snippet = buildScript.slice(start, end);

  const sandboxDir = fs.mkdtempSync(path.join(os.tmpdir(), "hoxi-ext-resolve-"));
  try {
    const projectRoot = path.join(sandboxDir, "hoxi");
    const incompleteWork = path.join(projectRoot, "work");
    const siblingWork = path.join(sandboxDir, "hoxi-ext");
    fs.mkdirSync(path.join(incompleteWork, "docs"), { recursive: true });
    fs.mkdirSync(path.join(siblingWork, "web"), { recursive: true });
    fs.writeFileSync(path.join(siblingWork, "web/index.tsx"), "export const surfaceExtension = { enabled: true };\n");

    const run = spawnSync(
      "bash",
      [
        "-c",
        `set -euo pipefail\nPROJECT_ROOT="$1"\n${snippet}\nprintf '%s\\n%s\\n' "$WORK_REPO_DIR" "\${HOXI_WORK_DIR:-}"`,
        "bash",
        projectRoot,
      ],
      { encoding: "utf8", env: { ...process.env, HOXI_WORK_DIR: "" } }
    );
    assert.equal(run.status, 0, run.stderr);
    const [resolvedDir, exportedDir] = run.stdout.trim().split("\n");
    assert.equal(fs.realpathSync(resolvedDir), fs.realpathSync(siblingWork));
    assert.equal(fs.realpathSync(exportedDir), fs.realpathSync(siblingWork));

    // When no candidate has web/index.tsx, HOXI_WORK_DIR must not be exported to an empty work/ dir.
    fs.rmSync(siblingWork, { recursive: true, force: true });
    const runMissing = spawnSync(
      "bash",
      [
        "-c",
        `set -euo pipefail\nPROJECT_ROOT="$1"\n${snippet}\nprintf '%s\\n' "\${HOXI_WORK_DIR:-UNSET}"`,
        "bash",
        projectRoot,
      ],
      { encoding: "utf8", env: { ...process.env, HOXI_WORK_DIR: "" } }
    );
    assert.equal(runMissing.status, 0, runMissing.stderr);
    assert.equal(runMissing.stdout.trim(), "UNSET");
  } finally {
    fs.rmSync(sandboxDir, { recursive: true, force: true });
  }
});

test("sidecarPolicy defaults to optional verification, forbids sidecar on 0 and requires it on 1", () => {
  assert.equal(sidecarPolicy({}), "optional");
  assert.equal(sidecarPolicy({ HOXI_BUNDLE_OPENCODE: "" }), "optional");
  assert.equal(sidecarPolicy({ HOXI_BUNDLE_OPENCODE: "auto" }), "optional");
  assert.equal(sidecarPolicy({ HOXI_BUNDLE_OPENCODE: "0" }), "forbidden");
  assert.equal(sidecarPolicy({ HOXI_BUNDLE_OPENCODE: "false" }), "forbidden");
  assert.equal(sidecarPolicy({ HOXI_BUNDLE_OPENCODE: "1" }), "required");
  assert.equal(sidecarPolicy({ HOXI_BUNDLE_OPENCODE: "true" }), "required");
  for (const invalid of ["yes", "2", "invalid"]) {
    assert.throws(() => sidecarPolicy({ HOXI_BUNDLE_OPENCODE: invalid }), /HOXI_BUNDLE_OPENCODE/);
  }
});

test("build-desktop.sh omits opencode sidecar by default and supports opt-in HOXI_BUNDLE_OPENCODE=1", () => {
  const repoRoot = path.join(scripts, "..");
  const buildScript = fs.readFileSync(path.join(repoRoot, "build-desktop.sh"), "utf8");
  const start = buildScript.indexOf('OPENCODE_SRC=""');
  const end = buildScript.indexOf("\nresolve_signing_identity() {", start);
  assert.ok(start > 0 && end > start, "Expected HOXI_BUNDLE_OPENCODE block in build-desktop.sh");
  const snippet = buildScript.slice(start, end);

  const runSnippet = (envOverrides = {}) => spawnSync(
    "bash",
    [
      "-c",
      `set -euo pipefail\nTARGET_ARCH="arm64"\nresolve_opencode_bin() {\n  if [[ "\${MOCK_OPENCODE_FAIL:-0}" == "1" ]]; then return 1; fi\n  echo "/mock/bin/opencode"\n}\n${snippet}\nprintf '%s|%s\\n' "\${HOXI_BUNDLE_OPENCODE}" "\${OPENCODE_SRC}"`,
    ],
    { encoding: "utf8", env: { ...process.env, ...envOverrides } },
  );

  const defaultEnv = { ...process.env };
  delete defaultEnv.HOXI_BUNDLE_OPENCODE;
  const byDefault = spawnSync(
    "bash",
    [
      "-c",
      `set -euo pipefail\nTARGET_ARCH="arm64"\nresolve_opencode_bin() { echo "should-not-run" >&2; exit 99; }\n${snippet}\nprintf '%s|%s\\n' "\${HOXI_BUNDLE_OPENCODE}" "\${OPENCODE_SRC}"`,
    ],
    { encoding: "utf8", env: defaultEnv },
  );
  assert.equal(byDefault.status, 0, byDefault.stderr);
  assert.equal(byDefault.stdout.trim(), "0|");

  const explicitZero = runSnippet({ HOXI_BUNDLE_OPENCODE: "0" });
  assert.equal(explicitZero.status, 0, explicitZero.stderr);
  assert.equal(explicitZero.stdout.trim(), "0|");

  const optIn = runSnippet({ HOXI_BUNDLE_OPENCODE: "1" });
  assert.equal(optIn.status, 0, optIn.stderr);
  assert.equal(optIn.stdout.trim(), "1|/mock/bin/opencode");

  const optInMissing = runSnippet({ HOXI_BUNDLE_OPENCODE: "1", MOCK_OPENCODE_FAIL: "1" });
  assert.notEqual(optInMissing.status, 0);
  assert.match(optInMissing.stderr, /Failed to resolve or download verified OpenCode/);

  const invalidMode = runSnippet({ HOXI_BUNDLE_OPENCODE: "bogus" });
  assert.notEqual(invalidMode.status, 0);
  assert.match(invalidMode.stderr, /Unsupported HOXI_BUNDLE_OPENCODE/);
});

test("configureApp and verifyApp validate lean pure-Go bundles and opt-in OpenCode sidecars", { skip: process.platform !== "darwin" }, (t) => {
  const hostArch = process.arch === "x64" ? "amd64" : process.arch;
  const clangArch = hostArch === "amd64" ? "x86_64" : "arm64";
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "hoxi-app-sidecar-gate-"));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));

  const compileStub = (outPath, printedLine, minos = "13.0") => {
    const src = `#include <stdio.h>\nint main(void) { puts(${JSON.stringify(printedLine)}); return 0; }\n`;
    const res = spawnSync(
      "cc",
      ["-x", "c", "-", "-arch", clangArch, `-mmacosx-version-min=${minos}`, "-o", outPath],
      { input: src, encoding: "utf8" },
    );
    assert.equal(res.status, 0, res.stderr);
    fs.chmodSync(outPath, 0o755);
  };

  const signBundle = (appPath) => {
    const sidecarPath = path.join(appPath, "Contents/MacOS/opencode");
    if (fs.existsSync(sidecarPath)) {
      const s1 = spawnSync("codesign", ["--force", "--sign", "-", sidecarPath], { encoding: "utf8" });
      assert.equal(s1.status, 0, s1.stderr);
    }
    const s2 = spawnSync("codesign", ["--force", "--sign", "-", appPath], { encoding: "utf8" });
    assert.equal(s2.status, 0, s2.stderr);
  };

  const app = path.join(root, "Hoxi.app");
  fs.mkdirSync(path.join(app, "Contents/MacOS"), { recursive: true });
  fs.writeFileSync(
    path.join(app, "Contents/Info.plist"),
    `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>CFBundleExecutable</key><string>Hoxi</string>
  <key>CFBundleIdentifier</key><string>ai.hoxi.desktop</string>
  <key>CFBundleVersion</key><string>1</string>
  <key>CFBundleShortVersionString</key><string>0.0.1</string>
  <key>LSMinimumSystemVersion</key><string>13.0</string>
  <key>CFBundleURLTypes</key><array><dict><key>CFBundleURLSchemes</key><array><string>hoxi</string></array></dict></array>
</dict></plist>`,
  );
  compileStub(path.join(app, "Contents/MacOS/Hoxi"), "0.2.1", "13.0");

  const baseEnv = {};
  configureApp(app, "0.2.1", hostArch, { ...baseEnv, HOXI_BUNDLE_OPENCODE: "0" });
  signBundle(app);

  const leanVerified = verifyApp(app, "0.2.1", hostArch, { ...baseEnv, HOXI_BUNDLE_OPENCODE: "0" });
  assert.equal(leanVerified.bundledOpenCode, false);
  assert.equal(leanVerified.minimumMacOS, "13.0");
  assert.equal(verifyApp(app, "0.2.1", hostArch, baseEnv).bundledOpenCode, false);
  assert.throws(
    () => verifyApp(app, "0.2.1", hostArch, { ...baseEnv, HOXI_BUNDLE_OPENCODE: "1" }),
    /Missing executable: .*opencode/,
  );

  const lock = loadOpenCodeLock();
  const sidecarPath = path.join(app, "Contents/MacOS/opencode");
  compileStub(sidecarPath, `opencode ${lock.version}`, "14.0");
  assert.throws(
    () => verifyApp(app, "0.2.1", hostArch, { ...baseEnv, HOXI_BUNDLE_OPENCODE: "0" }),
    /Unexpected bundled OpenCode sidecar/,
  );

  configureApp(app, "0.2.1", hostArch, { ...baseEnv, HOXI_BUNDLE_OPENCODE: "1" });
  signBundle(app);
  const bundledVerified = verifyApp(app, "0.2.1", hostArch, { ...baseEnv, HOXI_BUNDLE_OPENCODE: "1" });
  assert.equal(bundledVerified.bundledOpenCode, true);
  assert.equal(bundledVerified.minimumMacOS, "14.0");

  compileStub(sidecarPath, "opencode 0.0.1", "14.0");
  signBundle(app);
  assert.throws(
    () => verifyApp(app, "0.2.1", hostArch, { ...baseEnv, HOXI_BUNDLE_OPENCODE: "1" }),
    /version mismatch/,
  );
});

test("Windows build script and Vite config support Work surface staging and Windows paths", () => {
  const repoRoot = path.join(scripts, "..");
  const winBuild = fs.readFileSync(path.join(repoRoot, "scripts/build-windows.ps1"), "utf8");
  assert.match(winBuild, /function Resolve-WorkRepoDir/);
  assert.match(winBuild, /function ConvertTo-GoWorkPath/);
  assert.match(winBuild, /HOXI_DISABLE_WORK_EXT/);
  assert.match(winBuild, /\$env:HOXI_WORK_DIR = \$WorkRepoDir/);
  assert.match(winBuild, /work_bridge\.go\.tmpl/);
  assert.match(winBuild, /stage-host\.sh/);
  assert.match(winBuild, /WORK_MODULES=\\\(/);
  assert.match(winBuild, /UTF8Encoding\(\$false\)/);
  assert.match(winBuild, /replace github\.com\/hoxiai\/hoxi v0\.0\.0 => \./);
  assert.match(winBuild, /Select-String -Path "web\/dist\/assets\/\*\.js" -SimpleMatch "modeExecuteLabel" -Quiet/);
  assert.match(winBuild, /go version -m "build\/bin\/Hoxi\.exe"/);
  assert.match(winBuild, /foreach \(\$stagedFile in \$StagedHostFiles\)/);

  const viteCfg = fs.readFileSync(path.join(repoRoot, "web/vite.config.ts"), "utf8");
  assert.match(viteCfg, /normalizeComparePath/);
  assert.match(viteCfg, /normalizeEnvPath/);
  assert.match(viteCfg, /process\.platform === "win32"/);
});

test("stage-host.sh writes Windows-compatible portable go.work paths", (t) => {
  const repoRoot = path.join(scripts, "..");
  const stageHostPath = path.join(repoRoot, "work/go/stage-host.sh");
  if (!fs.existsSync(stageHostPath)) {
    t.skip("Work checkout not present in OSS export");
    return;
  }

  const stageHostSrc = fs.readFileSync(stageHostPath, "utf8");
  assert.match(stageHostSrc, /to_go_work_dir\(\)/);
  assert.match(stageHostSrc, /cygpath -m/);
  assert.match(stageHostSrc, /pwd -W/);

  const modMatch = stageHostSrc.match(/WORK_MODULES=\(([^)]+)\)/);
  assert.ok(modMatch, "Expected WORK_MODULES declaration in stage-host.sh");
  const workModules = modMatch[1].trim().split(/\s+/).filter(Boolean);
  assert.ok(workModules.length > 0, "Expected at least one Work module in stage-host.sh");

  const sandbox = fs.mkdtempSync(path.join(os.tmpdir(), "hoxi-stage-host-"));
  t.after(() => fs.rmSync(sandbox, { recursive: true, force: true }));

  const seedModules = (workGoDir) => {
    fs.mkdirSync(workGoDir, { recursive: true });
    fs.copyFileSync(stageHostPath, path.join(workGoDir, "stage-host.sh"));
    fs.writeFileSync(path.join(workGoDir, "work_bridge.go.tmpl"), "//go:build !oss\npackage app\n");
    for (const mod of workModules) {
      fs.mkdirSync(path.join(workGoDir, mod), { recursive: true });
      fs.writeFileSync(path.join(workGoDir, mod, "go.mod"), `module example.com/${mod}\ngo 1.25.0\n`);
    }
  };

  // Case 1: Nested work/go inside host checkout -> ./work/go/<mod>
  const nestedHost = path.join(sandbox, "nested-host");
  fs.mkdirSync(path.join(nestedHost, "internal/app"), { recursive: true });
  fs.writeFileSync(path.join(nestedHost, "go.mod"), "module example.com/host\ngo 1.25.0\n");
  seedModules(path.join(nestedHost, "work/go"));
  const nestedRun = spawnSync("bash", [path.join(nestedHost, "work/go/stage-host.sh"), nestedHost], { encoding: "utf8" });
  assert.equal(nestedRun.status, 0, nestedRun.stderr);
  const nestedGoWork = fs.readFileSync(path.join(nestedHost, "go.work"), "utf8");
  for (const mod of workModules) {
    assert.ok(nestedGoWork.includes(`"./work/go/${mod}"`), `Expected ./work/go/${mod} in nested go.work`);
  }
  assert.doesNotMatch(nestedGoWork, /replace github\.com\/hoxiai\/hoxi/);
  assert.equal(fs.existsSync(path.join(nestedHost, "internal/app/work_bridge.go")), true);

  // Case 2: Sibling ../hoxi-ext/go beside host checkout -> ../hoxi-ext/go/<mod> + versioned host replace
  const siblingParent = path.join(sandbox, "ci-layout");
  const siblingHost = path.join(siblingParent, "hoxi");
  const siblingWorkGo = path.join(siblingParent, "hoxi-ext/go");
  fs.mkdirSync(path.join(siblingHost, "internal/app"), { recursive: true });
  fs.writeFileSync(path.join(siblingHost, "go.mod"), "module example.com/host\ngo 1.25.0\n");
  seedModules(siblingWorkGo);
  const siblingRun = spawnSync("bash", [path.join(siblingWorkGo, "stage-host.sh"), siblingHost], { encoding: "utf8" });
  assert.equal(siblingRun.status, 0, siblingRun.stderr);
  const siblingGoWork = fs.readFileSync(path.join(siblingHost, "go.work"), "utf8");
  for (const mod of workModules) {
    assert.ok(siblingGoWork.includes(`"../hoxi-ext/go/${mod}"`), `Expected ../hoxi-ext/go/${mod} in sibling go.work`);
  }
  assert.match(siblingGoWork, /replace github\.com\/hoxiai\/hoxi v0\.0\.0 => \./);
  assert.doesNotMatch(siblingGoWork, /"\/[a-z]\//i);
});

test("package-dmg.sh sizes HFS+ DMG explicitly with headroom to avoid hdiutil ENOSPC", () => {
  const pkgScript = path.join(scripts, "package-dmg.sh");
  const src = fs.readFileSync(pkgScript, "utf8");
  const syntax = spawnSync("bash", ["-n", pkgScript], { encoding: "utf8" });
  assert.equal(syntax.status, 0, syntax.stderr);
  assert.match(src, /-fs HFS\+/);
  assert.match(src, /-size "\$\{DMG_SIZE_MB\}m"/);
});

test("Windows NSIS installer uses valid ASCII ${U+XXXX} escapes and compiles with zero warnings", () => {
  const installerDir = path.join(scripts, "../build/windows/installer");
  const nsiPath = path.join(installerDir, "project.nsi");
  const src = fs.readFileSync(nsiPath, "utf8");

  // Keep project.nsi pure ASCII so Windows makensis under CP1252 cannot corrupt strings.
  assert.match(src, /^[\x00-\x7F]*$/, "project.nsi must remain pure ASCII");
  assert.doesNotMatch(src, /\$\\\{U\+/, "project.nsi must not backslash-escape NSIS ${U+XXXX} codepoints");
  assert.ok(src.includes('WriteRegStr SHCTX "Software\\Classes\\hoxi\\shell\\open\\command" "" \'"$INSTDIR\\${PRODUCT_EXECUTABLE}" "%1"\''),
    "hoxi:// must register the executable and URI as separate quoted arguments");
  assert.doesNotMatch(src, /!insertmacro wails\.associateCustomProtocols/);

  const decodeNsisUnicode = (raw) => raw.replace(/\$\{U\+([0-9A-Fa-f]{4,6})\}/g, (_, hex) => String.fromCodePoint(parseInt(hex, 16)));
  const langStrings = new Map();
  for (const match of src.matchAll(/^LangString\s+(\S+)\s+\$\{(LANG_[A-Z]+)\}\s+"([^"]*)"/gm)) {
    const [, key, lang, value] = match;
    if (!langStrings.has(key)) langStrings.set(key, {});
    langStrings.get(key)[lang] = decodeNsisUnicode(value);
  }
  assert.ok(langStrings.size >= 13, `expected at least 13 LangString keys, got ${langStrings.size}`);
  for (const [key, locales] of langStrings) {
    assert.ok(locales.LANG_SIMPCHINESE, `${key} missing LANG_SIMPCHINESE`);
    assert.ok(locales.LANG_ENGLISH, `${key} missing LANG_ENGLISH`);
    assert.doesNotMatch(locales.LANG_SIMPCHINESE, /U\+[0-9A-Fa-f]{4}/, `${key} zh-CN contains unexpanded codepoint`);
    assert.doesNotMatch(locales.LANG_ENGLISH, /U\+[0-9A-Fa-f]{4}/, `${key} en-US contains unexpanded codepoint`);
  }
  assert.equal(langStrings.get("HOXI_SUBTITLE").LANG_SIMPCHINESE, "极速、轻量的原生 AI 工程指挥中心");
  assert.equal(langStrings.get("HOXI_INSTALL_NOW").LANG_SIMPCHINESE, "立即安装");
  assert.equal(langStrings.get("HOXI_CUSTOM_COLLAPSED").LANG_SIMPCHINESE, "自定义选项 ▾");
  assert.equal(langStrings.get("HOXI_CUSTOM_COLLAPSED").LANG_ENGLISH, "Custom Options ▾");
  assert.equal(langStrings.get("HOXI_CUSTOM_EXPANDED").LANG_SIMPCHINESE, "收起选项 ▴");
  assert.equal(langStrings.get("HOXI_CUSTOM_EXPANDED").LANG_ENGLISH, "Hide Options ▴");
  assert.equal(langStrings.get("HOXI_OPT_DIR_LABEL").LANG_SIMPCHINESE, "安装位置");
  assert.equal(langStrings.get("HOXI_OPT_DIR_LABEL").LANG_ENGLISH, "Install Location");
  assert.equal(langStrings.get("HOXI_LAUNCH_NOW").LANG_SIMPCHINESE, "立即体验");
  assert.equal(langStrings.get("HOXI_CLOSE_NOW").LANG_SIMPCHINESE, "完成并关闭");
  assert.equal(langStrings.get("HOXI_CLOSE_NOW").LANG_ENGLISH, "Close");
  assert.match(src, /dwmapi::DwmSetWindowAttribute\(p \$HWNDPARENT, i 33, \*i 2, i 4\)/);
  assert.match(src, /dwmapi::DwmSetWindowAttribute\(p \$HWNDPARENT, i 35, \*i 0x00FFFFFF, i 4\)/);
  assert.match(src, /uxtheme::SetWindowTheme\(p \$mui\.InstFilesPage\.ProgressBar, w "", w ""\)/);
  assert.doesNotMatch(src, /\$\{NSD_CreateDirRequest\}/);
  assert.doesNotMatch(src, /\$\{NSD_CreateCheckBox\}/);

  const makensisCandidates = [
    "makensis",
    "/opt/homebrew/bin/makensis",
    "/usr/local/bin/makensis",
    "C:\\Program Files (x86)\\NSIS\\makensis.exe",
  ];
  const makensisBin = makensisCandidates.find((bin) => spawnSync(bin, ["-VERSION"], { encoding: "utf8" }).status === 0);
  if (!makensisBin) return;

  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "hoxi-nsis-check-"));
  try {
    const tmpInst = path.join(dir, "build", "windows", "installer");
    fs.mkdirSync(tmpInst, { recursive: true });
    fs.mkdirSync(path.join(dir, "build", "bin"), { recursive: true });
    fs.copyFileSync(path.join(scripts, "../build/windows/icon.ico"), path.join(dir, "build/windows/icon.ico"));
    for (const file of ["banner.bmp", "btn_primary.bmp", "btn_secondary.bmp", "input_box.bmp", "divider.bmp", "chk_on.bmp", "chk_off.bmp", "header.bmp", "wizard.bmp", "hoxi-preset.ps1", "project.nsi"]) {
      fs.copyFileSync(path.join(installerDir, file), path.join(tmpInst, file));
    }
    for (const notice of ["LICENSE", "NOTICE", "THIRD_PARTY_NOTICES.md"]) {
      fs.writeFileSync(path.join(dir, notice), "stub\n");
    }
    fs.writeFileSync(
      path.join(tmpInst, "wails_tools.nsh"),
      [
        '!define INFO_PROJECTNAME "Hoxi"',
        '!define INFO_PRODUCTNAME "Hoxi"',
        '!define INFO_PRODUCTVERSION "0.7.5"',
        '!define INFO_COPYRIGHT "Copyright Hoxi"',
        '!define PRODUCT_EXECUTABLE "Hoxi.exe"',
        '!define ARCH "amd64"',
        "!macro wails.checkArchitecture", "!macroend",
        "!macro wails.setShellContext", "!macroend",
        "!macro wails.webview2runtime", "!macroend",
        "!macro wails.files", "!macroend",
        "!macro wails.associateFiles", "!macroend",
        "!macro wails.writeUninstaller", 'WriteUninstaller "$INSTDIR\\uninstall.exe"', "!macroend",
        "!macro wails.unassociateFiles", "!macroend",
        "!macro wails.deleteUninstaller", "!macroend",
      ].join("\n") + "\n",
    );

    const compile = spawnSync(
      makensisBin,
      ["-WX", "-V3", "-XSetCompress off", path.join(tmpInst, "project.nsi")],
      { encoding: "utf8" },
    );
    assert.equal(compile.status, 0, `makensis failed:\n${compile.stdout}\n${compile.stderr}`);
    assert.doesNotMatch(compile.stdout + compile.stderr, /warning 6000/i);

    const exeBytes = fs.readFileSync(path.join(dir, "build/bin/Hoxi-amd64-installer.exe"));
    assert.ok(exeBytes.includes(Buffer.from('\\Hoxi.exe" "%1"', "utf16le")), "compiled registry command lost its quotes");
    for (const expected of ["极速、轻量的原生 AI 工程指挥中心", "立即安装", "自定义选项 ▾", "Custom Options ▾", "立即体验"]) {
      assert.ok(
        exeBytes.includes(Buffer.from(expected, "utf16le")),
        `compiled installer missing UTF-16LE string: ${expected}`,
      );
    }
    assert.equal(exeBytes.includes(Buffer.from("U+6781", "utf16le")), false, "compiled installer contains raw U+6781");
    assert.equal(exeBytes.includes(Buffer.from("U+6781", "ascii")), false, "compiled installer contains ASCII U+6781");
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test("check-oss-hygiene.py passes on tracked host files and rejects secrets, private paths, and personal home dirs", (t) => {
  const repoRoot = path.join(scripts, "..");
  const hygieneScript = path.join(scripts, "check-oss-hygiene.py");
  const liveRun = spawnSync("python3", [hygieneScript], { cwd: repoRoot, encoding: "utf8" });
  assert.equal(liveRun.status, 0, liveRun.stderr || liveRun.stdout);
  assert.match(liveRun.stdout, /OSS_HYGIENE_OK/);

  const fixtureDir = fs.mkdtempSync(path.join(os.tmpdir(), "hoxi-oss-hygiene-"));
  t.after(() => fs.rmSync(fixtureDir, { recursive: true, force: true }));
  fs.mkdirSync(path.join(fixtureDir, ".ai"), { recursive: true });
  fs.mkdirSync(path.join(fixtureDir, "internal/app"), { recursive: true });
  fs.mkdirSync(path.join(fixtureDir, ".github/workflows"), { recursive: true });
  fs.writeFileSync(path.join(fixtureDir, ".env"), "SECRET=1\n");
  fs.writeFileSync(path.join(fixtureDir, "go.work"), "go 1.25.0\n");
  fs.writeFileSync(path.join(fixtureDir, "internal/app/work_bridge.go"), "package app\n");
  fs.writeFileSync(path.join(fixtureDir, ".ai/STATE.md"), "# state\n");
  fs.writeFileSync(path.join(fixtureDir, ".github/workflows/release.yml"), "name: Release\n");
  const prohibited = ["mobile/pubspec.yaml", ".maintainer/README.md", "tools/agenteval/main.go",
    "tools/tokenaudit/main.go", "scripts/upload-cdn.mjs", ".github/workflows/release-cross-platform.yml"];
  for (const rel of prohibited) {
    fs.mkdirSync(path.dirname(path.join(fixtureDir, rel)), { recursive: true });
    fs.writeFileSync(path.join(fixtureDir, rel), "");
  }
  fs.writeFileSync(path.join(fixtureDir, "notes.md"), "Local path: /Users/privateuser/code/app\n");

  const failRun = spawnSync("python3", [hygieneScript, "--dir", fixtureDir], { encoding: "utf8" });
  assert.notEqual(failRun.status, 0, "Expected check-oss-hygiene.py to reject leaked fixture files");
  assert.match(failRun.stderr, /\.env:/);
  assert.match(failRun.stderr, /go\.work:/);
  assert.match(failRun.stderr, /internal\/app\/work_bridge\.go:/);
  assert.match(failRun.stderr, /\.ai\/STATE\.md:/);
  assert.match(failRun.stderr, /\.github\/workflows\/release\.yml:/);
  assert.match(failRun.stderr, /hardcoded personal home path for "privateuser"/);
  for (const rel of prohibited) assert.ok(failRun.stderr.includes(`${rel}:`), rel);
});
