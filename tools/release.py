"""Build Vela releases from the module root. No local DB, keys or tools are shipped."""
import argparse
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import re
import shutil
import subprocess
import tempfile
import zipfile

VERSION = Path('VERSION').read_text(encoding='ascii').strip()
OUT = Path('dist')
BASE = 'Vela-' + VERSION
TARGETS = {
    'vela.exe': ('windows', 'amd64'),
    'vela-linux-amd64': ('linux', 'amd64'),
    'vela-linux-arm64': ('linux', 'arm64'),
}
DOCS = ['nacos.md', 'nacos-verification.txt', 'brand/vela.svg', 'screenshots/console.png',
        'screenshots/guide.png', 'access.md', 'api.md', 'architecture.md', 'operations.md',
        'sdk.md', 'validation.md', 'releasing.md']


def check_version(tag):
    if not re.fullmatch(r'v(?:0|[1-9][0-9]*)(?:\.(?:0|[1-9][0-9]*)){2}', VERSION):
        raise SystemExit('VERSION must contain vMAJOR.MINOR.PATCH')
    if tag is not None and tag != VERSION:
        raise SystemExit('Git tag does not match VERSION')
    frontend = Path('frontend')
    package = json.loads((frontend / 'package.json').read_bytes())
    lock = json.loads((frontend / 'package-lock.json').read_bytes())
    if any(p.get('version') != VERSION[1:] for p in (package, lock, lock['packages'][''])):
        raise SystemExit('Frontend package versions must match VERSION without the v prefix')
    image = 'ghcr.io/gitlayzer/vela:' + VERSION
    if Path('deploy/kubernetes.yaml').read_text(encoding='utf8').count('image: ' + image + '\n') != 2:
        raise SystemExit('Both Kubernetes images must match VERSION')
    compose = Path('compose.yaml').read_text(encoding='utf8')
    images = [line.strip() for line in compose.splitlines() if line.strip().startswith('image: ghcr.io/')]
    if images != ['image: ' + image]:
        raise SystemExit('The shared Compose image must match VERSION')
    grants = Path('deploy/runtime-grants.sql').read_text(encoding='utf8').splitlines()
    sql = '\n'.join(line for line in grants if not line.startswith('--'))
    if sql not in '\n'.join(line.strip() for line in compose.splitlines()):
        raise SystemExit('Compose permissions must match deploy/runtime-grants.sql')
    readme = Path('README.md').read_text(encoding='utf8')
    if image not in readme or 'releases/tag/' + VERSION + '"' not in readme:
        raise SystemExit('Update the image and release links in README.md')
    print('Verified version', VERSION)


def digest(data):
    return hashlib.sha256(data).hexdigest()


def manifest(entries):
    return ''.join(f'{digest(data)}  {name}\n' for name, data in sorted(entries.items())).encode()


def build(root, target, osname, arch):
    subprocess.run(['go', 'build', '-mod=readonly', '-trimpath', '-ldflags=-s -w',
                    '-o', str(target.resolve()), '.'], cwd=root, check=True,
                   env=dict(os.environ, CGO_ENABLED='0', GOOS=osname, GOARCH=arch, GOWORK='off'))


def archive(path, entries):
    entries = dict(entries)
    entries['SHA256SUMS.txt'] = manifest(entries)
    with zipfile.ZipFile(path, 'w') as z:
        for name, data in sorted(entries.items()):
            entry = zipfile.ZipInfo(f'{BASE}/{name}')
            entry.create_system = 3
            entry.external_attr = (0o100755 if name in TARGETS else 0o100644) << 16
            z.writestr(entry, data, compress_type=zipfile.ZIP_DEFLATED, compresslevel=9)
    with zipfile.ZipFile(path) as z:
        assert z.testzip() is None
        assert len(z.namelist()) == len(entries)
        for name, data in entries.items():
            assert z.read(f'{BASE}/{name}') == data
            assert not set(PurePosixPath(name).parts).intersection({'.qa', 'data', 'node_modules', '..'})
            assert not name.endswith(('.db', '.key', '.crt', '.pem', '.pfx', '.sio', '.vela'))
            assert '.env' not in name and not name.startswith(('web/', 'internal/quorum/'))
            assert b'-----BEGIN ' + b'PRIVATE KEY-----' not in data
            assert b'scratch-' + b'workspaces' not in data.lower()
            if name == 'public/index.html':
                assets = re.findall(r'(?:src|href)="(/assets/[^"]+)"', data.decode())
                assert len(assets) >= 3 and all('public'+path in entries for path in assets)
                assert 'type="module"' in data.decode()
            if name.endswith('.md'):
                for link in re.findall(r'\]\(([^)]+)\)', data.decode()):
                    if link.startswith(('http:', 'https:', '#')):
                        continue
                    dest = os.path.normpath(os.path.join(os.path.dirname(name), link.split('#')[0])).replace('\\', '/')
                    assert dest in entries or any(f.startswith(dest + '/') for f in entries), (name, dest)
    print(path.name, len(entries), 'entries, CRC and links checked')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--check', action='store_true', help='only validate release versions')
    parser.add_argument('--tag', help='require the pushed tag to match VERSION')
    args = parser.parse_args()
    check_version(args.tag)
    if args.check:
        return
    OUT.mkdir(exist_ok=True)
    paths = [Path(f) for f in ['README.md', 'LICENSE', 'VERSION', 'THIRD-PARTY-NOTICES.txt', 'go.mod', 'go.sum',
                               '.gitattributes', '.github/workflows/ci.yml',
                               '.gitignore', '.dockerignore', 'Dockerfile', 'compose.yaml',
                               'tools/release.py', 'tools/compose_smoke.py', 'tools/security_gate.py']]
    paths.extend(Path('docs') / f for f in DOCS)
    paths.extend(Path('.').glob('*.go'))
    for directory, patterns in [
        ('public', ['index.html','dependencies.txt','shadcn-license.txt','assets/*.css','assets/*.js','assets/*.svg','*.svg']),
        ('frontend', ['components.json','tsconfig.json','package*.json','public/shadcn-license.txt','vite.config.ts','index.html','src/**/*.ts','src/**/*.tsx','src/**/*.css','src/**/*.svg']),
        ('client', ['*.go']), ('examples/watch', ['*.go']), ('deploy', ['*.yaml','*.sql']),
        ('migrations', ['*.sql']), ('tools', ['notices.py','shadcn-license.txt']),
        ('tools/legacy', ['go.mod','go.sum','*.go']),
        ('tools/interop', ['README.md', 'gov[12]/go.mod', 'gov[12]/go.sum', 'gov[12]/*.go',
                           'java/README.md', 'java/pom.xml', 'java/src/main/java/interop/*.java',
                           'py/interop.py', 'py/requirements-*.txt', 'dotnet/Interop.csproj',
                           'dotnet/Program.cs', 'node/interop.cjs', 'node/package.json']),
        ('e2e', ['package.json','package-lock.json','engine.cjs','postgres.cjs','edge.cjs','navigation.cjs','controls.cjs','accessibility.cjs','session.cjs','accounts.cjs','security.cjs'])]:
        for pattern in patterns:
            paths.extend(Path(directory).glob(pattern))
    assert Path('public/index.html') in paths and Path('e2e/postgres.cjs') in paths
    entries = {p.as_posix(): p.read_bytes() for p in paths}
    src, full = OUT / (BASE + '-source.zip'), OUT / (BASE + '.zip')
    archive(src, entries)
    with tempfile.TemporaryDirectory() as tmp:
        with zipfile.ZipFile(src) as z:
            z.extractall(tmp)
        root = (Path(tmp) / BASE).resolve()
        npm = shutil.which('npm')
        if npm is None:
            raise RuntimeError('npm is required to verify frontend reproducibility')
        for args in [['ci', '--no-audit', '--no-fund'], ['run', 'build']]:
            subprocess.run([npm, '--prefix', 'frontend', *args], cwd=root, check=True)
        rebuilt = {f.relative_to(root).as_posix(): f.read_bytes()
                   for f in (root / 'public').rglob('*') if f.is_file()}
        if rebuilt != {k: v for k, v in entries.items() if k.startswith('public/')}:
            raise RuntimeError('Rebuilt console differs from public/. Rebuild frontend before packaging.')
        print('Verified', len(rebuilt), 'byte-identical frontend assets')
        for name, (platform, arch) in TARGETS.items():
            target = Path(tmp) / name
            build(root, target, platform, arch)
            data = target.read_bytes()
            assert data.startswith(b'MZ' if platform == 'windows' else b'\x7fELF')
            entries[name] = data
            print(name, digest(data))
        subprocess.run(['go','test','-mod=readonly','-count=1','./...'],cwd=root / 'tools' / 'legacy',check=True)
        subprocess.run(['go', 'test', '-mod=readonly', '-count=1', '-timeout=120s', './...'],
                       check=True, cwd=root, env=dict(os.environ, GOWORK='off', VELA_LOAD='0', VELA_TEST_DATABASE_URL=''))
    archive(full, entries)
    hashes = {p.name: p.read_bytes() for p in (full, src)}
    for src_name in TARGETS:
        dest = OUT / ('vela-' + VERSION + src_name.removeprefix('vela'))
        dest.write_bytes(entries[src_name])
        dest.chmod(0o755)
        hashes[dest.name] = dest.read_bytes()
    checksums = manifest(hashes)
    (OUT / (BASE + '-SHA256SUMS.txt')).write_bytes(checksums)
    print(checksums.decode())


if __name__ == '__main__':
    main()
