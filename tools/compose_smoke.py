"""Exercise the standalone Compose download on a disposable GitHub-hosted runner."""
import hashlib
import http.client
import json
import os
from pathlib import Path
import platform
import re
import secrets
import shutil
import ssl
import subprocess
import sys
import tempfile
import time

ROOT = Path(__file__).resolve().parents[1]
VERSION = (ROOT / 'VERSION').read_text(encoding='ascii').strip()
IMAGE = 'ghcr.io/gitlayzer/vela:' + VERSION
JOBS = {'tools', 'setup', 'migrate', 'grants'}
SERVERS = {'postgres', 'vela'}
CONFIG = '/v1/configs/public/ci/smoke.txt'


class Failure(Exception):
    """Safe diagnostics only. Never include logs, HTTP responses or credentials."""


def require(condition, message):
    if not condition:
        raise Failure(message)


class Deployment:
    def __init__(self, root, local_image=False):
        self.local_image = local_image
        self.name = 'vela-ci-' + secrets.token_hex(16)
        self.directory = root / 'standalone'
        self.directory.mkdir()
        shutil.copyfile(ROOT / 'compose.yaml', self.directory / 'compose.yaml')
        # No workspace overrides, registry credentials, remote Docker context or .env.
        self.env = {'PATH': os.environ['PATH'], 'HOME': str(root), 'DOCKER_HOST': 'unix:///var/run/docker.sock'}

    def docker(self, *args, operation=None, rejection=None):
        result = subprocess.run(['docker', *args], cwd=self.directory, env=self.env,
                                stdin=subprocess.DEVNULL, capture_output=True, timeout=240)
        # Compose may forward container stderr separately (including Go's initial password).
        output = result.stdout + result.stderr
        if rejection:
            require(result.returncode != 0 and rejection in output,
                    'Missing cluster was not rejected for the expected reason')
        elif result.returncode:
            # Report only known service names, not raw CLI diagnostics.
            last_line = output.rstrip().split(b'\n')[-1]
            for service in JOBS | SERVERS:
                if f'service "{service}"'.encode() in last_line or f'{self.name}-{service}-1'.encode() in last_line:
                    raise Failure(f'Docker {operation or args[0]} failed at {service}')
            raise Failure(f'Docker {operation or args[0]} failed (exit {result.returncode})')
        return output if operation == 'logs' else result.stdout

    def compose(self, command, *args, **kwargs):
        return self.docker('compose', '-p', self.name, '-f', 'compose.yaml', command, *args,
                           operation=command, **kwargs)

    def preflight(self):
        engine = self.docker('version', '--format', '{{.Server.Version}}')
        require(int(engine.split(b'.')[0]) >= 28, 'Loopback publishing requires Docker Engine 28+')
        model = json.loads(self.compose('config', '--format', 'json'))
        require(model['name'] == self.name and set(model['services']) == JOBS | SERVERS,
                'Unexpected project or services')
        volumes = model['volumes']
        existing = self.docker('volume', 'ls', '-q').decode().splitlines()
        for key, volume in volumes.items():
            require(volume['name'] == f'{self.name}_{key}' and volume['name'] not in existing
                    and not volume.get('external') and not volume.get('driver_opts'), 'Volume not isolated')
        require(not self.docker('ps', '-aq', '--filter', f'label=com.docker.compose.project={self.name}'),
                'Project already exists')
        for service, spec in model['services'].items():
            require('build' not in spec and 'platform' not in spec and 'container_name' not in spec,
                    'Expected only native, published images')
            for mount in spec.get('volumes', []):
                require(mount['type'] == 'volume' and mount['source'] in volumes, 'Unexpected mount')
            if service in ('migrate', 'vela'):
                require(spec['image'] == IMAGE, 'Unexpected Vela image version')
            if service != 'vela':
                require(not spec.get('ports'), 'Unexpected host port')
        port, = model['services']['vela']['ports']
        require(port['host_ip'] == '127.0.0.1' and int(port['published']) == port['target'] == 8790,
                'Expected only the loopback HTTPS port')

    def pull(self):
        # A candidate is already loaded in this runner's daemon by Buildx.
        if self.local_image:
            self.compose('pull', 'postgres', 'tools')
        else:
            self.compose('pull')
        arch = {'x86_64': 'amd64', 'aarch64': 'arm64'}[platform.machine()]
        actual = self.docker('image', 'inspect', '--format', '{{.Os}}/{{.Architecture}}', IMAGE)
        require(actual.strip().decode() == 'linux/' + arch, 'Unexpected image platform')
        print(f'Verified image for linux/{arch}')

    def start(self):
        if self.local_image:
            self.compose('up', '-d', '--pull', 'never')
        else:
            self.compose('up', '-d')
        deadline = time.monotonic() + 120
        while True:
            output = self.compose('ps', '--all', '--format', 'json').strip()
            # Compose versions produce either an array or one JSON object per line.
            rows = json.loads(output) if output.startswith(b'[') else map(json.loads, output.splitlines())
            states = {row['Service']: row for row in rows}
            for job in JOBS:
                require(job in states and states[job]['State'] == 'exited' and states[job]['ExitCode'] == 0,
                        f'Initialization failed: {job}')
            pending = [s for s in SERVERS if s not in states or states[s]['State'] != 'running'
                       or states[s].get('Health') != 'healthy']
            if not pending:
                break
            require(time.monotonic() < deadline, 'Health timeout: ' + ', '.join(pending))
            time.sleep(2)

        # Trust only the self-signed public leaf from our container. Check its IP SAN on every request.
        cert = self.compose('exec', '-T', 'vela', '/tools/busybox', 'cat', '/auth/web.crt').decode('ascii')
        fingerprint = hashlib.sha256(ssl.PEM_cert_to_DER_cert(cert)).hexdigest()
        setup = self.compose('logs', '--no-color', 'setup').lower().replace(b':', b'')
        require(fingerprint.encode() in setup, 'Unexpected setup certificate fingerprint')
        self.tls = ssl.create_default_context(cadata=cert)
        self.request('GET', '/healthz')
        self.request('GET', '/readyz')
        page = self.request('GET', '/')
        require(b'id="root"' in page and b'/assets/' in page, 'Missing embedded console')
        return fingerprint

    def request(self, method, path, *, data=None, token=None, expected=200):
        headers = {'Content-Type': 'application/json'}
        if token:
            headers['Authorization'] = 'Bearer ' + token
        conn = http.client.HTTPSConnection('127.0.0.1', 8790, timeout=10, context=self.tls)
        try:
            conn.request(method, path, json.dumps(data) if data is not None else None, headers)
            response = conn.getresponse()
            require(response.status == expected, f'{method} {path}: HTTP {response.status}, expected {expected}')
            return response.read()
        finally:
            conn.close()

    def login(self, password, must_change=False):
        result = json.loads(self.request('POST', '/v1/login', data={'name': 'admin', 'password': password}))
        require(result['mustChange'] is must_change and result['token'], 'Wrong admin login state')
        return result['token']

    def bootstrap(self, password):
        logs = self.compose('logs', '--no-color', 'vela')
        initial, = re.findall(rb'\binitialPassword=([A-Za-z0-9_-]{20,})\b', logs)
        token = self.login(initial.decode('ascii'), must_change=True)
        self.request('GET', '/v1/spaces', token=token, expected=403)
        self.request('POST', '/v1/password', token=token, expected=204,
                     data={'currentPassword': initial.decode('ascii'), 'newPassword': password})
        self.request('GET', '/v1/spaces', token=token, expected=401)

    def verify(self, password, content, publish=False):
        token = self.login(password)
        status = json.loads(self.request('GET', '/v1/status', token=token))
        require(status['ready'] and status['encrypted'] and status['storage'] == 'postgresql'
                and status['version'] == VERSION, 'Unexpected backend status or version')
        if publish:
            self.request('PUT', CONFIG, token=token,
                         data={'expectedVersion': 0, 'format': 'text', 'content': content, 'note': 'CI'})
        require(self.request('GET', CONFIG, token=token) == content.encode(), 'Configuration did not persist')

    def security(self, password, content):
        token = self.login(password)
        records = json.loads(self.request('GET', '/v1/security/logins?result=success', token=token))
        require(records['items'], 'No successful login recorded')
        devices = json.loads(self.request('GET', '/v1/security/devices', token=token))
        require(sum(row['current'] for row in devices['items']) == 1, 'Missing current device')
        self.request('POST', CONFIG + '/sensitivity', token=token, expected=204,
                     data={'sensitive': True, 'expectedVersion': 1, 'confirm': 'public/ci/smoke.txt'})
        self.request('GET', CONFIG, token=token, expected=403)
        protected = json.loads(self.request('GET', CONFIG + '/revisions/1', token=token))
        require(protected['sensitive'] and not protected['content'], 'Revision not hidden')
        revealed = json.loads(self.request('POST', CONFIG + '/reveal', token=token,
                                          data={'currentPassword': password, 'version': 1}))
        require(revealed['content'] == content, 'Confirmed reveal failed')

    def missing_cluster(self):
        # QA-01: move, never delete, only this run's stopped disposable cluster.
        volume = self.name + '_pgdata'
        labels = json.loads(self.docker('volume', 'inspect', '--format', '{{json .Labels}}', volume))
        require(labels.get('com.docker.compose.project') == self.name
                and labels.get('com.docker.compose.volume') == 'pgdata'
                and not self.docker('ps', '-aq', '--filter', 'volume=' + volume), 'Unsafe volume for QA-01')
        run = ('run', '--rm', '--no-deps', '-T')
        move = (*run, '--entrypoint', 'sh', 'postgres', '-ec')
        self.compose(*move, 'cd /var/lib/postgresql/data; test -s db/PG_VERSION; test ! -e saved; mv db saved')
        try:
            self.compose(*run, 'setup', rejection=b'Incomplete volumes')
            # Exercise the actual PG entrypoint independently of setup. Even a broken
            # guard cannot start a new database: the final command just prints its version.
            self.compose(*run, 'postgres', 'postgres', '--version', rejection=b'refusing initdb')
        finally:
            self.compose(*move, 'cd /var/lib/postgresql/data; test ! -e db; mv saved db')


def main():
    require(os.getenv('GITHUB_ACTIONS') == 'true' and os.getenv('CI_RUNNER_KIND') == 'github-hosted'
            and sys.platform == 'linux', 'Run only on disposable GitHub-hosted Linux runners')
    with tempfile.TemporaryDirectory(dir=os.environ['RUNNER_TEMP']) as root:
        require(sys.argv[1:] in ([], ['--local-image']), 'Unexpected smoke test mode')
        deployment = Deployment(Path(root), local_image=bool(sys.argv[1:]))
        print('Check standalone project isolation and pull images')
        deployment.preflight()
        deployment.pull()
        password = secrets.token_urlsafe(32)
        content = secrets.token_hex(16)
        try:
            print('First boot: jobs, health checks and HTTPS console')
            fingerprint = deployment.start()
            print('Rotate admin password, sign in again, publish and read a configuration')
            deployment.bootstrap(password)
            deployment.verify(password, content, publish=True)
            for fault in (False, True):
                deployment.compose('down')
                if fault:
                    print('QA-01: refuse a missing cluster in setup and on direct database startup')
                    deployment.missing_cluster()
                print('Recreate containers and verify certificate, password and configuration')
                require(deployment.start() == fingerprint, 'Web certificate changed after restart')
                require(b'initialPassword' not in deployment.compose('logs', '--no-color', 'vela'),
                        'Admin was initialized again')
                deployment.verify(password, content)
            if deployment.local_image:
                print('Verify security history, device identity and confirmed sensitive reads')
                deployment.security(password, content)
        finally:
            deployment.compose('down', '--volumes')
        print('Standalone Compose checks passed; disposable project removed')


if __name__ == '__main__':
    try:
        main()
    except Failure as exc:
        sys.exit(str(exc))
    except Exception as exc:
        # Exception text may contain sensitive subprocess or response data.
        sys.exit('Compose smoke test failed: ' + type(exc).__name__)
