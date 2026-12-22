#!/bin/bash
# mut.sh pkg file test old new
d=$(mktemp -d /var/tmp/mut.XXXX); python3 -I -c "
import sys,json
p,o,n,d=sys.argv[1:]
s=open(p).read(); assert s.count(o)>=1,'no match'
open(d+'/m.go','w').write(s.replace(o,n,1)); json.dump({'Replace':{p:d+'/m.go'}},open(d+'/o.json','w'))" "$PWD/$2" "$4" "$5" "$d" || exit 1
timeout 100 go test -overlay $d/o.json $1 -run "$3" -count=1 2>&1 | rg '^(ok|FAIL|--- FAIL)|build failed|\.go:\d+:\d+' | head -4; rm -r "$d"
