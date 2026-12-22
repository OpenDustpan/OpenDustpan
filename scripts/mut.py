# usage: mut.py muts.json ; run each mutant, restore the file each time
import json,subprocess,sys
for m in json.loads(open(sys.argv[1]).read(),strict=False):
    p=m['file']; o=open(p).read()
    assert o.count(m['old'])>=1,(m['name'],'not found')
    open(p,'w').write(o.replace(m['old'],m['new'],1))
    try:
        r=subprocess.run(['go','test',m['pkg'],'-run','^('+m['test']+')$','-count=1'],capture_output=True,text=True)
    finally: open(p,'w').write(o)
    out=(r.stdout+r.stderr)
    build='build failed' in out
    lines=[l.strip() for l in out.splitlines() if l.strip()]
    print(('BUILD' if build else 'KILLED' if r.returncode else 'SURVIVED'),'|',m['name'],'|',m['test'],'|',' '.join(lines[1:3])[:230] if r.returncode else '',flush=True)
