#!/usr/bin/env python3
"""Extract every `anydbver ... deploy ...` command from anydbver docs, skill, evals and DB.
usage: extract_corpus.py <anydbver checkout> <db copy>  -> prints source<TAB>command, sorted, unique per (source,cmd)
"""
import json, os, re, sqlite3, sys
root, dbp = sys.argv[1], sys.argv[2]
START = re.compile(r'(?:\./)?anydbver((?:\s+(?:--?[A-Za-z][\w-]*(?:[= ](?!deploy\b)[^\s`]+)?))*)\s+deploy\b')
SKIPPED = []
def scan(text):
    out = []
    for m in START.finditer(text):
        i = m.end(); q = None; buf = text[m.start():i]
        while i < len(text):
            c = text[i]
            if q:
                buf += c
                if c == q: q = None
                i += 1; continue
            if text.startswith('\\\n', i):
                buf += ' '; i += 2; continue
            if c in '"\'' and text.find(c, i+1) != -1 and '\n' not in text[i:text.find(c, i+1)]:
                q = c; buf += c; i += 1; continue
            if c in '`\n;|)' or text.startswith(' #', i) or text.startswith('&&', i) or text.startswith('  #', i):
                break
            buf += c; i += 1
        raw = re.sub(r'\s+', ' ', buf).strip()
        if any(x in raw for x in ('...', '\u2026', '<', '[', '(')):
            SKIPPED.append(raw); continue
        cmd = raw.rstrip('.,:')
        cmd = re.sub(r'^\./', '', cmd)
        toks = cmd.split()
        if 'deploy' not in toks: continue
        after = toks[toks.index('deploy')+1:]
        if not after or after[0] in ('help',) or after[0].startswith('--keep') and len(after) == 1: continue
        out.append((text.count('\n', 0, m.start()) + 1, cmd))
    return out
rows = set()
SKIPPED = []
files = ['README.md', 'instructions.md', 'CACHING.md', 'MONGO.md', '.claude/skills/anydbver/SKILL.md']
refdir = os.path.join(root, '.claude/skills/anydbver/references')
files += ['.claude/skills/anydbver/references/' + f for f in sorted(os.listdir(refdir))]
for f in files:
    txt = open(os.path.join(root, f), encoding='utf-8').read()
    for ln_no, _ in [(None, None)]:
        pass
    # keep line numbers: scan per original line start
    for ln, cmd in scan(txt):
        rows.add(('%s:%d' % (f, ln), cmd))
ev = json.load(open(os.path.join(root, 'claude-skill-evals/evals.json')))
def walk(o, path):
    if isinstance(o, dict):
        for k, v in o.items(): walk(v, path + [str(k)])
    elif isinstance(o, list):
        for i, v in enumerate(o): walk(v, path + [str(i)])
    elif isinstance(o, str):
        for _, cmd in scan(o): rows.add(('claude-skill-evals/evals.json#' + path[0], cmd))
for e in ev['evals']:
    walk(e, [e.get('id', '?')])
db = sqlite3.connect(dbp)
for tid, cmd in db.execute('select test_id, cmd from tests order by test_id'):
    rows.add(('tests.cmd:%d' % tid, re.sub(r'^\./', '', re.sub(r'\s+', ' ', cmd.strip()))))
for kw, cmd in db.execute('select cmd, deploy from help_examples'):
    rows.add(('help_examples:%s' % kw, cmd.strip()))
def key(r):
    s = r[0]
    m = re.match(r'tests\.cmd:(\d+)', s)
    if m: return (0, int(m.group(1)), '', r[1])
    f, _, ln = s.rpartition(':')
    return (1 if s.startswith('help') else 2, f if ln.isdigit() else s, int(ln) if ln.isdigit() else 0, r[1])
for x in SKIPPED: print('skipped (placeholder or partial): ' + x, file=sys.stderr)
for s, c in sorted(rows, key=key):
    print(s + '\t' + c)
