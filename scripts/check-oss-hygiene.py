#!/usr/bin/env python3
"""Verify open-source repository hygiene across tracked files.

Ensures no local credentials, signing material, private workspace wiring,
internal commercial workflows, or hardcoded personal home paths are tracked
in the public repository.

Usage:
  python3 scripts/check-oss-hygiene.py [--dir <source archive> | --standalone]

The default check is static. --standalone runs Go tests against this checkout
and checks its built web assets. Never execute a project supplied via --dir.
"""
from __future__ import annotations

import argparse
import json
import os
from pathlib import Path
import posixpath
import re
import subprocess
import sys

FORBIDDEN_DIR_PREFIXES = (
    '.ai/',
    'work/',
    'client/',
    'site/',
    'site-cn/',
    '.agents/',
    '.claude/',
    '.opencode/',
    '.maintainer/',
    'mobile/',
    'web/dist/',
    'build/bin/',
    'internal/agent/',
    'internal/leaderboard/',
    'internal/tools/',
    'internal/skills/defaults/tools/',
    '.hoxi/skills/tools/',
    'tools/agenteval/',
    'tools/tokenaudit/',
)

FORBIDDEN_EXACT_PATHS = {
    '.gitmodules',
    'verify.sh',
    'go.work',
    'go.work.sum',
    'internal/app/work_bridge.go',
    'web/src/components/layout/useraccountmenu.tsx',
    'web/src/components/settings/accountsettingstab.tsx',
    'web/src/components/models/officialchanneltab.tsx',
    '.github/workflows/release.yml',
    '.github/workflows/release-cross-platform.yml',
    '.github/workflows/ci-work-integration.yml',
    'scripts/ai-release.sh',
    'scripts/export-opensource.sh',
    'scripts/release-publisher.mjs',
    'scripts/setup-notary-profile.sh',
    'scripts/sync-release-locales.mjs',
    'scripts/upload-cdn.mjs',
}

FORBIDDEN_PATH_RES = (
    re.compile(r'^scripts/publish-[^/]+\.mjs$'),
    re.compile(r'(^|.*/)node_modules/'),
    re.compile(r'^.+/go\.mod$'),
)

SECRET_SUFFIXES = (
    '.jks',
    '.keystore',
    '.p12',
    '.pfx',
    '.pem',
    '.key',
    '.p8',
    '.mobileprovision',
    '.cer',
)

SECRET_FILENAMES = {
    'key.properties',
    'local.properties',
    'GoogleService-Info.plist',
    'google-services.json',
}

TEXT_EXTS = {
    '.go', '.mod', '.ts', '.tsx', '.js', '.mjs', '.cjs', '.json', '.md',
    '.yml', '.yaml', '.sh', '.ps1', '.nsi', '.nsh', '.desktop', '.plist',
    '.entitlements', '.dart', '.arb', '.swift', '.kt', '.java', '.m', '.mm',
    '.h', '.cc', '.cpp', '.xml', '.gradle', '.kts', '.pbxproj', '.html', '.css',
    '.py',
}

PRIVATE_KEY_HEADER_RE = re.compile(
    r'-----BEGIN (?:RSA |EC |DSA |OPENSSH |ENCRYPTED )?PRIVATE KEY-----'
)

PERSONAL_HOME_RE = re.compile(
    r'(?:/Users/|C:(?:\\|/)Users(?:\\|/))([A-Za-z0-9._-]+)(?:/|\\)'
)

ALLOWED_PLACEHOLDER_USERS = {
    'alice', 'bob', 'charlie', 'dev', 'developer', 'example', 'me',
    'name', 'runner', 'shared', 'test', 'u', 'user', 'username',
    'you', 'yourname',
}


def is_test_or_fixture(rel: str) -> bool:
    lower = rel.lower()
    base = Path(rel).name.lower()
    return (
        '_test.' in base
        or '.test.' in base
        or '/__tests__/' in lower
        or '/testdata/' in lower
        or lower.startswith('examples/')
        or lower.endswith('.cases.json')
    )


ENTRY_DOCS = {'README.md', 'README.zh-CN.md', 'CONTRIBUTING.md', 'SECURITY.md', 'DEVELOPMENT.md'}
RETIRED_AGENT = re.compile(r'(?<![\w-])internal/agent(?![\w-])')
LOCAL_LINK = re.compile(r'\]\((?![a-zA-Z]+:)([^\s)#?]+)')


def check_docs(rel: str, content: str, files: set[str]) -> list[str]:
    issues = []
    for number, line in enumerate(content.splitlines(), 1):
        if RETIRED_AGENT.search(line):
            issues.append(f'{rel}:{number}: retired agent path; refer to the public SDK or gateway bridge')
        for link in LOCAL_LINK.findall(line):
            path = posixpath.normpath(link)
            if path not in files and not any(f.startswith(path + '/') for f in files):
                issues.append(f'{rel}:{number}: local documentation link is not in the public tree')
    return issues


def check_web_lock(content: str) -> list[str]:
    try:
        packages = json.loads(content)['packages']
        if not isinstance(packages, dict) or '' not in packages or len(packages) < 2:
            raise ValueError
        for name, entry in packages.items():
            if not name:
                continue
            if (not name.startswith('node_modules/') or '..' in name.split('/') or entry.get('link')
                    or not entry.get('resolved', '').startswith('https://registry.npmjs.org/')
                    or not re.fullmatch(r'sha512-[A-Za-z0-9+/]{86}==', entry.get('integrity', ''))):
                return ['web/package-lock.json: require integrity-pinned public npm packages, not links or private sources']
    except (ValueError, KeyError, AttributeError, TypeError):
        return ['web/package-lock.json: invalid npm package lock']
    return []


def list_candidate_files(root: Path, use_git: bool) -> dict[str, str]:
    files = {}
    if use_git and (root / '.git').exists():
        res = subprocess.run(
            ['git', '-C', str(root), 'ls-files', '--stage', '-z'],
            capture_output=True,
            check=True,
        )
        for record in os.fsdecode(res.stdout).split('\0'):
            if record:
                metadata, path = record.split('\t', 1)
                files[path] = metadata.split()[0]
        return files

    for cur_root, dirs, filenames in os.walk(root, followlinks=False):
        dirs[:] = sorted(d for d in dirs if d != '.git')
        rel_dir = Path(cur_root).relative_to(root)
        for fn in filenames + [d for d in dirs if (Path(cur_root) / d).is_symlink()]:
            files[(rel_dir / fn).as_posix()] = ''
    return files


def scan_repo(root: Path, use_git: bool = True) -> tuple[int, list[str]]:
    violations: list[str] = []
    scanned_text = 0

    candidates = list_candidate_files(root, use_git)
    files = set(candidates)
    if 'go.mod' in files or 'README.md' in files:
        required = ENTRY_DOCS | {'go.mod', 'go.sum', 'LICENSE', 'NOTICE', 'web/package.json', 'web/package-lock.json'}
        for missing in sorted(required - files):
            violations.append(f'{missing}: missing required public file')

    for rel, mode in sorted(candidates.items()):
        p = root / rel
        # A gitlink appears as a directory name with no trailing slash.
        name = rel.lower()
        if name in FORBIDDEN_EXACT_PATHS or (name + '/').startswith(FORBIDDEN_DIR_PREFIXES):
            violations.append(f'{rel}: forbidden private or workspace-local path is tracked')
            continue
        if any(rx.match(name) for rx in FORBIDDEN_PATH_RES):
            violations.append(f'{rel}: forbidden script, generated dependency or nested module')
            continue

        if (mode in ('120000', '160000') or p.is_symlink()
                or any((root / parent).is_symlink() for parent in Path(rel).parents if parent != Path('.'))
                or not p.is_file()):
            violations.append(f'{rel}: expected a regular file, not a link, submodule or missing path')
            continue

        fn = p.name
        lower_fn = fn.lower()
        if (
            fn in SECRET_FILENAMES
            or lower_fn == '.env'
            or (lower_fn.startswith('.env.') and lower_fn != '.env.example')
            or lower_fn.endswith(SECRET_SUFFIXES)
        ):
            violations.append(f'{rel}: secret or local credential file must not be tracked')
            continue

        if p.suffix.lower() not in TEXT_EXTS and fn not in ('LICENSE', 'NOTICE'):
            continue
        try:
            content = p.read_text(encoding='utf-8')
        except (UnicodeDecodeError, OSError):
            violations.append(f'{rel}: cannot scan as UTF-8 text')
            continue

        scanned_text += 1
        if rel in ENTRY_DOCS:
            violations.extend(check_docs(rel, content, files))
        if rel == 'web/package-lock.json':
            violations.extend(check_web_lock(content))
        test_file = is_test_or_fixture(rel)
        for idx, line in enumerate(content.splitlines(), 1):
            if not test_file and PRIVATE_KEY_HEADER_RE.search(line):
                violations.append(f'{rel}:{idx}: private key PEM block detected')
            if not test_file:
                for m in PERSONAL_HOME_RE.finditer(line):
                    user = m.group(1)
                    if user.lower() not in ALLOWED_PLACEHOLDER_USERS:
                        violations.append(
                            f'{rel}:{idx}: hardcoded personal home path for "{user}"'
                        )

    if not scanned_text:
        violations.append('no public text files scanned')
    return scanned_text, violations


HOST = 'github.com/hoxiai/hoxi'
SDK = 'github.com/hoxiai/hoxi-agent'
REQUIRED_TESTS = {
    'TestStandaloneAccountRoutesStayLocalAndDisabled',
    'TestCloudBridgeDispatchRequiresExtensionAndOnlineMode',
    'TestStandaloneIntakeDisabled',
    'TestUnregisteredModelDirectoryCannotFallThroughToProxy',
    'TestExtensionTunnelRelayPolicyIsEmptyInOSSAndSuppliedByExtension',
}


def check_public_module(path: str) -> None:
    if path.lower().startswith('github.com/hoxiai/') and path not in (HOST, SDK):
        raise ValueError('unapproved first-party Go module in standalone build')


def sdk_version(manifest: dict) -> str:
    if manifest['Module']['Path'] != HOST or manifest.get('Replace'):
        raise ValueError('go.mod: expected the public host with no module replacements')
    version = ''
    for dep in manifest.get('Require') or []:
        check_public_module(dep['Path'])
        if dep['Path'] == SDK and not dep.get('Indirect'):
            version = dep['Version']
    if not re.fullmatch(r'v\d+\.\d+\.\d+', version):
        raise ValueError('go.mod: require a direct, tagged public Agent SDK release')
    return version


def check_graph(graph: str, version: str) -> None:
    found_sdk = False
    for row in graph.splitlines():
        package, module, selected, replacement = row.split('|')
        check_public_module(module)
        if replacement:
            raise ValueError('unexpected replacement in standalone dependency graph')
        if package == SDK + '/agent' and module == SDK and selected == version:
            found_sdk = True
    if not found_sdk:
        raise ValueError('entry point does not link the pinned public Agent SDK')


# The extension build uses separate chunks. Also check the emitted JS so
# moving a hosted request into the application chunk cannot hide it.
EXTENSION_REQUEST = re.compile(
    rb'/api/hoxi/(?:auth|provider/official|tools|intake|collab|models/(?:pricing|free-tiers)|gateways/connectable)(?![\w-])'
)


def check_bundle(dist: Path) -> None:
    if dist.is_symlink() or not (dist / 'index.html').is_file():
        raise ValueError('missing production web/dist/index.html; build the public frontend first')
    scripts = 0
    for asset in dist.rglob('*'):
        if asset.is_symlink() or asset.name.startswith('surface-work'):
            raise ValueError('unexpected link or optional extension chunk in web/dist')
        if asset.suffix in ('.js', '.mjs', '.html'):
            content = asset.read_bytes()
            if b'modeExecuteLabel' in content or EXTENSION_REQUEST.search(content):
                raise ValueError(f'{asset.name}: optional extension code or request in standalone frontend')
            if asset.suffix != '.html' and content.strip():
                scripts += 1
    if not scripts:
        raise ValueError('no JavaScript in standalone frontend')
    print(f'Public web bundle: {scripts} scripts checked', flush=True)


def check_test_results(events: str) -> None:
    passed = set()
    for line in events.splitlines():
        event = json.loads(line)
        if event['Action'] == 'output':
            print(event['Output'], end='', flush=True)
        if event['Action'] == 'pass' and 'Test' in event:
            passed.add(event['Test'])
    missing = REQUIRED_TESTS - passed
    if missing:
        raise ValueError('missing or skipped gateway tests: ' + ', '.join(sorted(missing)))


def check_standalone(root: Path) -> None:
    # This mode is for the trusted checkout only, not an arbitrary --dir.
    env = dict(os.environ, GOWORK='off', GOFLAGS='', GIT_TERMINAL_PROMPT='0', GCM_INTERACTIVE='never')
    for key in ('GIT_ASKPASS', 'SSH_ASKPASS', 'GIT_EDITOR'):
        env.pop(key, None)

    def go(*args: str) -> str:
        return subprocess.run(['go', *args], cwd=root, env=env, check=True, text=True,
                              stdout=subprocess.PIPE, timeout=300).stdout

    check_bundle(root / 'web' / 'dist')
    version = sdk_version(json.loads(go('mod', 'edit', '-json')))
    fmt = '{{if .Module}}{{.ImportPath}}|{{.Module.Path}}|{{.Module.Version}}|{{if .Module.Replace}}replacement{{end}}{{end}}'
    for entry in ('.', './cmd/hoxi'):
        print(f'Checking standalone {entry} dependencies against {SDK} {version}', flush=True)
        check_graph(go('list', '-mod=readonly', '-tags=oss', '-deps', '-f', fmt, entry), version)
    print('Checking required gateway behavior without extensions', flush=True)
    pattern = '^(' + '|'.join(sorted(REQUIRED_TESTS)) + ')$'
    result = subprocess.run(['go', 'test', '-mod=readonly', '-tags=oss', '-count=1', '-timeout=90s',
                             '-json', '-run', pattern, './internal/gateway'], cwd=root, env=env,
                            text=True, stdout=subprocess.PIPE, timeout=300)
    check_test_results(result.stdout)
    result.check_returncode()
    print(f'OSS_STANDALONE_OK: desktop, CLI and {len(REQUIRED_TESTS)} required gateway tests')


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    modes = parser.add_mutually_exclusive_group()
    modes.add_argument('--dir', type=Path, help='statically scan a checkout or pristine source archive')
    modes.add_argument('--standalone', action='store_true', help='check built assets, Go modules and runtime isolation')
    args = parser.parse_args()
    target = args.dir.resolve() if args.dir else Path(__file__).resolve().parents[1]

    if not target.is_dir():
        print(f'Target directory does not exist: {target}', file=sys.stderr)
        return 1

    if args.standalone:
        try:
            check_standalone(target)
        except (OSError, ValueError, KeyError, TypeError, subprocess.SubprocessError) as exc:
            print(f'OSS_STANDALONE_FAIL: {exc}', file=sys.stderr)
            return 1
        return 0

    scanned, violations = scan_repo(target)
    if violations:
        print(f'OSS_HYGIENE_FAIL: found {len(violations)} violation(s) in {target}:', file=sys.stderr)
        for item in violations[:30]:
            print(f'  - {item}', file=sys.stderr)
        return 1

    print(f'OSS_HYGIENE_OK: scanned {scanned} tracked text files in {target} (0 violations)')
    return 0


if __name__ == '__main__':
    sys.exit(main())
