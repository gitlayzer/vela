"""Generate notices for linked Go modules and the frontend production dependency tree."""
from pathlib import Path
from subprocess import check_output
import json


def command(*args, cwd='.'):
    return check_output(args, cwd=cwd, text=True).strip()


def notices():
    yield 'shadcn/ui (https://github.com/shadcn-ui/ui)', Path('tools/shadcn-license.txt').read_text(encoding='utf8')
    yield 'Go ' + command('go','env','GOVERSION'), (Path(command('go','env','GOROOT'))/'LICENSE').read_text()
    deps = set()
    for src in ['.', 'tools/legacy']:
        deps.update(command('go','list','-deps','-f','{{if .Module}}{{if not .Module.Main}}{{.Module.Path}} {{.Module.Version}} {{.Module.Dir}}{{end}}{{end}}','.',cwd=src).splitlines())
    packages = {}
    for dep in deps:
        name,version,directory=dep.split(' ',2)
        packages[name+' '+version]=Path(directory)
    web=Path('frontend')
    for key,v in json.loads((web/'package-lock.json').read_text(encoding='utf8'))['packages'].items():
        if not key or v.get('dev'): continue
        packages[key.split('node_modules/')[-1]+' '+v['version']]=web/key
    for name,folder in sorted(packages.items()):
        files=[p for p in sorted(folder.iterdir()) if p.is_file() and p.name.lower().startswith(('license','licence','notice','copying','patents'))]
        assert files, 'missing license: '+name
        yield name, '\n'.join(p.read_text(encoding='utf8') for p in files)


if __name__=='__main__':
    items=list(notices())
    Path('THIRD-PARTY-NOTICES.txt').write_text('\n\n'.join(name+'\n'+body.strip() for name,body in items)+'\n',encoding='utf8')
    print('Included',len(items),'licenses / notices')
