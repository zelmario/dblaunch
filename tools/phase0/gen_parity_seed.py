#!/usr/bin/env python3
"""Regenerate dblaunch docs/PARITY_SEED.md from an anydbver version DB.

usage: python3 -I gen_parity_seed.py <anydbver_version.db> <commit> > PARITY_SEED.md

Everything below is read from the DB with the queries listed in the
"How this file was generated" section, except TEST_NOTES (a hand-kept
assessment of each test case, see docs/analysis/07-version-db-tests.md)
and GO_ONLY (keywords and options handled in Go, cmd/anydbver/anydbver.go).
"""
import re, sqlite3, sys

DB, COMMIT = sys.argv[1], sys.argv[2]
db = sqlite3.connect(DB)
q = lambda s, *a: db.execute(s, a).fetchall()
out = []
w = out.append

def oskey(x):
    x = x or ''
    return (0, int(x[2:]), '') if re.match(r'^el\d+$', x) else (1, 0, x)

def esc(s):
    return s.replace('|', '\\|')

# ---------------------------------------------------------------- version math
def vkey(s):
    s = s.strip().lstrip('v'); s = re.split('[-+]', s)[0]
    r = []
    for p in s.split('.'):
        try: r.append(int(p.strip()))
        except ValueError: r.append(0)
    return r
def vless(a, b):
    A, B = vkey(a), vkey(b); n = max(len(A), len(B))
    return A + [0]*(n-len(A)) < B + [0]*(n-len(B))
def newest(lst):
    b = ''
    for s in lst:
        if b == '' or vless(b, s): b = s
    return b

dbver = q("select version from general_version where program='anydbver' order by version desc limit 1")[0][0]
alias = {a: k for k, a in q('select keyword, alias from keyword_aliases order by 1')}

w('# Parity seed inventory')
w('')
w('Generated from `anydbver_version.db` (anydbver DB version %s, the `general_version` row with `program=\'anydbver\'`) '
  'and the anydbver source at commit `%s` (v%s). The DB shipped in the checkout, `anydbver_version.sql` loaded into an '
  'empty DB, and the installed `~/.config/anydbver/anydbver_version.db` have the same schema and the same rows.' % (dbver, COMMIT, dbver))
w('')
w('**This is a starting point, not the truth.** Every row is read from the version database, which is the runtime input of '
  'anydbver, but what a row does is decided by the Go code and the roles. Where this file and the code disagree, the code wins: '
  'fix this file. The detailed analysis is in `docs/analysis/07-version-db-tests.md`.')
w('')

# ---------------------------------------------------------------- aliases
w('## Keyword aliases (`keyword_aliases`)')
w('')
w('Resolved by `ResolveAlias` (`cmd/anydbver/anydbver.go:927`, `SELECT keyword ... WHERE alias = ? ORDER BY 1 LIMIT 1`). '
  'Unknown tokens pass through unchanged.')
w('')
w('| Alias | Keyword |')
w('|---|---|')
for k, a in q('select keyword, alias from keyword_aliases order by alias'):
    w('| `%s` | `%s` |' % (a, k))
w('')
sub = q('select keyword, alias from subcmd_aliases order by alias')
w('Option aliases (`subcmd_aliases`): ' + ', '.join('`%s` → `%s`' % (a, k) for k, a in sub) +
  '. They apply to every keyword, to the option name only.')
w('')

# ---------------------------------------------------------------- argument tables
LEGEND = ('`*` = always_add (emitted with its default even when the option is absent). `[filter]` = version_filter other than `%`, '
          'a LIKE pattern matched against the option value or the keyword version. `(o2)` = orderno 2: when two rows produce the '
          'same param, the higher orderno wins (`GROUP BY arg HAVING orderno = max(orderno)`, `cmd/anydbver/anydbver.go:804`). '
          'A value given by the user always replaces the default, also for flag rows (`role=cfg` emits `extra_mongo_configsrv=\'cfg\'`); '
          'a flag given without a value emits the default.')

def arg_table(table, title, intro):
    w('## ' + title)
    w('')
    w(intro)
    w('')
    w(LEGEND)
    w('')
    w('| Keyword | Options → param = default |')
    w('|---|---|')
    rows = q('select cmd, subcmd, version_filter, arg, arg_default, orderno, always_add from %s order by cmd, orderno, rowid' % table)
    by = {}
    for r in rows: by.setdefault(r[0], []).append(r)
    for cmd in sorted(by):
        cells = []
        for _, subcmd, vf, arg, dflt, orderno, aa in by[cmd]:
            s = '`%s`' % (subcmd if subcmd else '(none)')
            if vf and vf != '%': s += ' [%s]' % esc(vf)
            s += ' → `%s`' % arg
            if dflt: s += ' = `%s`' % esc(dflt)
            if aa: s += '*'
            if orderno and int(orderno) > 1: s += ' (o%d)' % int(orderno)
            cells.append(s)
        w('| `%s` | %s |' % (cmd, '<br>'.join(cells)))
    w('')

arg_table('ansible_arguments', 'Node keywords (`ansible_arguments`): installed on an OS container',
          'Each keyword becomes `extra_*` inventory variables through `ExecuteQueries` (`cmd/anydbver/anydbver.go:769`). '
          'The `version` default is used only when the keyword has no `version_series` row: an unpinned keyword with series rows '
          'gets the series picked by `resolveUnpinnedForOS` and `defaultSeries` (see below).')
arg_table('k8s_arguments', 'Kubernetes keywords (`k8s_arguments`): passed to `run_k8s_operator.py`',
          'Same query as above, against `k8s_arguments`. A row with an empty `subcmd` matches the empty option that '
          '`ParseDeploymentKeyword` stores for a keyword written without options.')

# ---------------------------------------------------------------- Go-only
w('## Keywords and options with no table row (handled in Go)')
w('')
w('- `os:<osver>` sets the node OS (default `el8`). `canonicalDeployOS` (`cmd/anydbver/versions.go:569`) maps `el7`, `el8`, `el9`, '
  '`el10`, `focal`, `jammy`, `noble`, `bookworm`, `20.04`/`22.04`/`24.04` (with `ubuntu-` and `ubuntu` prefixes) and `debian-12` to a '
  'version table OS; any other value (SLES) skips the per-OS version checks.')
w('- `provider:kubectl` forces the kubectl provider. `os` and `provider` are the only tokens `knownDeployKeywords` accepts without a DB row '
  '(`cmd/anydbver/anydbver.go:1919`).')
w('- Options accepted for every keyword (`goDeployOptions[""]`, `cmd/anydbver/anydbver.go:2155`): `version`, `expose`.')
w('- `k3d` options read in Go: `nodes`, `storage-path`, `host-alias`, `ingress-type`, `ingress`, `registry-cache`, `cpus` '
  '(`ingress` and `ingress-type` also have `k8s_arguments` rows).')
w('- `coroot-client` options read in Go: `server`, `user`, `password`, `port`.')
w('- `pmm-server` (alias `pmm`) and `coroot-server` (alias `coroot`) have only alias rows. `ParseDeploymentKeyword` adds `docker-image` '
  'to them (`cmd/anydbver/anydbver.go:1027`).')
w('- `docker-image[=image[:tag]]` switches the node to the docker-image provider (`pkg/unmodified_docker`). Option validation and version '
  'validation skip any keyword that carries `docker-image` (`cmd/anydbver/anydbver.go:2213`, `cmd/anydbver/anydbver.go:2007`), so '
  'docker-image options such as `port=`, `admin-port=`, `mysql=` and `cpus=` are never checked.')
w('- `cpus=` is honoured on docker-image nodes and on `k3d`, and `k8s-pmm` has its own `cpus` row. On any other keyword it is an unknown option (exit 8).')
w('- A keyword whose canonical name ends in `-operator` creates a k3d cluster on its node when none is there yet (`cmd/anydbver/anydbver.go:2339`).')
w('- Keywords whose "version" is a raw node list and is not split on commas: `mongos-shard`, `mongos-cfg`, `haproxy-pg`, '
  '`haproxy-patroni`, `haproxy-galera`, `pgbouncer` (`cmd/anydbver/anydbver.go:988`).')
w('- Validation skips every argument that starts with `node`. `default` is not a node token: a bare `default` argument fails as an '
  'unknown keyword (exit 6). As an option value, `default` means node0.')
w('- Legacy tokens from the Python/LXD anydbver (`install`, `cache:`, `hostname:`, standalone `replica-set:`, `master:`, `shardsrv`, '
  '`configsrv`) are unknown keywords and fail with exit 6.')
w('')

# ---------------------------------------------------------------- series
w('## Default version series (`version_series`)')
w('')
w('An unpinned keyword (no version, or `latest`) is resolved in two steps. `resolveUnpinnedForOS` (`cmd/anydbver/versions.go:739`) pins the '
  'newest `lts` series, else the newest `ga` series, and when the node OS has no build of that series it pins the newest lts (else ga) '
  'series the OS has. It only does this for keywords whose `version_sources` table has an OS column. `defaultSeries` '
  '(`cmd/anydbver/anydbver.go:1058`) then fills in the newest lts, else ga, series with no OS check. `preview` and `eol` series are never '
  'picked, and a keyword with no series row falls back to the `version` default of its argument row.')
w('')
w('| Keyword | Series:status | Unpinned default |')
w('|---|---|---|')
for (kw,) in q('select distinct keyword from version_series order by 1'):
    ss = q('select series, status from version_series where keyword=? order by series', kw)
    ss.sort(key=lambda r: vkey(r[0]))
    lts = [s for s, st in ss if st == 'lts']; ga = [s for s, st in ss if st == 'ga']
    d = newest(lts) or newest(ga)
    w('| `%s` | %s | %s (%s) |' % (kw, ', '.join('%s:%s' % r for r in ss), d, 'lts' if newest(lts) else 'ga'))
w('')

src = {}
for kw, t, prog, dn in q('select keyword, source_table, program, display_name from version_sources order by orderno'):
    src[alias.get(kw, kw)] = (t, prog)
def rows_of(t, prog):
    if t == 'general_version': return q('select version, os, arch from general_version where program=?', prog)
    return q('select version, os, arch from %s' % t)
def oses_for(r, v, arch):
    s = set()
    for ver, o, a in r:
        if ver.startswith(v) and not (a and a != arch): s.add(o or '*')
    return s
def effective(kw, arch):
    ser = {}
    for s, st in q("select series, status from version_series where keyword=? and status in ('lts','ga')", kw): ser.setdefault(st, []).append(s)
    d = newest(ser.get('lts', [])) or newest(ser.get('ga', []))
    t, prog = src.get(kw, (None, None))
    if t is None or t in ('general_version', 'k8s_operators_version', 'docker_hub'):
        return None
    r = rows_of(t, prog)
    res = []
    for o in sorted({o for _, o, a in r if not a or a == arch}, key=oskey):
        def av(s):
            x = oses_for(r, s + '.', arch) or oses_for(r, s, arch)
            return o in x or '*' in x
        if av(d): res.append('%s %s' % (o, d)); continue
        best = ''
        for st in ('lts', 'ga'):
            for s in ser.get(st, []):
                if av(s) and (best == '' or vless(best, s)): best = s
            if best: break
        res.append('%s **%s**' % (o, best) if best else '%s %s (no build: the role fails)' % (o, d))
    return res
w('What an unpinned keyword deploys per node OS (bold: pinned to another series because the default has no build there):')
w('')
w('| Keyword | x86_64 | aarch64 |')
w('|---|---|---|')
for (kw,) in q('select distinct keyword from version_series order by 1'):
    a, b = effective(kw, 'x86_64'), effective(kw, 'aarch64')
    if a is None:
        w('| `%s` | any OS: default series, no per-OS pin (`%s`) | same |' % (kw, src.get(kw, ('none',))[0]))
    else:
        w('| `%s` | %s | %s |' % (kw, ', '.join(a), ', '.join(b) or 'no rows'))
w('')
w('Keywords with a `version_sources` row but no series (`percona-xtrabackup`, `mydb`, and the general_version tools) use the `version` '
  'default of their argument row when unpinned.')
w('')

# ---------------------------------------------------------------- version sources
w('## Version sources (`version_sources`)')
w('')
w('Read by `anydbver versions` and by version validation (`cmd/anydbver/versions.go:51`). The keyword column is the short name; validation '
  'also indexes it by its alias target.')
w('')
w('| Keyword | Display name | Table | Program filter | strip_build | Valid deploy keyword |')
w('|---|---|---|---|---|---|')
known_kw = {r[0] for r in q('select keyword from keyword_aliases union select alias from keyword_aliases union select cmd from ansible_arguments union select cmd from k8s_arguments')}
for kw, dn, t, prog, sb, _ in q('select keyword, display_name, source_table, program, strip_build, orderno from version_sources order by orderno'):
    w('| `%s` | %s | `%s` | %s | %s | %s |' % (kw, dn, t, '`%s`' % prog if prog else '', sb, 'yes' if kw in known_kw else '**no** (`versions` prints a `deploy with %s:...` tip that fails with exit 6)' % kw))
w('')

# ---------------------------------------------------------------- OS per product
w('## OS and architecture per product (row counts)')
w('')
w('Roles select a row with `os = <dist>` and `arch = <ansible_architecture>` (barman omits the arch filter). The `os` column values are the '
  'only OS names a package install can succeed on.')
w('')
w('| Table | Rows | OS: x86_64 / aarch64 rows |')
w('|---|---|---|')
tables = ['percona_server_version', 'percona_xtradb_cluster_version', 'mysql_server_version', 'mariadb_version', 'mydb_version',
          'percona_server_mongodb_version', 'mongodb_version', 'postgresql_version', 'percona_postgresql_version',
          'percona_xtrabackup_version', 'percona_backup_mongodb_version', 'clickhouse_version']
def oscell(rows):
    by = {}
    for o, a, n in rows: by.setdefault(o, {})[a] = n
    order = sorted(by, key=oskey)
    return ', '.join('%s %s/%s' % (o or '(none)', by[o].get('x86_64', 0), by[o].get('aarch64', 0)) for o in order)
for t in tables:
    n = q('select count(*) from %s' % t)[0][0]
    w('| `%s` | %d | %s |' % (t, n, oscell(q('select os, arch, count(*) from %s group by os, arch' % t))))
for (p,) in q("select distinct program from general_version where program <> 'anydbver' order by 1"):
    n = q('select count(*) from general_version where program=?', p)[0][0]
    w('| `general_version` `%s` | %d | %s |' % (p, n, oscell(q('select os, arch, count(*) from general_version where program=? group by os, arch', p))))
for (nm,) in q('select distinct name from k8s_operators_version order by 1'):
    vs = [v for (v,) in q('select version from k8s_operators_version where name=?', nm)]
    w('| `k8s_operators_version` `%s` | %d | no OS or arch; newest %s |' % (nm, len(vs), newest([v for v in vs if v[:1].isdigit()])))
w('')

# ---------------------------------------------------------------- help examples
w('## Help examples (`help_examples`)')
w('')
w('Printed by `anydbver deploy help` together with every `tests.cmd` that names a keyword or alias followed by a space or a colon '
  '(`cmd/anydbver/anydbver.go:2562`).')
w('')
w('| Keyword | Deploy command |')
w('|---|---|')
for k, d in q('select cmd, deploy from help_examples order by cmd, deploy'):
    w('| `%s` | `%s` |' % (k, esc(d)))
w('')

# ---------------------------------------------------------------- tests
TEST_NOTES = {
 1: 'psql `select version()` matches 12.17', 2: 'psql `select version()` matches 12.17', 3: 'psql `select version()` matches 13.5',
 4: 'psql `select version()` matches 14', 5: 'host kubectl waits for pod `cluster1-mysql-0` ready', 6: '`sh.status()` on node9 lists rs1',
 7: 'legacy `mongo` shell `sh.status()` on node9 lists rs1', 9: 'weak: any Running pod in `pgo`',
 10: 'GR members ONLINE through the router port 6446 on node2', 11: '`orchestrator-client` topology contains `ok`',
 12: '`wsrep_cluster_size` is 3 on node1', 13: '`wal_level` logical in the EL data dir and a `walreceiver` row on node0',
 14: '`wal_level` logical in the EL data dir and a `walreceiver` row on node0', 15: '`pbm version` prints Version',
 16: 'weak: any Running pod in `pxc`', 17: 'weak: any Running pod in `pgo`',
 18: '**no-op**: the case only echoes a string, nothing runs on a node, it always passes',
 19: '`proxysql --version` on node2', 20: '`sysbench --version` on node1', 21: '`repmgr cluster show` has 3 running rows',
 22: 'key written on node0 is read on node1 after 10 s', 23: '`patronictl list` shows running',
 26: '3 GR members ONLINE', 27: '`Slave_SQL_Running: Yes` on node1', 28: 'two cases: node0 has a replica on 3306, `wsrep_cluster_size` is 3',
 29: 'node0 `show slave hosts` lists port 3306', 30: '`gtid_mode` OFF on node1', 31: 'pgBackRest backup, then `info` shows status ok',
 32: '`run_sysbench.sh` on node3 prints transactions', 33: '`pmm-admin list` on node2 shows mysql',
 34: 'pgBackRest backup to MinIO, `info` shows status ok',
 40: '**fragile**: sysbench run against a hard-coded `172.18.0.3`', 41: '`pbm status` shows S3 storage',
 43: 'only the exit code of `barman backup node0` after 60 s', 44: 'only the exit code of `barman backup node0` after 60 s',
 45: '**no-op**: escaped quotes make the pipe run on the host, node3 gets empty input, it always passes',
 48: '`patronictl list`, `pgbackrest info`, HAProxy stats page and a query through pgbouncer',
 56: 'version starts with 26.8', 57: 'ReplicatedMergeTree row inserted on node0 is counted on node2',
 58: '`system.clusters` has 2 rows for cluster1', 59: 'mongot `/health` on node1 is SERVING',
}
OPERATOR_SUFFIX = '-operator'
def node_layout(cmd):
    toks = cmd.replace('"', ' ').split()
    toks = toks[toks.index('deploy') + 1:]
    nodes, cur = {}, 'node0'
    for t in toks:
        if t.startswith('node') and '=' not in t and ':' not in t: cur = t; nodes.setdefault(cur, []); continue
        nodes.setdefault(cur, []).append(t)
    kinds = []
    for n, items in nodes.items():
        if not items: continue
        osv = 'el8'; kind = None
        for it in items:
            c = alias.get(re.split('[:,]', it)[0], re.split('[:,]', it)[0])
            if c == 'os': osv = it[3:]
            elif 'docker-image' in it or c in ('pmm-server', 'coroot-server'): kind = 'docker-image'
            elif c == 'k3d' or c.endswith(OPERATOR_SUFFIX) or c in ('k8s-minio', 'cert-manager', 'k8s-pmm', 'k8s-pmm-ha'): kind = kind or 'k3d'
        kinds.append(kind or osv)
    agg = {}
    for k in kinds: agg[k] = agg.get(k, 0) + 1
    return ', '.join('%s x%d' % (k, n) if n > 1 else k for k, n in sorted(agg.items()))

w('## Built-in tests (`tests` / `test_cases`)')
w('')
w('`anydbver test <name|all|list>` reads them (`cmd/anydbver/anydbver.go:203`). Both queries rewrite `./anydbver` to `anydbver` and '
  '`default` to `node0`, and the case query also rewrites `anydbver ssh` to `anydbver exec`, so the old `./anydbver ssh` cases still run '
  'through `exec`. "Nodes" counts the nodes per kind: an OS name is a full OS node (el8 when no `os:` is given). Check column: '
  'what the case really verifies; "none" means the test has no `test_cases` row.')
w('')
w('| ID | Name | Deploy command | Nodes | Check |')
w('|---|---|---|---|---|')
cases = {}
for tid, c in q('select test_id, cmd from test_cases order by 1, 2'): cases.setdefault(tid, []).append(c)
for tid, name, cmd in q('select test_id, test_name, cmd from tests order by 1'):
    c = re.sub(r'\s+', ' ', cmd.strip())
    note = TEST_NOTES.get(tid, 'none') if tid in cases else '**none**'
    w('| %d | %s | `%s` | %s | %s |' % (tid, esc(name), esc(c), node_layout(c), note))
w('')

# ---------------------------------------------------------------- how generated
w('## How this file was generated')
w('')
w('`gen_parity_seed.py` (a Phase 0 scratch script, kept outside the repository next to `extract_corpus.py` and `validate_corpus.py`) reads a copy of the version DB with these queries and prints this file:')
w('')
w('- Aliases: `select keyword, alias from keyword_aliases order by alias`; `select keyword, alias from subcmd_aliases`.')
w('- Arguments: `select cmd, subcmd, version_filter, arg, arg_default, orderno, always_add from ansible_arguments` (and `k8s_arguments`) '
  '`order by cmd, orderno, rowid`.')
w('- Series: `select series, status from version_series where keyword = ?`. Per-OS defaults replay `resolveUnpinnedForOS` over '
  '`select version, os, arch from <version_sources.source_table>` (with `where program = ?` for `general_version`).')
w('- Sources: `select keyword, display_name, source_table, program, strip_build, orderno from version_sources order by orderno`.')
w('- OS coverage: `select os, arch, count(*) from <table> group by os, arch` for each package table and each `general_version` program.')
w('- Help examples: `select cmd, deploy from help_examples order by cmd, deploy`.')
w('- Tests: `select test_id, test_name, cmd from tests order by 1` and `select test_id, cmd from test_cases order by 1, 2`. The check '
  'column is a hand-kept assessment (`TEST_NOTES` in the script).')
w('- DB version: `select version from general_version where program=\'anydbver\' order by version desc limit 1`.')
w('')
text = '\n'.join(out) + '\n'
bad = [ch for ch in ('\u2014', '\u2013') if ch in text]
if bad or ' - ' in re.sub(r'`[^`]*`', '', text):
    sys.exit('writing rule violation: %r' % (bad or 'spaced hyphen'))
sys.stdout.write(text)
