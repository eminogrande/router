"""One-time operator setup, sent over SSH by activate.sh. No changes in check mode."""

import hashlib
import io
import json
import os
import platform
import re
import shutil
import subprocess
import sys
import tarfile
from pathlib import Path
from urllib.parse import urlsplit

ROOT = Path('/opt/nuri-router')
LIB = Path('/usr/local/libexec')
UNITS = Path('/etc/systemd/system')
STATE = Path('/var/lib/nuri-router-release')
CONF = Path('/etc/nuri-router-release.conf')
TIMER = 'nuri-router-release.timer'
GH_VERSION = '2.107.0'
GH_SHA256 = '3ff57ee1d323cf8ccb836f8fa4e59b9490aec0ebf596478e90f2ddd796bbb270'


def require(ok, message):
    if not ok:
        raise RuntimeError(message)


def run(*args, timeout=30):
    proc = subprocess.run(args, capture_output=True, stdin=subprocess.DEVNULL, timeout=timeout)
    require(proc.returncode == 0, f'{args[0]} failed; inspect privately')
    return proc.stdout


def approvals(env):
    if not env.get('ROUTER_FREE_CHAT_KEY'):
        return True
    for suffix in ('BASE_URL', 'TOKEN'):
        value = env.get('ROUTER_FREE_CHAT_CODEFAST_' + suffix)
        if not value or value.strip() != value or value != env.get('OPENAI_GATEWAY_' + suffix):
            return False
    try:
        url = urlsplit(env['OPENAI_GATEWAY_BASE_URL'])
        _ = url.port  # urlsplit defers port validation until access.
    except ValueError:
        return False
    return bool(url.scheme == 'https' and url.hostname and url.username is None and not url.query and not url.fragment)


def trusted(path):
    return all(not p.is_symlink() and p.stat().st_uid == 0 and not p.stat().st_mode & 0o022
               for p in (path, *path.parents))


def inspect_host(tag, sha):
    require(os.geteuid() == 0 and sys.version_info >= (3, 10) and platform.system() == 'Linux'
            and platform.machine() == 'x86_64', 'requires a Linux amd64 operator and Python 3.10+')
    require(not (STATE / 'pending.json').exists(), 'previous rollout needs private reconciliation')
    require(not (STATE / 'current.json').exists(), 'already initialized; use the installed timer')
    require(shutil.disk_usage('/var/lib').free >= 1024**3, 'insufficient staging space')
    ids = run('docker', 'ps', '-aq', '--filter', 'label=com.docker.compose.project=nuri-router',
              '--filter', 'label=com.docker.compose.service=server',
              '--filter', 'label=com.docker.compose.oneoff=False').decode().splitlines()
    require(len(ids) == 1, 'expected one existing Compose server')
    info = json.loads(run('docker', 'container', 'inspect', ids[0]))[0]
    labels = info['Config']['Labels']
    conf = ROOT / 'deploy/nuri/docker-compose.prod.yml'
    env_file = Path(labels['com.docker.compose.project.environment_file'])
    require(info['State']['Running'] and labels['com.docker.compose.project.config_files'] == str(conf)
            and env_file in (ROOT / '.env.production', ROOT / '.env.prod') and env_file.is_file()
            and trusted(env_file) and env_file.stat().st_mode & 0o777 == 0o600 and trusted(conf),
            'unexpected Compose project or unsafe host configuration')
    config = json.loads(run('docker', 'compose', '-p', 'nuri-router', '--env-file', env_file,
                            '-f', conf, 'config', '--format', 'json'))
    env = config['services']['server']['environment']
    live = dict(s.split('=', 1) for s in info['Config']['Env'])
    require(live.get('ROUTER_FREE_CHAT_KEY', '') == env.get('ROUTER_FREE_CHAT_KEY', '').replace('$$', '$'),
            'sponsor key guard changed; reconcile privately')
    release = json.loads(run('curl', '-qfsS', '--proto', '=https', '--max-time', '15',
                             'https://api.github.com/repos/eminogrande/router/releases/latest'))
    archive = f'router-linux-amd64-{sha}.tar.gz'
    assets = {s['name'] for s in release['assets'] if s['state'] == 'uploaded'}
    require(release['tag_name'] == tag and not release['draft'] and not release['prerelease']
            and {archive, archive + '.jsonl'} <= assets, 'expected the latest complete stable release')
    return env_file, approvals(env)


def verifier():
    name = f'gh_{GH_VERSION}_linux_amd64'
    data = run('curl', '-qfsSL', '--proto', '=https', '--max-time', '180', '--max-filesize', '33554432',
               f'https://github.com/cli/cli/releases/download/v{GH_VERSION}/{name}.tar.gz', timeout=190)
    require(hashlib.sha256(data).hexdigest() == GH_SHA256, 'GitHub CLI archive digest mismatch')
    with tarfile.open(fileobj=io.BytesIO(data), mode='r:gz') as archive:
        member = archive.getmember(name + '/bin/gh')
        require(member.isfile(), 'invalid verifier archive')
        return archive.extractfile(member).read()


def provision(path, content, mode):
    if path.exists() or path.is_symlink():
        require(trusted(path) and path.is_file() and path.read_bytes() == content,
                'existing operator files differ; refusing to overwrite them')
        return
    with path.open('xb') as f:
        f.write(content)
        os.fchmod(f.fileno(), mode)


def install(tag, sha, files, env_file):
    os.umask(0o077)
    tools = LIB / 'nuri-router-tools'
    updater = LIB / 'nuri-router-release.py'
    require(trusted(LIB.parent) and trusted(UNITS) and trusted(CONF.parent), 'unsafe install directory')
    LIB.mkdir(exist_ok=True)
    require(trusted(LIB), 'unsafe library directory')
    tools.mkdir(exist_ok=True)
    require(trusted(tools), 'unsafe verifier directory')
    provision(tools / 'gh', verifier(), 0o755)
    provision(updater, files['release.py'].encode(), 0o755)
    for name in ('nuri-router-release.service', TIMER):
        provision(UNITS / name, files[name].encode(), 0o644)
    provision(CONF, f'NURI_ENV_FILE={env_file}\n'.encode(), 0o600)
    run('systemctl', 'daemon-reload')
    os.environ.update(PATH=f'{tools}:/usr/local/bin:/usr/bin:/bin', NURI_ENV_FILE=str(env_file),
                      GIT_TERMINAL_PROMPT='0', GH_NO_UPDATE_NOTIFIER='1')
    # The installed updater verifies provenance, checks the sponsor and performs rollback.
    run('/usr/bin/python3', '-I', updater, '--apply', '--first', tag, '--commit', sha, timeout=2400)
    run('systemctl', 'enable', '--now', TIMER)
    run('systemctl', 'is-active', '--quiet', TIMER)
    print('Verified serving revision and enabled automatic updates.')


def bootstrap(tag, sha, apply, files):
    require(re.fullmatch(r'402-v(0|[1-9][0-9]*)(\.(0|[1-9][0-9]*)){2}', tag)
            and re.fullmatch('[0-9a-f]{40}', sha), 'invalid release identity')
    env_file, approvals_ok = inspect_host(tag, sha)
    if not approvals_ok:
        print('Notice: missing or invalid independent CodeFast approvals; free chat will remain paused.',
              file=sys.stderr)
    if apply:
        install(tag, sha, files, env_file)
    else:
        print('Host and release checks passed. No installation or sponsor database check attempted.')


if __name__ == '__main__':
    # Only fixed diagnostic messages may cross the SSH connection.
    sys.excepthook = lambda kind, exc, tb: print(str(exc) if kind is RuntimeError else 'Setup failed; inspect privately.', file=sys.stderr)
