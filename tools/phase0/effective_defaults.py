#!/usr/bin/env python3
"""Effective version of an unpinned keyword per OS (x86_64), emulating defaultSeries
(cmd/anydbver/anydbver.go:1056) and resolveUnpinnedForOS (cmd/anydbver/versions.go:731)."""
import sqlite3, sys, re
db = sqlite3.connect(sys.argv[1]); ARCH = sys.argv[2] if len(sys.argv) > 2 else 'x86_64'
q = lambda s, *a: db.execute(s, a).fetchall()
def vkey(s):
    s = s.strip().lstrip('v'); s = re.split('[-+]', s)[0]
    out = []
    for p in s.split('.'):
        try: out.append(int(p.strip()))
        except ValueError: out.append(0)
    return out
def vless(a, b):
    A, B = vkey(a), vkey(b); n = max(len(A), len(B)); A += [0]*(n-len(A)); B += [0]*(n-len(B)); return A < B
alias = {a: k for k, a in q('select keyword, alias from keyword_aliases')}
src = {}
for kw, t, prog in q('select keyword, source_table, program from version_sources'):
    src[kw] = (t, prog); src[alias.get(kw, kw)] = (t, prog)
def rows(t, prog):
    if t == 'general_version': return q('select version, os, arch from general_version where program=?', prog)
    if t in ('k8s_operators_version', 'docker_hub'): return []
    return q('select version, os, arch from %s' % t)
def oses_for(r, v):
    s = set()
    for ver, o, a in r:
        if not ver.startswith(v): continue
        if a and a != ARCH: continue
        s.add(o or '*')
    return s
def newest(l):
    b = ''
    for s in l:
        if b == '' or vless(b, s): b = s
    return b
print('keyword\tdefault (any OS)\tper-OS effective')
for (kw,) in q('select distinct keyword from version_series order by 1'):
    ser = {}
    for s, st in q("select series, status from version_series where keyword=? and status in ('lts','ga')", kw): ser.setdefault(st, []).append(s)
    d = newest(ser.get('lts', [])) or newest(ser.get('ga', []))
    t, prog = src.get(kw, (None, None))
    if t is None or t in ('general_version', 'k8s_operators_version'):
        print('%s\t%s\t(no per-OS pin: %s)' % (kw, d, t or 'no version_sources row')); continue
    r = rows(t, prog); allos = sorted({o for _, o, a in r if (not a or a == ARCH)})
    per = []
    for o in allos:
        av = lambda s: (o in (oses_for(r, s + '.') or oses_for(r, s))) or ('*' in (oses_for(r, s + '.') or oses_for(r, s)))
        if av(d): per.append('%s=%s' % (o, d)); continue
        best = ''
        for st in ('lts', 'ga'):
            for s in ser.get(st, []):
                if av(s) and (best == '' or vless(best, s)): best = s
            if best: break
        per.append('%s=%s' % (o, best or '%s(none, role fails)' % d))
    print('%s\t%s\t%s' % (kw, d, ', '.join(per)))
