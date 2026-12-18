#!/usr/bin/env python3
"""Emulate anydbver v0.1.58 pre-deploy validation (cmd/anydbver/anydbver.go validateDeployKeywords,
validateDeployOptions, validateDeployVersions) on every command of corpus.tsv, host arch x86_64.
usage: validate_corpus.py <db> <corpus.tsv>  -> source<TAB>result<TAB>command
"""
import re, shlex, sqlite3, sys
db = sqlite3.connect(sys.argv[1]); ARCH = 'x86_64'
q = lambda s, *a: db.execute(s, a).fetchall()
alias = {a: k for k, a in q('select keyword, alias from keyword_aliases order by 1')}
sub_alias = {a: k for k, a in q('select keyword, alias from subcmd_aliases')}
known_kw = {'os', 'provider'} | {r[0] for r in q('select keyword from keyword_aliases union select alias from keyword_aliases union select cmd from ansible_arguments union select cmd from k8s_arguments')}
go_opts = {'': ['version', 'expose'], 'k3d': ['nodes', 'storage-path', 'host-alias', 'ingress-type', 'ingress', 'registry-cache', 'cpus'], 'coroot-client': ['server', 'user', 'password', 'port']}
known_opt = {}
for c, s in q('select cmd, subcmd from ansible_arguments union select cmd, subcmd from k8s_arguments'):
    known_opt.setdefault(c, set()).add(s)
for c, o in go_opts.items():
    if c: known_opt.setdefault(c, set()).update(o)
LIST_KW = {'mongos-shard', 'mongos-cfg', 'haproxy-pg', 'haproxy-patroni', 'haproxy-galera', 'pgbouncer'}
def is_ver(a):
    if '=' in a: return False
    if a.startswith('node') or a == 'default': return True
    a = a[1:] if a.startswith('v') else a
    return a.startswith('main') or (a[:1].isdigit())
def parse(kw):
    c, o = kw.find(','), kw.find(':')
    if c >= 0 and not (0 <= o < c): kw = kw[:c] + ':' + kw[c+1:]
    p = kw.split(':', 1); cmd = alias.get(p[0], p[0]); rest = p[1] if len(p) > 1 else ''
    args = {}
    if cmd in LIST_KW: return cmd, {'version': rest}
    for i, pair in enumerate(rest.split(',')):
        if i == 0: args['version'] = pair if is_ver(pair) else 'latest'
        kv = pair.split('=', 1); k = sub_alias.get(kv[0], kv[0])
        args[k] = kv[1] if len(kv) == 2 else ''
    if cmd in ('coroot-server', 'pmm-server') and 'docker-image' not in args: args['docker-image'] = ''
    return cmd, args
sources = q('select keyword, display_name, source_table, program from version_sources order by orderno')
bycmd = {}
for s in sources:
    bycmd[s[0]] = s; bycmd[alias.get(s[0], s[0])] = s
def rows(s):
    kw, dn, t, prog = s
    if t == 'docker_hub': return None
    if t == 'k8s_operators_version': return q('select version, "", "" from k8s_operators_version where name=?', prog)
    if t == 'general_version': return q('select version, os, arch from general_version where program=?', prog)
    return q('select version, os, arch from %s' % t)
def canon_os(o):
    o = o.lower()
    if o in ('', 'el8'): return 'el8'
    if o in ('el7', 'el9', 'el10', 'focal', 'jammy', 'noble', 'bookworm'): return o
    return {'20.04': 'focal', 'ubuntu-20.04': 'focal', 'ubuntu20.04': 'focal', '22.04': 'jammy', 'ubuntu-22.04': 'jammy', 'ubuntu22.04': 'jammy',
            '24.04': 'noble', 'ubuntu-24.04': 'noble', 'ubuntu24.04': 'noble', 'debian-12': 'bookworm'}.get(o, '')
def check(args):
    bad = [a for a in args if not a.startswith('node') and a.strip() and (re.split('[:,]', a)[0] or 'x') not in known_kw and re.split('[:,]', a)[0] != '']
    if bad: return 'exit 6 (unknown keyword %s)' % ', '.join(repr(re.split('[:,]', b)[0]) for b in bad)
    probs = []
    for a in args:
        if a.startswith('node') or not a.strip(): continue
        if "'" in a: probs.append('quote in ' + a)
        cmd, kv = parse(a)
        if 'docker-image' in kv or cmd not in known_opt: continue
        vt = a.split(':', 1)[1].split(',', 1)[0] if ':' in a else ''
        for o in kv:
            if o == '' or (o == vt and (is_ver(o) or o == 'latest')): continue
            if o in known_opt[cmd] or o in go_opts['']: continue
            probs.append('%s on %s' % (o, cmd))
    if probs: return 'exit 8 (unknown option %s)' % '; '.join(probs)
    node_os, node = {}, 'node0'
    for a in args:
        if a.startswith('node'): node = a
        elif a.startswith('os:'): node_os[node] = a[3:]
    node = 'node0'
    for a in args:
        if a.startswith('node'): node = a; continue
        cmd, kv = parse(a); v = kv.get('version', '')
        if v in ('', 'latest') or 'docker-image' in kv or cmd not in bycmd: continue
        s = bycmd[cmd]; r = rows(s)
        if r is None: continue
        match = [x for x in r if x[0].startswith(v)] if True else []
        # LIKE 'v%' is case-insensitive and treats _ as a wildcard; versions have no letters that matter here
        if not match: return 'exit 7 (%s %s not in DB)' % (s[1], v)
        if not [x for x in match if x[2] in (ARCH, '', None)]: return 'exit 7 (%s %s has no %s)' % (s[1], v, ARCH)
        osn = canon_os(node_os.get(node, ''))
        if s[2] in ('general_version', 'k8s_operators_version') or osn == '': continue
        oses = sorted({x[1] or '*' for x in match if not (x[2] and x[2] != ARCH)})
        if not oses or osn in oses or '*' in oses: continue
        return 'exit 7 (%s %s not on %s, only %s)' % (s[1], v, osn, ','.join(oses))
    return 'ok'
for line in open(sys.argv[2], encoding='utf-8'):
    src, cmd = line.rstrip('\n').split('\t', 1)
    try: toks = shlex.split(cmd)
    except ValueError: toks = cmd.split()
    pre = toks[:toks.index('deploy')]
    toks = toks[toks.index('deploy') + 1:]
    args = [t for t in toks if not t.startswith('--')]
    if any(t == '--keep' for t in pre):
        print('%s\t%s\t%s' % (src, 'exit 1 (cobra: unknown flag: --keep before deploy)', cmd)); continue
    if src.startswith('tests.cmd'): args = [t.replace('default', 'node0') for t in args]
    print('%s\t%s\t%s' % (src, check(args), cmd))
