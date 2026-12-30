"""Offline release-pull tests. No Docker, credentials, server or network."""

import contextlib
import io
import json
import os
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from deploy.nuri import release


SHA = 'a' * 40
TAG = '402-v0.3.1'
IMAGE = 'sha256:' + 'b' * 64
OLD = 'sha256:' + 'c' * 64
STACK = 'd' * 64
CORE = '9' * 64
ARCHIVE = f'router-linux-amd64-{SHA}.tar.gz'
STACK_COMPOSE = Path('stack') / SHA / 'deploy/nuri/docker-compose.prod.yml'
META = dict(tag_name=TAG, draft=False, prerelease=False,
            assets=[dict(name=n, state='uploaded') for n in (ARCHIVE, ARCHIVE + '.jsonl')])


class ReleaseTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.commands = []
        self.running = OLD
        self.version = 'unknown'
        self.failed = None
        self.overrides = []
        self.tag_reads = 0
        self.compose_reads = 0
        self.compose_files = []
        self.created = []
        self.copied = []
        self.removed = []
        self.stack_mode = 0o644
        self.stack_label = STACK
        self.core_label = CORE
        self.env = {'ROUTER_FREE_CHAT_KEY': 'synthetic', 'SUBSCRIPTION': 'synthetic'}
        self.live = self.env.copy()
        self.report = '{"ready":false,"paused":true}'
        self.meta = META.copy()
        for name, value in (('STATE', self.root), ('run', self.run_command), ('RETRIES', 1)):
            p = patch.object(release, name, value)
            p.start()
            self.addCleanup(p.stop)

    def run_command(self, *args, **kw):
        self.commands.append(args)
        cmd = ' '.join(map(str, args))
        if self.failed and self.failed in cmd:
            raise RuntimeError('synthetic failure')
        if args[0] == 'curl':
            if args[-1].endswith('/releases/latest'):
                return json.dumps(self.meta)
            if '/compare/' in args[-1]:
                return json.dumps({'status': 'identical'})
            if args[-1].endswith('/v1/version'):
                return json.dumps({'commit': self.version})
            return ''
        if args[0] == 'git':
            self.tag_reads += 1
            actual = 'f'*40 if self.failed == 'moved' and self.tag_reads > 1 else SHA
            return f'{actual}\trefs/tags/{TAG}^{{}}'
        if args[0] == 'gh':
            return ''
        self.assertEqual(args[0], 'docker')
        if args[1] == 'ps':
            return 'server-id'
        if args[1:3] == ('container', 'inspect'):
            return json.dumps([{'Image': self.running, 'State': {'Running': True},
                                'Config': {'Env': [f'{k}={v}' for k, v in self.live.items()]},
                                'NetworkSettings': {'Ports': {'8080/tcp': [{'HostIp': '127.0.0.1', 'HostPort': '8080'}]}}}])
        if args[1:3] == ('image', 'inspect'):
            labels = {'io.nuri.router.stack': self.stack_label,
                      'org.opencontainers.image.revision': SHA}
            if self.core_label is not None:
                labels['io.nuri.router.stack.core'] = self.core_label
            return json.dumps([{'Id': IMAGE, 'Os': 'linux', 'Architecture': 'amd64', 'Config': {'Labels': labels}}])
        if args[1] == 'create':
            self.created.append(args[-1])
            return 'stack-id'
        if args[1] == 'cp':
            self.copied.append(args[-2])
            # Docker preserves the image's modes; the updater's umask-0 window must not widen them.
            stack = Path(args[-1])
            compose = stack / 'deploy/nuri'
            compose.mkdir(parents=True)
            compose_file = compose / 'docker-compose.prod.yml'
            compose_file.write_text('name: nuri-router\n')
            for path in (stack, stack / 'deploy', compose):
                os.chmod(path, 0o755)
            os.chmod(compose_file, self.stack_mode)
            return ''
        if args[1] == 'rm':
            self.removed.append(args[-1])
            return ''
        if 'config' in args:
            self.compose_reads += 1
            self.compose_files.append(args[args.index('-f') + 1])
            rendered = {k: v.replace('$', '$$') for k, v in self.env.items()}
            return json.dumps({'services': {'server': {'environment': rendered}}})
        if '/sponsor-preflight' in args:
            if self.failed == 'drift':
                self.env['SUBSCRIPTION'] = 'changed-after-preflight'
            if self.report == '{"ready":false,"paused":true}' and '--allow-paused' not in args:
                raise RuntimeError('strict sponsor preflight failed')
            return self.report
        if 'up' in args:
            self.assertEqual(args[-1], 'server')
            for flag in ('--no-deps', '--no-build', '--force-recreate', 'never'):
                self.assertIn(flag, args)
            self.overrides.append(json.loads(kw['stdin'])['services']['server'])
            rollback = 'rollback' in kw['stdin']
            self.running = OLD if rollback else IMAGE
            self.version = 'unknown' if rollback or self.failed == 'bad-sha' else SHA
        return ''

    def attempts(self):
        return [c for c in self.commands if 'up' in c]

    def test_compose_comes_from_the_release_stack_never_the_checkout(self):
        release.sync(TAG)
        self.assertEqual(self.compose_files, [str(self.root / STACK_COMPOSE)])
        self.assertTrue((self.root / STACK_COMPOSE).is_file())
        self.assertEqual((self.created, self.copied, self.removed),
                         ([f'nuri-router-release:{SHA}'], ['stack-id:/stack'], ['stack-id']))
        order = [next(i for i, c in enumerate(self.commands) if probe in c) for probe in ('load', self.created[0])]
        self.assertEqual(order, sorted(order))
        self.assertNotIn(str(release.ROOT / 'deploy'), repr(self.commands))
        self.assertNotIn(str(release.ENV), self.attempts()[0])
        # An unchanged release reuses the materialized stack without touching Docker for it.
        release.sync(None)
        self.assertEqual(len(self.created), 1)

    def test_local_setting_is_named_and_moved_into_the_environment_file(self):
        self.live['ROUTER_SSE_KEEPALIVE_INTERVAL_SECONDS'] = 'synthetic-5'
        with self.assertRaises(RuntimeError) as refused:
            release.sync(TAG)
        self.assertIn('ROUTER_SSE_KEEPALIVE_INTERVAL_SECONDS', str(refused.exception))
        self.assertNotIn('synthetic-5', str(refused.exception))
        self.assertFalse(self.attempts())
        self.assertFalse((self.root / 'current.json').exists())
        self.env['ROUTER_SSE_KEEPALIVE_INTERVAL_SECONDS'] = 'synthetic-5'
        release.sync(TAG)
        self.assertEqual(self.running, IMAGE)

    def test_retired_setting_is_dropped_and_named_not_refused(self):
        # A release may retire a setting it used to declare (the misspelled
        # ROUTER_PROVIDER_RATE_LIMIT_COOLDOWN_SECONDS, #526). The running
        # container still carries it, whatever the environment file says, and
        # no operator edit can remove it: Compose cannot unset a key and the
        # installed Compose file keeps injecting it. Refusing on it would block
        # the release for good, so the updater drops a retired setting, names
        # it in the journal without its value, and keeps it on the rollback.
        self.live['ROUTER_PROVIDER_RATE_LIMIT_COOLDOWN_SECONDS'] = '120'
        self.env['ROUTER_RATE_LIMIT_COOLDOWN_SECONDS'] = ''
        journal = io.StringIO()
        with contextlib.redirect_stdout(journal):
            release.sync(TAG)
        self.assertEqual(self.running, IMAGE)
        self.assertEqual(len(self.attempts()), 1)
        served = self.overrides[0]['environment']
        self.assertNotIn('ROUTER_PROVIDER_RATE_LIMIT_COOLDOWN_SECONDS', served)
        self.assertEqual(served['ROUTER_RATE_LIMIT_COOLDOWN_SECONDS'], '')
        self.assertIn('ROUTER_PROVIDER_RATE_LIMIT_COOLDOWN_SECONDS', journal.getvalue())
        self.assertNotIn('120', journal.getvalue())

    def test_rollback_restores_a_retired_setting(self):
        # The rollback snapshot is the environment the server ran with, retired
        # settings included: dropping one for the candidate never loses it.
        self.live['ROUTER_PROVIDER_RATE_LIMIT_COOLDOWN_SECONDS'] = '120'
        self.env['ROUTER_RATE_LIMIT_COOLDOWN_SECONDS'] = ''
        self.failed = 'bad-sha'
        with contextlib.redirect_stdout(io.StringIO()), self.assertRaises(RuntimeError):
            release.sync(TAG)
        self.assertEqual(len(self.overrides), 2, 'the candidate, then the rollback')
        self.assertNotIn('ROUTER_PROVIDER_RATE_LIMIT_COOLDOWN_SECONDS', self.overrides[0]['environment'])
        self.assertEqual(self.overrides[1]['environment']['ROUTER_PROVIDER_RATE_LIMIT_COOLDOWN_SECONDS'], '120')
        self.assertEqual(self.running, OLD)

    def test_setting_the_release_never_declared_is_still_refused(self):
        # Retirement is an explicit list; a live setting the release does not
        # declare and did not retire is a private override and still refuses.
        self.live['ROUTER_SYNTHETIC_LOCAL_OVERRIDE'] = 'synthetic'
        with self.assertRaises(RuntimeError) as refused:
            release.sync(TAG)
        self.assertIn('ROUTER_SYNTHETIC_LOCAL_OVERRIDE', str(refused.exception))
        self.assertFalse(self.attempts())

    def test_retired_setting_still_declared_by_the_release_is_not_dropped(self):
        # A name on the retirement list that the release still declares is a
        # value difference like any other; the guard is not an allow-list.
        self.env['ROUTER_PROVIDER_RATE_LIMIT_COOLDOWN_SECONDS'] = 'synthetic-release'
        self.live['ROUTER_PROVIDER_RATE_LIMIT_COOLDOWN_SECONDS'] = 'synthetic-live'
        with self.assertRaises(RuntimeError) as refused:
            release.sync(TAG)
        self.assertIn('ROUTER_PROVIDER_RATE_LIMIT_COOLDOWN_SECONDS', str(refused.exception))
        self.assertNotIn('synthetic', str(refused.exception))
        self.assertFalse(self.attempts())

    def test_unsafe_stack_content_is_refused(self):
        self.stack_mode = 0o666
        with self.assertRaises(RuntimeError) as refused:
            release.sync(TAG)
        self.assertEqual(str(refused.exception), 'unsafe stack content')
        self.assertFalse((self.root / 'stack' / SHA).exists())
        self.assertFalse(self.compose_files)
        self.assertFalse(self.attempts())

    def test_stack_change_needs_explicit_acceptance(self):
        previous = dict(tag='402-v0.3.0', sha='f' * 40, stack='e' * 64, image=OLD)
        (self.root / 'current.json').write_text(json.dumps(previous))
        self.version = previous['sha']
        with self.assertRaises(RuntimeError) as refused:
            release.sync(None)
        self.assertIn('--accept-stack', str(refused.exception))
        self.assertFalse(self.created)
        release.sync(None, None, True)
        self.assertEqual(self.running, IMAGE)
        self.assertEqual(json.loads((self.root / 'current.json').read_text())['stack'], STACK)

    def test_accept_stack_requires_apply(self):
        with patch.object(release.sys, 'argv', ['release.py', '--accept-stack']), self.assertRaises(SystemExit):
            release.main()

    def write_previous(self, **fields):
        previous = dict(tag='402-v0.3.0', sha='f' * 40, stack='e' * 64, core=CORE, image=OLD)
        previous.update(fields)
        (self.root / 'current.json').write_text(json.dumps(previous))
        self.version = previous['sha']
        return previous

    def test_pool_only_stack_change_applies_without_acceptance(self):
        self.write_previous()
        release.sync(None)
        self.assertEqual(self.running, IMAGE)
        state = json.loads((self.root / 'current.json').read_text())
        self.assertEqual((state['stack'], state['core']), (STACK, CORE))
        self.assertEqual(len(self.attempts()), 1)

    def test_compose_migration_or_sidecar_change_still_needs_acceptance(self):
        self.write_previous(core='8' * 64)
        with self.assertRaises(RuntimeError) as refused:
            release.sync(None)
        self.assertIn('--accept-stack', str(refused.exception))
        self.assertFalse(self.created)
        self.assertFalse(self.attempts())

    def test_pool_and_compose_change_refuses_without_acceptance(self):
        self.write_previous(core='8' * 64)
        with self.assertRaises(RuntimeError) as refused:
            release.sync(None)
        self.assertIn('--accept-stack', str(refused.exception))
        self.assertFalse(self.attempts())
        release.sync(None, None, True)
        self.assertEqual(self.running, IMAGE)
        self.assertEqual(json.loads((self.root / 'current.json').read_text())['core'], CORE)

    def test_missing_or_corrupt_core_metadata_needs_acceptance(self):
        cases = [
            ('old state lacks core', dict(core=None), CORE),
            ('old state core is empty', dict(core=''), CORE),
            ('old state core is malformed', dict(core='not-a-fingerprint'), CORE),
            ('candidate core missing', dict(core=CORE), None),
            ('candidate core is malformed', dict(core=CORE), 'not-a-fingerprint'),
            ('candidate and state core both malformed', dict(core='bad'), 'bad'),
        ]
        for label, previous_fields, candidate_core in cases:
            with self.subTest(label=label):
                state = self.root / 'current.json'
                state.unlink(missing_ok=True)
                self.running = OLD
                self.version = 'unknown'
                self.core_label = candidate_core
                previous = dict(tag='402-v0.3.0', sha='f' * 40, stack='e' * 64, image=OLD)
                if 'core' in previous_fields and previous_fields['core'] is not None:
                    previous['core'] = previous_fields['core']
                state.write_text(json.dumps(previous))
                self.version = previous['sha']
                created = len(self.created)
                attempts = len(self.attempts())
                with self.assertRaises(RuntimeError) as refused:
                    release.sync(None)
                self.assertIn('--accept-stack', str(refused.exception))
                self.assertEqual(len(self.created), created)
                self.assertEqual(len(self.attempts()), attempts)

    def test_accepting_old_state_records_core_fingerprint(self):
        previous = dict(tag='402-v0.3.0', sha='f' * 40, stack='e' * 64, image=OLD)
        (self.root / 'current.json').write_text(json.dumps(previous))
        self.version = previous['sha']
        release.sync(None, None, True)
        self.assertEqual(self.running, IMAGE)
        state = json.loads((self.root / 'current.json').read_text())
        self.assertEqual((state['stack'], state['core']), (STACK, CORE))

    def test_verified_first_install_then_noop(self):
        release.sync(TAG)
        self.assertEqual(self.running, IMAGE)
        self.assertEqual(len(self.attempts()), 1)
        check = next(c for c in self.commands if c[0] == 'gh')
        for option in ('--deny-self-hosted-runners', '--bundle', '--cert-identity', '--source-ref', '--source-digest'):
            self.assertIn(option, check)
        self.assertIn(SHA, check)
        self.assertIn('refs/tags/' + TAG, check)
        self.assertLess(self.commands.index(check), next(i for i,c in enumerate(self.commands) if 'load' in c))
        self.assertLess(next(i for i,c in enumerate(self.commands) if '/sponsor-preflight' in c), self.commands.index(self.attempts()[0]))
        release.sync(None)
        self.assertEqual(len(self.attempts()), 1)
        self.assertNotIn('synthetic', repr(self.commands))
        self.assertNotIn('synthetic', (self.root / 'current.json').read_text())

    def test_pause_proof_preserves_key_guard_and_paid_settings(self):
        self.env.update(ROUTER_INTERNAL_ROUTER_KEY='synthetic-paid', OPENAI_GATEWAY_TOKEN='synthetic-active')
        self.live = self.env.copy()
        release.sync(TAG, SHA)
        self.assertEqual(self.overrides[0]['environment'], self.live)
        checks = [cmd for cmd in self.commands if '/sponsor-preflight' in cmd]
        self.assertEqual(len(checks), 1)
        self.assertEqual(checks[0][-2:], ('server', '--allow-paused'))
        self.assertEqual(self.running, IMAGE)

    def test_requires_positive_ready_or_pause_proof(self):
        for report in ('', 'invalid', 'null', '{}', '{"ready":false}', '{"paused":true}',
                       '{"ready":true,"paused":true}', '{"ready":false,"paused":1}'):
            self.report = report
            with self.subTest(report=report), self.assertRaises(RuntimeError):
                release.sync(TAG)
            self.assertFalse(self.attempts())
        self.report = '{"ready":true,"remaining_cap":true}'
        release.sync(TAG)
        self.assertEqual(self.running, IMAGE)

    def test_first_rollout_requires_the_reviewed_commit(self):
        with self.assertRaises(RuntimeError):
            release.sync(TAG, 'f' * 40)
        self.assertFalse(any(c[0] == 'docker' for c in self.commands))
        release.sync(TAG, SHA)
        self.assertEqual(self.running, IMAGE)

    def test_wrong_revision_restores_previous_image_once(self):
        self.failed = 'bad-sha'
        with self.assertRaises(RuntimeError):
            release.sync(TAG)
        self.assertEqual(self.running, OLD)
        self.assertEqual(len(self.attempts()), 2)
        self.assertFalse((self.root / 'current.json').exists())
        with self.assertRaises(RuntimeError):
            release.sync(TAG)
        self.assertEqual(len(self.attempts()), 2)

    def test_operator_migration_preserves_previous_model_on_rollback(self):
        self.live['ROUTER_FREE_CHAT_MODEL'] = 'example/model'
        self.env.update(ROUTER_FREE_CHAT_MODEL='auto', ROUTER_FREE_CHAT_CODEFAST_TOKEN='synthetic')
        self.failed = 'bad-sha'
        with self.assertRaises(RuntimeError):
            release.sync(TAG)
        self.assertEqual(len(self.overrides), 2)
        self.assertEqual(self.overrides[1]['environment'], self.live)
        self.assertNotIn('synthetic', repr(self.commands))

    def test_tag_moved_after_download(self):
        self.failed = 'moved'
        with self.assertRaises(RuntimeError):
            release.sync(TAG)
        self.assertFalse(self.attempts())

    def test_preflight_and_swap_use_one_private_snapshot(self):
        self.failed = 'drift'
        self.live['SUBSCRIPTION'] = self.env['SUBSCRIPTION'] = 'synthetic$literal'
        release.sync(TAG)
        self.assertEqual(self.compose_reads, 1)
        self.assertEqual(self.overrides[0]['environment']['SUBSCRIPTION'], 'synthetic$$literal')
        self.assertNotIn('synthetic', repr(self.commands))
        self.assertNotIn(str(release.ENV), self.attempts()[0])

    def test_unchanged_release_detects_manual_replacement(self):
        release.sync(TAG)
        self.running = OLD
        with self.assertRaises(RuntimeError):
            release.sync(None)
        self.assertEqual(len(self.attempts()), 1)

    def test_timer_upgrades_without_rebootstrapping(self):
        previous = dict(tag='402-v0.3.0', sha='f' * 40, stack=STACK, image=OLD)
        (self.root / 'current.json').write_text(json.dumps(previous))
        self.version = previous['sha']
        release.sync(None)
        self.assertEqual(self.running, IMAGE)
        self.assertEqual(len(self.attempts()), 1)

    def test_fail_closed_before_replacement(self):
        for failure in ('gh attestation verify', '/sponsor-preflight'):
            with self.subTest(failure=failure), self.assertRaises(RuntimeError):
                self.failed = failure
                release.sync(TAG)
            if failure.startswith('gh'):
                self.assertFalse(any('load' in c for c in self.commands))
        self.failed = None
        self.live['SUBSCRIPTION'] = 'different'
        with self.assertRaises(RuntimeError):
            release.sync(TAG)
        self.assertFalse(self.attempts())

    def test_no_implicit_adoption_downgrade_or_stack_change(self):
        with self.assertRaises(RuntimeError):
            release.sync(None)
        for tag, stack in [('402-v0.3.2', STACK), ('402-v0.3.0', 'e'*64), (TAG, STACK)]:
            with self.subTest(previous=tag), self.assertRaises(RuntimeError):
                previous = dict(tag=tag, sha='f'*40, stack=stack, image=OLD)
                (self.root / 'current.json').write_text(json.dumps(previous))
                self.version = previous['sha']
                release.sync(None)
        self.assertFalse(self.attempts())

    def test_unpublished_or_incomplete_release_not_loaded(self):
        for fields in ({'draft': True}, {'prerelease': True}, {'tag_name': TAG+'-rc1'}, {'assets': META['assets'][:1]}):
            self.meta = dict(META, **fields)
            with self.subTest(fields=fields), self.assertRaises(RuntimeError):
                release.sync(TAG)
        self.assertFalse(any('load' in c for c in self.commands))
