#!/usr/bin/env python3
"""Pull an attested router image. No GitHub login, remote shell or checkout update."""
import argparse
import fcntl
import json
import os
import re
import shutil
import stat
import subprocess
import sys
import tempfile
import time
from pathlib import Path

REPO = 'eminogrande/router'
WEB = f'https://github.com/{REPO}'
API = f'https://api.github.com/repos/{REPO}'
STATE = Path('/var/lib/nuri-router-release')
ROOT = Path('/opt/nuri-router')
ENV = Path(os.environ.get('NURI_ENV_FILE', ROOT / '.env.production'))
COMPOSE = ('docker', 'compose', '-p', 'nuri-router')
RETRIES = 20
# A release may introduce these settings without a hand-edited Compose file.
NEW_SETTINGS = {'CODEFAST_API_KEY', 'CODEFAST_API_KEY_2', 'CODEFAST_CODEX_API_KEY', 'CODEFAST_NOVA_API_KEY',
                'ROUTER_CODEX_ALLOW_EXTRA_CREDITS', 'ROUTER_FREE_CHAT_CODEFAST_BASE_URL',
                'ROUTER_AUTO_RETRY_BUDGET_SECONDS', 'ROUTER_FREE_CHAT_CODEFAST_TOKEN',
                'ROUTER_RATE_LIMIT_COOLDOWN_SECONDS',
                'ROUTER_SSE_KEEPALIVE_INTERVAL_SECONDS', 'ROUTER_SUBSCRIPTION_POOLS_ENABLED',
                'ROUTER_WALLET_BASE_RPC_URL', 'ROUTER_X402_PUBLIC_ORIGIN'}
# Settings a release no longer declares. The running container keeps whatever
# the installed Compose file injected, no operator edit can remove a key, and
# the router never read these names, so a release drops them instead of
# refusing. A retired name the release still declares is a value difference.
RETIRED_SETTINGS = {'ROUTER_PROVIDER_RATE_LIMIT_COOLDOWN_SECONDS'}


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def run(*args, stdin=None, timeout=180):
    # Never relay Compose diagnostics, environment values or signed download URLs.
    result = subprocess.run(args, input=stdin, capture_output=True, text=True, timeout=timeout)
    require(result.returncode == 0, f'{args[0]} failed')
    return result.stdout.strip()


def get(url):
    return run('curl', '-qfsSL', '--proto', '=http,https' if url.startswith('http://127.0.0.1:') else '=https',
               '--max-redirs', '0', '--max-time', '8', '--max-filesize', '1048576', url)


def version(tag):
    require(re.fullmatch(r'402-v(0|[1-9][0-9]*)(\.(0|[1-9][0-9]*)){2}', tag), 'not a stable router release')
    return tuple(map(int, tag[5:].split('.')))


def latest():
    meta = json.loads(get(API + '/releases/latest'))
    require(meta['draft'] is False and meta['prerelease'] is False, 'unpublished release')
    tag = meta['tag_name']
    version(tag)
    assets = {a['name'] for a in meta['assets'] if a['state'] == 'uploaded'}
    names = [n for n in assets if re.fullmatch(r'router-linux-amd64-[0-9a-f]{40}\.tar\.gz', n)]
    require(len(names) == 1 and names[0] + '.jsonl' in assets, 'waiting for a complete release')
    return tag, names[0].removeprefix('router-linux-amd64-').removesuffix('.tar.gz')


def check_tag(tag, sha):
    ref = f'refs/tags/{tag}'
    refs = run('git', 'ls-remote', '--exit-code', WEB + '.git', ref, ref + '^{}')
    targets = {name: value for value, name in (line.split() for line in refs.splitlines())}
    require(targets.get(ref + '^{}', targets.get(ref)) == sha, 'release tag moved')
    return ref


def verified_archive(directory, tag, sha):
    ref = check_tag(tag, sha)
    comparison = json.loads(get(f'{API}/compare/{sha}...paymentrequired?per_page=1'))
    require(comparison['status'] in ('identical', 'ahead'), 'not on the fork release branch')
    archive = directory / f'router-linux-amd64-{sha}.tar.gz'
    bundle = directory / (archive.name + '.jsonl')
    for asset, limit in ((bundle, 1024**2), (archive, 256 * 1024**2)):
        run('curl', '-qfsSL', '--proto', '=https', '--max-time', '600', '--max-filesize', str(limit),
            '--output', str(asset), f'{WEB}/releases/download/{tag}/{asset.name}', timeout=610)
    run('gh', 'attestation', 'verify', str(archive), '--repo', REPO, '--bundle', str(bundle),
        '--cert-identity', f'{WEB}/.github/workflows/nuri-release.yml@{ref}',
        '--source-ref', ref, '--source-digest', sha, '--deny-self-hosted-runners')
    return archive


def server():
    ids = run('docker', 'ps', '-aq', '--filter', 'label=com.docker.compose.project=nuri-router',
              '--filter', 'label=com.docker.compose.service=server',
              '--filter', 'label=com.docker.compose.oneoff=False').splitlines()
    require(len(ids) == 1, 'expected one Compose server')
    info = json.loads(run('docker', 'container', 'inspect', ids[0]))[0]
    require(info['State']['Running'] and info['NetworkSettings']['Ports'].get('8080/tcp') == [
        {'HostIp': '127.0.0.1', 'HostPort': '8080'}], 'unexpected server or port')
    return info


def compose(snapshot, *args):
    # Only use the checked snapshot, never reread credentials after preflight.
    return run(*COMPOSE, '--env-file', os.devnull, '-f', '-', *args, stdin=snapshot)


def stack_files(image, sha):
    """Materialize the release's /stack directory. Never read the host checkout."""
    target = STATE / 'stack' / sha
    if not target.exists():
        (STATE / 'stack').mkdir(exist_ok=True)
        with tempfile.TemporaryDirectory(dir=STATE) as tmp:
            cid = run('docker', 'create', '--pull', 'never', '--network', 'none', image)
            try:
                # The service umask is 077; sidecars run unprivileged and must read the stack.
                previous = os.umask(0)
                try:
                    run('docker', 'cp', f'{cid}:/stack', tmp + '/stack')
                finally:
                    os.umask(previous)
            finally:
                run('docker', 'rm', cid)
            materialized = Path(tmp) / 'stack'
            for path in (materialized, *materialized.rglob('*')):
                info = path.lstat()
                require(info.st_uid == os.geteuid() and not info.st_mode & 0o022
                        and (stat.S_ISREG(info.st_mode) or stat.S_ISDIR(info.st_mode)), 'unsafe stack content')
            os.rename(materialized, target)
    return target / 'deploy/nuri/docker-compose.prod.yml'


def check_settings(current, image, first, compose_file):
    config = json.loads(run(*COMPOSE, '--env-file', str(ENV), '-f', str(compose_file),
                            'config', '--format', 'json'))
    service = config['services']['server']
    service.pop('build', None)
    service['image'] = image
    # Compose escapes literal dollars for another pass through its parser.
    env = {k: v.replace('$$', '$') for k, v in service['environment'].items()}
    live = dict(item.split('=', 1) for item in current['Config']['Env'])
    # Never replace private provider/subscription overrides with repository defaults.
    for key in ('PATH', 'SSL_CERT_FILE', 'VERSION'):
        live.pop(key, None)
    changed = {k for k, v in live.items() if env.get(k) != v}
    # Parenthesised on purpose: '-' binds tighter than '&' in Python, and the
    # grouping is the scope. Only a live setting that (a) is on the retirement
    # list and (b) the release does not declare is dropped; a retired name the
    # release still declares stays in `changed` as a value difference.
    retired = changed & (RETIRED_SETTINGS - env.keys())
    if retired:
        # Name the settings only; a value would be a private override.
        print('Dropped retired settings: ' + ', '.join(sorted(retired)))
        changed -= retired
    if first and env.get('ROUTER_FREE_CHAT_KEY') and env.get('ROUTER_FREE_CHAT_MODEL') == 'auto':
        if re.fullmatch(r'[a-z0-9.-]+/[a-z0-9.-]+', live.get('ROUTER_FREE_CHAT_MODEL', '')):
            changed.discard('ROUTER_FREE_CHAT_MODEL')
    # Name the settings only; a value would be a private override.
    require(not changed, 'running settings differ from the release: ' + ', '.join(sorted(changed))
            + '; move local overrides into the environment file')
    require(env.keys() - live.keys() <= NEW_SETTINGS, 'unexpected new settings')
    candidate = json.dumps(config)
    if env.get('ROUTER_FREE_CHAT_KEY'):
        # Only the signed image can confirm that this exact snapshot pauses free chat.
        result = compose(candidate, 'run', '--rm', '--no-deps', '--pull', 'never', '-T',
                         '--entrypoint', '/sponsor-preflight', 'server', '--allow-paused')
        try:
            report = json.loads(result)
        except ValueError:
            raise RuntimeError('invalid sponsor check response') from None
        require(isinstance(report, dict), 'invalid sponsor check response')
        if report.get('ready') is False and report.get('paused') is True:
            print('Free chat paused; sponsor key remains protected.')
        else:
            require(report.get('ready') is True and 'paused' not in report, 'sponsor check failed')
    service['image'] = 'nuri-router-release:rollback'
    service['environment'] = {k: v.replace('$', '$$') for k, v in live.items()}
    return candidate, json.dumps(config)


def healthy(image_id, sha):
    require(server()['Image'] == image_id, 'unexpected serving image')
    for origin in ('http://127.0.0.1:8080', 'https://auto.paymentrequired.com'):
        get(origin + '/readyz')
        commit = json.loads(get(origin + '/v1/version'))['commit']
        require(not sha or commit == sha, 'unexpected serving revision')


def replace(snapshot, image_id, sha):
    compose(snapshot, 'up', '-d', '--no-build', '--no-deps', '--pull', 'never', '--force-recreate', 'server')
    for attempt in range(RETRIES):
        try:
            healthy(image_id, sha)
            return
        except (RuntimeError, ValueError, KeyError):
            if attempt + 1 == RETRIES:
                raise
            time.sleep(2)


def sync(first, expected_commit=None, accept_stack=False):
    state = STATE / 'current.json'
    pending = STATE / 'pending.json'
    require(not pending.exists(), 'interrupted or failed rollout; inspect before retrying')
    previous = json.loads(state.read_text()) if state.exists() else None
    tag, sha = latest()
    if expected_commit is not None:
        require(first and sha == expected_commit, 'reviewed commit does not match the first release')
    if previous:
        require(not first, 'already initialized')
        if (tag, sha) == (previous['tag'], previous['sha']):
            healthy(previous['image'], sha)
            return
        require(version(tag) > version(previous['tag']), 'refusing release downgrade or replacement')
    else:
        require(tag == first, 'first deployment requires an explicitly reviewed tag')
    current = server()
    old_id = current['Image']
    old_sha = previous['sha'] if previous else None
    require(not previous or old_id == previous['image'], 'unmanaged image change')
    healthy(old_id, old_sha)
    require(shutil.disk_usage(STATE).free >= 1024**3, 'insufficient space for staging')
    with tempfile.TemporaryDirectory(dir=STATE) as tmp:
        archive = verified_archive(Path(tmp), tag, sha)
        run('docker', 'image', 'load', '-i', str(archive))
    image = f'nuri-router-release:{sha}'
    candidate = json.loads(run('docker', 'image', 'inspect', image))[0]
    labels = candidate['Config']['Labels']
    stack = labels['io.nuri.router.stack']
    core = labels.get('io.nuri.router.stack.core')
    require(candidate['Os'] == 'linux' and candidate['Architecture'] == 'amd64'
            and labels['org.opencontainers.image.revision'] == sha and re.fullmatch('[0-9a-f]{64}', stack),
            'invalid release image')
    core = core if isinstance(core, str) and re.fullmatch('[0-9a-f]{64}', core) else None
    previous_core = previous.get('core') if isinstance(previous, dict) else None
    # Equal core fingerprints prove the only stack change is the model pool. An
    # older state or image without valid core metadata keeps the operator gate.
    pool_only = core is not None and previous_core == core
    require(not previous or previous['stack'] == stack or pool_only or accept_stack,
            'stack change requires operator review; rerun with --accept-stack')
    compose_file = stack_files(image, sha)
    snapshot, rollback = check_settings(current, image, first, compose_file)
    check_tag(tag, sha)
    require(latest() == (tag, sha) and server()['Image'] == old_id, 'release or host changed while staging')
    run('docker', 'image', 'tag', old_id, 'nuri-router-release:rollback')
    pending.write_text(json.dumps(dict(tag=tag, sha=sha, image=candidate['Id'], stack=stack, core=core)))
    try:
        replace(snapshot, candidate['Id'], sha)
        pending.replace(state)
    except Exception:
        print('Rollout failed; restoring prior image.', file=sys.stderr)
        replace(rollback, old_id, old_sha)
        raise RuntimeError('prior image restored; inspect before retrying') from None
    print(f'Verified {tag} {sha}')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--apply', action='store_true', help='activate on the configured Compose host')
    parser.add_argument('--first', help='reviewed initial release tag; never used by the timer')
    parser.add_argument('--commit', help='pin the first installation to the reviewed commit')
    parser.add_argument('--accept-stack', action='store_true',
                        help='apply a release whose stack fingerprint changed, after operator review; never used by the timer')
    args = parser.parse_args()
    if args.commit and not (args.apply and args.first):
        parser.error('--commit requires --apply --first')
    if args.accept_stack and not args.apply:
        parser.error('--accept-stack requires --apply')
    os.umask(0o077)
    if not args.apply:
        tag, sha = latest()
        with tempfile.TemporaryDirectory() as tmp:
            verified_archive(Path(tmp), tag, sha)
        print(f'Verified release archive {tag} {sha}; no deployment')
        return
    require(os.geteuid() == 0 and ENV.is_file() and not ENV.is_symlink() and ENV.stat().st_uid == 0
            and not ENV.stat().st_mode & 0o077, 'require root and a private, root-owned environment file')
    STATE.mkdir(exist_ok=True, mode=0o700)
    with (STATE / 'lock').open('a') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        sync(args.first, args.commit, args.accept_stack)


if __name__ == '__main__':
    try:
        main()
    except RuntimeError as exc:
        sys.exit(str(exc))
    except Exception:
        sys.exit('Release check failed; inspect prerequisites privately.')
