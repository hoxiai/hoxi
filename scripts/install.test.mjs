import { test } from "node:test";
import assert from "node:assert/strict";
import crypto from "node:crypto";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { spawnSync } from "node:child_process";
import { fileURLToPath, pathToFileURL } from "node:url";

const scriptsDir = path.dirname(fileURLToPath(import.meta.url));
const repoRoot = path.dirname(scriptsDir);
const installSh = path.join(scriptsDir, "install.sh");
const installPs1 = path.join(scriptsDir, "install.ps1");
const macosPresetSeedSh = path.join(scriptsDir, "macos-preset-seed.sh");
const packagePkgSh = path.join(scriptsDir, "package-pkg.sh");
const winPresetPs1 = path.join(repoRoot, "build/windows/installer/hoxi-preset.ps1");
const winNsi = path.join(repoRoot, "build/windows/installer/project.nsi");

test("install.sh passes POSIX sh syntax validation and install.ps1 isolates -Portable mode", () => {
  const syntax = spawnSync("sh", ["-n", installSh], { encoding: "utf8" });
  assert.equal(syntax.status, 0, syntax.stderr);

  const psContent = fs.readFileSync(installPs1, "utf8");
  assert.match(psContent, /\.portable/);
  assert.match(psContent, /if \(-not \$Portable\) \{\s*Add-UserPathEntry/m);
  assert.match(psContent, /\[string\]\$Mirror = \$env:HOXI_INSTALL_MIRROR/);
  assert.match(psContent, /\[string\]\$Proxy = \$env:HOXI_INSTALL_PROXY/);
  assert.match(psContent, /\[string\]\$App = \$env:HOXI_INSTALL_APP/);
  assert.match(psContent, /\[string\]\$AppTab = \$env:HOXI_INSTALL_APP_TAB/);
  assert.match(psContent, /Build-MirrorUrl/);
  assert.match(psContent, /Mirror URL must use HTTPS/);

  const nsiContent = fs.readFileSync(winNsi, "utf8");
  assert.match(nsiContent, /hoxi\.applyRuntimePresetApp/);
  assert.match(nsiContent, /hoxi-preset\.ps1/);

  const winPresetContent = fs.readFileSync(winPresetPs1, "utf8");
  assert.match(winPresetContent, /hoxi\.channel-seed\/v1/);
  assert.match(winPresetContent, /__app-/);
  assert.match(winPresetContent, /Zone\.Identifier/);
  assert.match(winPresetContent, /Test-AllowedPresetHost/);

  const macPresetSyntax = spawnSync("bash", ["-n", macosPresetSeedSh], { encoding: "utf8" });
  assert.equal(macPresetSyntax.status, 0, macPresetSyntax.stderr);
  const pkgSyntax = spawnSync("bash", ["-n", packagePkgSh], { encoding: "utf8" });
  assert.equal(pkgSyntax.status, 0, pkgSyntax.stderr);
});

test("macOS postinstall keeps the previous app if copying or activating an upgrade fails", { skip: process.platform === "win32" }, (t) => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "hoxi-pkg-test-"));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));
  // Run the bundled postinstall logic with temporary paths and fake macOS tools.
  const src = fs.readFileSync(packagePkgSh, "utf8");
  const body = src.match(/TARGET_APP="\/Applications\/Hoxi\.app"\n([\s\S]*?)\nCONSOLE_USER=/)?.[1];
  assert.ok(body);
  assert.doesNotMatch(body, /\/Applications\/|\/Library\//);
  const script = `set -euo pipefail
STAGE_DIR="$PWD/installer staging"
TARGET_APP="$PWD/apps/Hoxi.app"
read_version() { cat "$3"; }
ditto() {
  cp -R "$1" "$2"
  if [[ "$FAIL_AT" == copy ]]; then return 17; fi
}
mv() {
  if [[ "$2" == "$TARGET_APP" ]]; then
    if [[ "$FAIL_AT" == rollback ]]; then return 19; fi
    if [[ "$FAIL_AT" == activate && "$1" != */previous.app ]]; then return 18; fi
  fi
  command mv "$@"
}
${body.replaceAll("/usr/libexec/PlistBuddy", "read_version")}`;
  const run = (name, installed, failAt, expected) => {
    const cwd = path.join(root, name);
    const apps = path.join(cwd, "apps");
    const stage = path.join(cwd, "installer staging");
    const installFixture = (dir, version) => {
      const contents = path.join(dir, "Hoxi.app/Contents");
      fs.mkdirSync(contents, { recursive: true });
      fs.writeFileSync(path.join(contents, "Info.plist"), version);
    };
    fs.mkdirSync(apps, { recursive: true });
    installFixture(stage, "2");
    if (installed) installFixture(apps, installed);
    const res = spawnSync("bash", ["-c", script], { cwd, encoding: "utf8", env: { ...process.env, FAIL_AT: failAt } });
    assert.equal(res.status === 0, !failAt, name + " " + res.stderr);
    assert.ok(!fs.existsSync(stage));
    if (failAt === "rollback") {
      const backup = path.join(apps, fs.readdirSync(apps)[0], "previous.app");
      assert.equal(fs.readFileSync(path.join(backup, "Contents/Info.plist"), "utf8"), installed);
      assert.match(res.stderr, /previous\.app/);
      return;
    }
    assert.deepEqual(fs.readdirSync(apps), ["Hoxi.app"], name);
    assert.equal(fs.readFileSync(path.join(apps, "Hoxi.app/Contents/Info.plist"), "utf8"), expected);
  };
  run("clean install", "", "", "2");
  run("upgrade", "1", "", "2");
  run("no downgrade", "3", "", "3");
  run("copy failure", "1", "copy", "1");
  run("rename failure", "1", "activate", "1");
  run("rollback failure", "1", "rollback");
});

test("install.sh installs Linux bundle, enforces official SHA-256 over tampered mirrors, and uninstalls cleanly", { skip: process.platform === "win32" }, (t) => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "hoxi-install-sh-test-"));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));

  const pkgSrc = path.join(root, "pkg-src");
  fs.mkdirSync(pkgSrc, { recursive: true });
  fs.writeFileSync(path.join(pkgSrc, "Hoxi"), "#!/usr/bin/env sh\necho hoxi-0.7.0\n", { mode: 0o755 });
  fs.writeFileSync(
    path.join(pkgSrc, "hoxi.desktop"),
    "[Desktop Entry]\nType=Application\nName=Hoxi\nExec=Hoxi %U\nIcon=hoxi\n"
  );
  fs.writeFileSync(path.join(pkgSrc, "hoxi.png"), "PNGDATA");

  const apiDir = path.join(root, "api/repos/hoxiai/hoxi/releases");
  const officialDir = path.join(root, "official/v0.7.0");
  const validMirrorDir = path.join(root, "mirror-valid/v0.7.0");
  const tamperedMirrorDir = path.join(root, "mirror-tampered/v0.7.0");
  const emptyMirrorDir = path.join(root, "mirror-missing");
  for (const d of [apiDir, officialDir, validMirrorDir, tamperedMirrorDir, emptyMirrorDir]) {
    fs.mkdirSync(d, { recursive: true });
  }

  const assetName = "Hoxi-0.7.0-linux-amd64.tar.gz";
  const officialTar = path.join(officialDir, assetName);
  const tarRes = spawnSync("tar", ["-czf", officialTar, "-C", pkgSrc, "Hoxi", "hoxi.desktop", "hoxi.png"], {
    encoding: "utf8",
  });
  assert.equal(tarRes.status, 0, tarRes.stderr);

  const officialSha = crypto.createHash("sha256").update(fs.readFileSync(officialTar)).digest("hex");
  fs.writeFileSync(path.join(officialDir, `${assetName}.sha256`), `${officialSha}  ${assetName}\n`);
  fs.writeFileSync(path.join(apiDir, "latest"), JSON.stringify({ tag_name: "v0.7.0" }));

  // Mirror directories: even if a malicious mirror puts a forged .sha256 file beside a tampered binary,
  // install.sh must fetch .sha256 exclusively from officialDir and reject tamperedMirrorDir!
  fs.copyFileSync(officialTar, path.join(validMirrorDir, assetName));
  fs.writeFileSync(path.join(tamperedMirrorDir, assetName), "tampered-binary-bytes");
  const forgedSha = crypto.createHash("sha256").update("tampered-binary-bytes").digest("hex");
  fs.writeFileSync(path.join(tamperedMirrorDir, `${assetName}.sha256`), `${forgedSha}  ${assetName}\n`);

  const apiBaseUrl = pathToFileURL(path.join(root, "api")).href;
  const releaseBaseUrl = pathToFileURL(path.join(root, "official")).href;

  const fakeHome = path.join(root, "home");
  const installDir = path.join(fakeHome, ".local/share/hoxi");
  const binDir = path.join(fakeHome, ".local/bin");
  const hoxiState = path.join(fakeHome, ".hoxi");
  fs.mkdirSync(hoxiState, { recursive: true });
  fs.writeFileSync(path.join(hoxiState, "models.json"), '{"kept":true}\n');

  const runInstaller = (args, extraEnv = {}) =>
    spawnSync("sh", [installSh, ...args], {
      encoding: "utf8",
      env: {
        ...process.env,
        HOME: fakeHome,
        XDG_DATA_HOME: path.join(fakeHome, ".local/share"),
        HOXI_HOME: hoxiState,
        HOXI_INSTALL_OS_OVERRIDE: "Linux",
        HOXI_INSTALL_ARCH_OVERRIDE: "x86_64",
        HOXI_INSTALL_API_BASE: apiBaseUrl,
        HOXI_INSTALL_RELEASE_BASE: releaseBaseUrl,
        HOXI_INSTALL_TEST_FILE_URL: "1",
        DISPLAY: "",
        WAYLAND_DISPLAY: "",
        ...extraEnv,
      },
    });

  // 1. Rejects malformed version strings immediately.
  for (const badVer of ["0.7", "0.7.0-rc1", "v0.7.x"]) {
    const bad = runInstaller(["--version", badVer]);
    assert.notEqual(bad.status, 0);
  }

  // 2. Tampered mirror binary MUST fail closed against the official SHA-256 (ignoring forged mirror .sha256).
  const tampered = runInstaller([
    "--install-dir",
    installDir,
    "--bin-dir",
    binDir,
    "--mirror",
    pathToFileURL(path.join(root, "mirror-tampered")).href,
  ]);
  assert.notEqual(tampered.status, 0);
  assert.match(tampered.stderr, /SHA-256 checksum mismatch/);
  assert.equal(fs.existsSync(path.join(installDir, "Hoxi")), false);

  // 3. Valid mirror install succeeds; headless Linux prints `host start` hint.
  const headlessOk = runInstaller([
    "--install-dir",
    installDir,
    "--bin-dir",
    binDir,
    "--mirror",
    pathToFileURL(path.join(root, "mirror-valid")).href,
  ]);
  assert.equal(headlessOk.status, 0, headlessOk.stderr);
  assert.match(headlessOk.stdout, /host start/);
  assert.equal(fs.existsSync(path.join(installDir, "Hoxi")), true);
  assert.equal(fs.lstatSync(path.join(binDir, "hoxi")).isSymbolicLink(), true);

  // 4. Failing mirror automatically falls back to official origin; desktop session writes XDG .desktop entry.
  const desktopOk = runInstaller(
    [
      "--install-dir",
      installDir,
      "--bin-dir",
      binDir,
      "--mirror",
      pathToFileURL(emptyMirrorDir).href,
    ],
    { DISPLAY: ":0" }
  );
  assert.equal(desktopOk.status, 0, desktopOk.stderr);
  const desktopEntryPath = path.join(fakeHome, ".local/share/applications/hoxi.desktop");
  assert.equal(fs.existsSync(desktopEntryPath), true);
  assert.match(fs.readFileSync(desktopEntryPath, "utf8"), /Exec=".*\/Hoxi" %U/);

  // 4b. --app / --app-tab reject invalid values and write strict hoxi.channel-seed/v1 when valid.
  for (const badArgs of [
    ["--app", "general"],
    ["--app", "../evil"],
    ["--app", "bad__id"],
    ["--app", "cutark", "--app-tab", "a/b"],
  ]) {
    const badRes = runInstaller(["--install-dir", installDir, "--bin-dir", binDir, ...badArgs]);
    assert.notEqual(badRes.status, 0, `expected invalid args ${badArgs.join(" ")} to fail`);
  }

  const presetOk = runInstaller([
    "--install-dir",
    installDir,
    "--bin-dir",
    binDir,
    "--mirror",
    pathToFileURL(path.join(root, "mirror-valid")).href,
    "--app",
    "CutArk",
    "--app-tab",
    "studio",
  ]);
  assert.equal(presetOk.status, 0, presetOk.stderr);
  const seedFile = path.join(hoxiState, "work/channel-seed.json");
  assert.equal(fs.existsSync(seedFile), true);
  assert.deepEqual(JSON.parse(fs.readFileSync(seedFile, "utf8")), {
    schemaVersion: "hoxi.channel-seed/v1",
    channelId: "cutark",
    defaultSurface: "work",
    defaultAppId: "cutark",
    defaultTab: "studio",
    skipOnboarding: true,
    shellMode: "app-focused",
  });

  // 5. --uninstall removes bundle, desktop entry, and CLI symlink while preserving ~/.hoxi.
  const uninst = runInstaller(["--uninstall", "--install-dir", installDir, "--bin-dir", binDir]);
  assert.equal(uninst.status, 0, uninst.stderr);
  assert.equal(fs.existsSync(installDir), false);
  assert.equal(fs.existsSync(desktopEntryPath), false);
  assert.equal(fs.existsSync(path.join(binDir, "hoxi")), false);
  assert.equal(fs.existsSync(path.join(hoxiState, "models.json")), true);

  // 6. --uninstall --purge also removes ~/.hoxi.
  const purge = runInstaller(["--uninstall", "--purge", "--install-dir", installDir, "--bin-dir", binDir]);
  assert.equal(purge.status, 0, purge.stderr);
  assert.equal(fs.existsSync(hoxiState), false);
});

test("macos-preset-seed.sh extracts preset app safely from filenames and kMDItemWhereFroms", { skip: process.platform !== "darwin" }, (t) => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "hoxi-macos-preset-test-"));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));

  const runSeed = (pkgPath) => {
    const workDir = fs.mkdtempSync(path.join(root, "work-"));
    const res = spawnSync("bash", [macosPresetSeedSh, pkgPath, workDir], { encoding: "utf8" });
    assert.equal(res.status, 0, res.stderr);
    const seedPath = path.join(workDir, "channel-seed.json");
    return fs.existsSync(seedPath) ? JSON.parse(fs.readFileSync(seedPath, "utf8")) : null;
  };

  // Plain installer filename writes no channel seed.
  assert.equal(runSeed(path.join(root, "Hoxi-0.8.2-darwin-arm64.pkg")), null);

  // Directory name carrying a fake tag is ignored (basename only).
  const fakeDir = path.join(root, "__app-evil__");
  fs.mkdirSync(fakeDir, { recursive: true });
  assert.equal(runSeed(path.join(fakeDir, "Hoxi-0.8.2-darwin-arm64.pkg")), null);

  // Standard app-only tag + Safari/Chrome duplicate suffixes.
  for (const name of [
    "Hoxi-0.8.2-darwin-arm64__app-cutark__.pkg",
    "Hoxi-0.8.2-darwin-arm64__app-cutark__-1.pkg",
    "Hoxi-0.8.2-darwin-arm64__app-cutark__ 2.pkg",
    "Hoxi-0.8.2-darwin-arm64__app-cutark__ (1).pkg",
    "Hoxi-0.8.2-darwin-arm64__app-cutark__ (1)__tab-evil__.pkg",
  ]) {
    assert.deepEqual(runSeed(path.join(root, name)), {
      schemaVersion: "hoxi.channel-seed/v1",
      channelId: "cutark",
      defaultSurface: "work",
      defaultAppId: "cutark",
      skipOnboarding: true,
      shellMode: "app-focused",
    }, `failed on ${name}`);
  }

  // App + tab (preserves tab case, normalizes app lowercase, survives duplicate suffix).
  assert.deepEqual(
    runSeed(path.join(root, "Hoxi-0.8.2-darwin-arm64__APP-CutArk__tab-MyStudio__-1.pkg")),
    {
      schemaVersion: "hoxi.channel-seed/v1",
      channelId: "cutark",
      defaultSurface: "work",
      defaultAppId: "cutark",
      defaultTab: "MyStudio",
      skipOnboarding: true,
      shellMode: "app-focused",
    }
  );

  // Invalid or reserved app IDs fail closed.
  for (const badName of [
    "Hoxi-0.8.2__app-general__.pkg",
    "Hoxi-0.8.2__app-bad..id__.pkg",
    "Hoxi-0.8.2__app--leading__.pkg",
    "Hoxi-0.8.2__app-unclosed.pkg",
  ]) {
    assert.equal(runSeed(path.join(root, badName)), null, `expected reject on ${badName}`);
  }

  // Invalid tab is dropped while keeping a valid app ID.
  assert.deepEqual(
    runSeed(path.join(root, "Hoxi-0.8.2__app-cutark__tab-bad..tab__.pkg")),
    {
      schemaVersion: "hoxi.channel-seed/v1",
      channelId: "cutark",
      defaultSurface: "work",
      defaultAppId: "cutark",
      skipOnboarding: true,
      shellMode: "app-focused",
    }
  );

  // Fallback: kMDItemWhereFroms xattr with official HTTPS URL.
  const attachWhereFroms = (filePath, urls) => {
    fs.writeFileSync(filePath, "fake-pkg");
    const binPlist = spawnSync("plutil", ["-convert", "binary1", "-o", "-", "-"], {
      input: JSON.stringify(urls),
      encoding: null,
    });
    assert.equal(binPlist.status, 0);
    const hex = binPlist.stdout.toString("hex");
    const setAttr = spawnSync("xattr", ["-wx", "com.apple.metadata:kMDItemWhereFroms", hex, filePath], { encoding: "utf8" });
    assert.equal(setAttr.status, 0, setAttr.stderr);
  };

  const wfOfficial = path.join(root, "Hoxi-0.8.2-wherefroms-ok.pkg");
  attachWhereFroms(wfOfficial, ["https://hoxi.ai/api/hoxi/download?platform=mac-arm64&app=cutark&tab=studio"]);
  assert.deepEqual(runSeed(wfOfficial), {
    schemaVersion: "hoxi.channel-seed/v1",
    channelId: "cutark",
    defaultSurface: "work",
    defaultAppId: "cutark",
    defaultTab: "studio",
    skipOnboarding: true,
    shellMode: "app-focused",
  });

  // Untrusted host, HTTP, credentials, and non-default port in kMDItemWhereFroms are rejected.
  for (const [idx, badUrl] of [
    "http://hoxi.ai/api/hoxi/download?app=cutark",
    "https://evil.example/api/hoxi/download?app=cutark",
    "https://hoxi.ai.evil.example/download?app=cutark",
    "https://user@hoxi.ai/api/hoxi/download?app=cutark",
    "https://hoxi.ai:8443/api/hoxi/download?app=cutark",
    "https://hoxi.ai/api/hoxi/download?app=general",
  ].entries()) {
    const p = path.join(root, `Hoxi-0.8.2-wherefroms-bad-${idx}.pkg`);
    attachWhereFroms(p, [badUrl]);
    assert.equal(runSeed(p), null, `expected reject on ${badUrl}`);
  }

  // Refuses to write into a symlinked work directory.
  const realTarget = fs.mkdtempSync(path.join(root, "real-target-"));
  const symlinkWorkDir = path.join(root, "symlink-work");
  fs.symlinkSync(realTarget, symlinkWorkDir);
  const symRes = spawnSync("bash", [macosPresetSeedSh, path.join(root, "Hoxi-0.8.2__app-cutark__.pkg"), symlinkWorkDir], { encoding: "utf8" });
  assert.equal(symRes.status, 0);
  assert.equal(fs.existsSync(path.join(realTarget, "channel-seed.json")), false);
});
