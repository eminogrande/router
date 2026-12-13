"""Offline bootstrap checks with a synthetic host and public files."""

import unittest
from io import StringIO
from pathlib import Path
from unittest.mock import Mock, patch
import tempfile

from deploy.nuri import activate as a


TAG, SHA = '402-v1.2.3', 'a1' * 20
PRIVATE = 'synthetic-private-marker'
ENV_FILE = Path(PRIVATE) / 'host.env'
FILES = {'release.py': b'# public', 'nuri-router-release.service': b'[Service]',
         'nuri-router-release.timer': b'[Timer]'}


class InstallTest(unittest.TestCase):
    def test_timer_only_starts_after_successful_pinned_cutover(self):
        with tempfile.TemporaryDirectory() as d:
            root = Path(d)
            public = {name: data.decode() for name, data in FILES.items()}
            calls = []

            def command(*args, **kwargs):
                calls.append(args)
                if '--first' in args and offline:
                    raise RuntimeError('preflight failed')
                return b''

            with (patch.object(a, 'LIB', root/'lib'), patch.object(a, 'UNITS', root),
                  patch.object(a, 'CONF', root/'conf'), patch.object(a, 'trusted', return_value=True),
                  patch.object(a, 'run', command), patch.object(a, 'verifier', return_value=b'public'),
                  patch.dict(a.os.environ, {}, clear=True), patch.object(a.os, 'umask')):
                offline = True
                with self.assertRaises(RuntimeError):
                    a.install(TAG, SHA, public, ENV_FILE)
                self.assertFalse(any('enable' in cmd for cmd in calls))
                offline = False
                a.install(TAG, SHA, public, ENV_FILE)
                self.assertEqual(calls[-3][-4:], ('--first', TAG, '--commit', SHA))
                self.assertIn('enable', calls[-2])
                self.assertIn('is-active', calls[-1])
                self.assertEqual((root/'conf').read_text(), f'NURI_ENV_FILE={ENV_FILE}\n')

    def test_private_cli_pinned_in_service(self):
        service = Path(__file__).with_name('nuri-router-release.service').read_text()
        self.assertIn('PATH=/usr/local/libexec/nuri-router-tools:', service)
        with patch.object(a, 'run', return_value=b'not the verified binary'):
            with self.assertRaises(RuntimeError):
                a.verifier()


class ActivateTest(unittest.TestCase):
    def setUp(self):
        self.inspect = Mock(return_value=(ENV_FILE, True))
        self.install = Mock()
        self.output = StringIO()
        for p in (patch.object(a, 'inspect_host', self.inspect), patch.object(a, 'install', self.install),
                  patch.multiple('sys', stdout=self.output, stderr=self.output)):
            p.start()
            self.addCleanup(p.stop)

    def tearDown(self):
        self.assertNotIn(PRIVATE, self.output.getvalue())

    def test_check_only_even_when_ready(self):
        a.bootstrap(TAG, SHA, False, FILES)
        self.inspect.assert_called_once_with(TAG, SHA)
        self.install.assert_not_called()

    def test_apply_uses_inspected_environment_once(self):
        a.bootstrap(TAG, SHA, True, FILES)
        self.inspect.assert_called_once_with(TAG, SHA)
        self.install.assert_called_once_with(TAG, SHA, FILES, ENV_FILE)

    def test_missing_approvals_warn_on_check_only(self):
        self.inspect.return_value = (ENV_FILE, False)
        a.bootstrap(TAG, SHA, False, FILES)
        self.install.assert_not_called()
        self.assertIn('CodeFast approvals; free chat will remain paused', self.output.getvalue())

    def test_missing_approvals_warn_on_explicit_install(self):
        self.inspect.return_value = (ENV_FILE, False)
        a.bootstrap(TAG, SHA, True, FILES)
        self.install.assert_called_once_with(TAG, SHA, FILES, ENV_FILE)
        self.assertIn('CodeFast approvals; free chat will remain paused', self.output.getvalue())

    def test_failed_inspection_blocks_apply(self):
        self.inspect.side_effect = RuntimeError('inspection failed')
        with self.assertRaises(RuntimeError):
            a.bootstrap(TAG, SHA, True, FILES)
        self.install.assert_not_called()

    def test_invalid_release_never_installs(self):
        for tag, sha in [('v1.2.3', SHA), ('402-v1.2', SHA), ('402-v01.2.3', SHA),
                         (TAG + '-rc1', SHA), (TAG + '\n', SHA), (TAG, SHA.upper()),
                         (TAG, SHA[:-1]), (TAG, SHA + '0'), (TAG, 'g' * 40)]:
            with self.subTest(tag=tag, sha=sha), self.assertRaises(RuntimeError):
                a.bootstrap(tag, sha, True, FILES)
        self.install.assert_not_called()

    def test_sponsor_requires_independent_exact_https_approvals(self):
        self.assertIs(a.approvals({}), True)
        url = 'https://gateway.invalid/v1'
        env = dict(ROUTER_FREE_CHAT_KEY='synthetic-sponsor',
                   OPENAI_GATEWAY_BASE_URL=url, OPENAI_GATEWAY_TOKEN=PRIVATE)
        self.assertIs(a.approvals(env), False)
        env.update(ROUTER_FREE_CHAT_CODEFAST_BASE_URL=url, ROUTER_FREE_CHAT_CODEFAST_TOKEN=PRIVATE)
        self.assertIs(a.approvals(env), True)
        for suffix, mismatch in [('BASE_URL', 'https://other.invalid/v1'), ('TOKEN', 'other')]:
            pin, gateway = 'ROUTER_FREE_CHAT_CODEFAST_' + suffix, 'OPENAI_GATEWAY_' + suffix
            with self.subTest(field=suffix):
                for key in (pin, gateway):
                    missing = env.copy()
                    del missing[key]
                    self.assertIs(a.approvals(missing), False)
                self.assertIs(a.approvals({**env, pin: mismatch}), False)
                for invalid in ('', ' \t', env[pin] + ' '):
                    self.assertIs(a.approvals({**env, pin: invalid, gateway: invalid}), False)
        for invalid in ('http://gateway.invalid/v1', 'https://[broken', 'https://gateway.invalid:bad'):
            with self.subTest(url=invalid):
                env.update(OPENAI_GATEWAY_BASE_URL=invalid, ROUTER_FREE_CHAT_CODEFAST_BASE_URL=invalid)
                self.assertIs(a.approvals(env), False)
