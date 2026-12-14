"""Offline fixtures for the public-source and built-edition gates."""
import json
from pathlib import Path
import runpy
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import patch


gate = SimpleNamespace(**runpy.run_path(str(Path(__file__).with_name('check-oss-hygiene.py'))))


class PublicSourceTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)

    def test_source_archive_without_git_metadata(self):
        (self.root / 'safe.md').write_text('Public source')
        self.assertEqual(gate.scan_repo(self.root), (1, []))
        (self.root / 'lib').mkdir()
        (self.root / 'lib/go.mod').write_text('module example.org/extra')
        (self.root / 'bad.go').write_bytes(b'\xff')
        _, errors = gate.scan_repo(self.root)
        self.assertTrue(any('lib/go.mod:' in e for e in errors))
        self.assertTrue(any('bad.go:' in e for e in errors))

    def test_links_and_unmaterialized_gitlinks_are_rejected(self):
        # Use index modes, including a symlink checked out as text on Windows.
        (self.root / 'ref.txt').write_text('../outside')
        result = SimpleNamespace(stdout=b'120000 abc 0\tref.txt\x00160000 def 0\tunavailable\x00')
        (self.root / '.git').mkdir()
        with patch('subprocess.run', return_value=result):
            _, errors = gate.scan_repo(self.root)
        for name in ('ref.txt', 'unavailable'):
            self.assertTrue(any(e.startswith(name + ':') for e in errors))

    def test_entry_docs_use_public_paths(self):
        files = {'internal/agentcli/client.go', 'go.mod'}
        valid = '[CLI](internal/agentcli/) [SDK](https://github.com/hoxiai/hoxi-agent) [pin](go.mod#L1)'
        self.assertFalse(gate.check_docs('SECURITY.md', valid, files))
        for bad in ('`internal/agent`', '[old](internal/agent/retry.go)', '[link](../sibling)'):
            self.assertTrue(gate.check_docs('SECURITY.md', bad, files))

    def test_registry_packages_only(self):
        entry = {'resolved': 'https://registry.npmjs.org/mod/-/mod-1.0.0.tgz', 'integrity': 'sha512-' + 'A'*86 + '=='}

        def check(item):
            return gate.check_web_lock(json.dumps({'packages': {'': {}, 'node_modules/mod': item}}))

        self.assertFalse(check(entry))
        for change in ({'link': True}, {'resolved': 'file:../mod'}, {'integrity': ''},
                       {'resolved': 'https://registry.npmjs.org.example.org/mod.tgz'}):
            self.assertTrue(check({**entry, **change}))

    def test_extension_assets_and_inlined_calls_are_rejected(self):
        (self.root / 'index.html').write_text('<script src="/entry.js"></script>')
        with self.assertRaises(ValueError):
            gate.check_bundle(self.root)
        js = self.root / 'entry.js'
        js.write_text('fetch("/api/hoxi/sessions");fetch("/api/hoxi/authentication")')
        gate.check_bundle(self.root)
        extra = self.root / 'surface-work-core-123.js'
        extra.write_text('export default {}')
        with self.assertRaises(ValueError):
            gate.check_bundle(self.root)
        extra.unlink()
        for marker in ('modeExecuteLabel', '/api/hoxi/auth/status', '/api/hoxi/intake', '/api/hoxi/tools/run',
                       '/api/hoxi/models/pricing', '/api/hoxi/provider/official/models'):
            js.write_text(marker)
            with self.assertRaises(ValueError):
                gate.check_bundle(self.root)


class StandaloneTests(unittest.TestCase):
    def test_only_tagged_public_sdk_is_accepted(self):
        sdk = {'Path': gate.SDK, 'Version': 'v1.2.3'}
        manifest = {'Module': {'Path': gate.HOST}, 'Require': [sdk]}
        self.assertEqual(gate.sdk_version(manifest), sdk['Version'])
        for change in ({'Replace': [{'New': {'Path': '../sdk'}}]}, {'Require': []},
                       {'Require': [sdk, {'Path': gate.HOST + '/internal/extra'}]},
                       {'Require': [{**sdk, 'Indirect': True}]}, {'Require': [{**sdk, 'Version': 'main'}]}):
            with self.assertRaises(ValueError):
                gate.sdk_version({**manifest, **change})

    def test_resolved_modules_cannot_drift_or_be_substituted(self):
        sdk = f'{gate.SDK}/agent|{gate.SDK}|v1.2.3|'
        gate.check_graph(sdk + f'\n{gate.HOST}/internal/workspace|{gate.HOST}||', 'v1.2.3')
        for graph in ('', sdk + 'replacement', sdk.replace('v1.2.3', 'v2.0.0'),
                      sdk + f'\nextra|{gate.HOST}/extra|v1.0.0|'):
            with self.assertRaises(ValueError):
                gate.check_graph(graph, 'v1.2.3')

    def test_a_green_package_does_not_substitute_for_required_test_passes(self):
        names = sorted(gate.REQUIRED_TESTS)
        self.assertTrue(names)
        passed = [json.dumps({'Action': 'pass', 'Test': n}) for n in names]
        gate.check_test_results('\n'.join(passed))
        for event in ({'Action': 'pass'}, {'Action': 'skip', 'Test': names[-1]}):
            with self.assertRaises(ValueError):
                gate.check_test_results('\n'.join(passed[:-1] + [json.dumps(event)]))


if __name__ == '__main__':
    unittest.main(verbosity=2)
