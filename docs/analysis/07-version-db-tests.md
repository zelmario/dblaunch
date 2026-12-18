# 07. Version database, built-in tests and documented behaviour

Scope: the SQLite version database of anydbver v0.1.58 (commit `4ed34c7`), every piece of code that reads it, the built-in tests, and every behaviour the README, `instructions.md`, `CACHING.md`, `MONGO.md`, the agent skill (`.claude/skills/anydbver/**`) and `claude-skill-evals/evals.json` rely on. Paths without a prefix are relative to the anydbver checkout. `table.column` names a DB column.

Method. The DB was copied out of the checkout and queried with `sqlite3` 3.45.1 (anydbver links `modernc.org/sqlite` v1.30.1, `go.mod`). `ExecuteQueries` was replayed in the SQLite shell to check edge cases. Pre-deploy validation was replayed in Python over every deploy command found in the docs (see "Deploy command corpus"). The only anydbver commands run were read-only ones (`--version`, `deploy help`, `deploy help <kw>`, `test list`, `versions`), with `XDG_CONFIG_HOME` and `XDG_CACHE_HOME` pointing at a scratch copy so the user's state was not touched.

## 1. Where the version DB lives, how it is versioned, what `update` does

### 1.1 Three copies, one content

| Copy | Result |
|---|---|
| `anydbver_version.db` in the checkout | DB version 0.1.58 (`general_version` row with `program='anydbver'`) |
| `anydbver_version.sql` in the checkout, loaded into an empty DB | same schema (`.schema` diff empty), same rows in all 24 tables (sorted row dumps identical). Only the row order of the dump differs. |
| `~/.config/anydbver/anydbver_version.db` (the user's installed DB) | byte-identical to the checkout DB (same MD5) |

The user's config dir also holds ten hand-made backups (`anydbver_version.db.bak*`, `.pre-*`). `update` makes no backup (section 1.3), so these were created by hand.

### 1.2 Path and automatic download

- `GetDatabasePath` (`pkg/common/profile.go:163`) returns `anydbver_version.db` in the directory of the config file: `./.anydbver` when that file exists in the current directory, else `$XDG_CONFIG_HOME/anydbver/config` (default `~/.config/anydbver/config`, created with `PROVIDER=docker` when missing, `pkg/common/profile.go:53`). With a local `./.anydbver` the DB is `./anydbver_version.db`.
- When the DB file does not exist, `GetDatabasePath` downloads it on the spot (`pkg/common/profile.go:166`). `GetDatabasePath` is called from the root `PersistentPreRun` (`cmd/anydbver/anydbver.go:2844`), so any subcommand can trigger the download.
- During a deploy the file is bind-mounted into the Ansible container as `/vagrant/anydbver_version.db` (`cmd/anydbver/anydbver.go:1555`). The roles read it again at run time through the `theredgreek.sqlite.sqlite` lookup with `path=playbook_dir+"/anydbver_version.db"` (for example `roles/postgresql/vars/main.yml:42`).
- The cache image key hashes the whole DB file (`versionDatabaseHash`, `cmd/anydbver/cacheimage.go:93`), so any DB change invalidates every cache image.

### 1.3 `update` and `update <program>`

`update` with no argument (`cmd/anydbver/anydbver.go:2926`):

1. `os.Remove(dbFile)`.
2. `UpdateSqliteDatabase` (`pkg/common/profile.go:147`) downloads `https://github.com/zelmario/anydbver/raw/master/anydbver_version.sql` (constant at `pkg/common/profile.go:22`) to a temp file, opens a new DB at the same path and runs the whole script with one `db.Exec` (`pkg/common/profile.go:137`).

Consequences, all part of today's behaviour:

- The DB always comes from the `master` branch, not from the release tag of the binary. A binary and its DB can therefore be out of step in both directions, which is why the root command warns (section 1.4).
- The HTTP status is not checked (`pkg/common/profile.go:97`). A 404 page is executed as SQL, fails, and `logger.Fatal("Copy anydbver_version.db to", dbpath)` exits 1 with the two strings glued together (`Copy anydbver_version.db to/home/...`, `pkg/common/profile.go:156`), leaving a partial DB file behind.
- A network failure in step 2 only logs `Failed to download version database SQL script` and returns (`pkg/common/profile.go:150`): the old DB is already deleted, and the next command downloads again.
- `update` replaces local edits, including rows added by `update <program>`.
- The `Short` help text says the file comes from `.../blob/master/anydbver_version.sql` (`cmd/anydbver/anydbver.go:2928`), the code uses `.../raw/master/...`.

`update <program>` (`versionfetch.VersionFetch`, `pkg/version_fetch/version_fetch.go:13`) does not take a URL, contrary to `docs/BRIEF.md` section 4. It takes a `download_sites.program` value, scrapes each matching repository and `REPLACE`s rows into the local DB:

| Program | Sources (`download_sites`) | Writes to |
|---|---|---|
| `postgresql` | 46 rows: PGDG yum `repodata` per EL 8/9/10 and arch, and PGDG apt `Packages` for jammy, noble, bookworm | `postgresql_version` (`pkg/version_fetch/version_fetch.go:82`, `:224`) |
| `mariadb` | 1 row: `dlm.mariadb.com` 11.rolling bookworm `Packages.gz` | `mariadb_version` |
| `pmm-client` | 6 rows: `repo.percona.com/pmm3-client` EL 8/9/10, x86_64 and aarch64 | `general_version` with `program='pmm-client'` |
| `percona-postgresql` | 1 row: url `http://repo.percona.com/`, pattern `ppg-([0-9.]+` (unbalanced parenthesis) | nothing: the URL is not a repository, and the program has no case in either switch (`pkg/version_fetch/version_fetch.go:80`, `:222`). Silent no-op. |
| anything else | no rows | nothing, exit 0, no message |

Each source prints `OS: <os>, Program: <p>, Packages: <n>, Versions: <m>` or `Warning: skipping <url> for <p> <os>: <err>` (`pkg/version_fetch/version_fetch.go:32`, `:98`, `:245`).

### 1.4 DB version and the version nag

`ReadDatabaseVersion` (`cmd/anydbver/anydbver.go:894`) reads `select version from general_version where program='anydbver' order by version desc LIMIT 1` (text order, harmless with one row). The root `PersistentPreRun` (`cmd/anydbver/anydbver.go:2839`) compares it with the binary version (leading `v` stripped, `dev` and `unknown` skipped) using `versionLess`:

- DB older: `Version database update is available for <path> . Run anydbver update to see latest versions` (note the space before the period, `cmd/anydbver/anydbver.go:2851`).
- DB newer: `anydbver <db> is available, this binary is <bin>. Keywords added after <bin> will not deploy until you download the latest release from https://github.com/zelmario/anydbver/releases` (`cmd/anydbver/anydbver.go:2858`).

Both go through `logger` (stdout, with a timestamp). dbLaunch reads the same DB, so its own version number decides which nag it prints on every command (open question 1).

## 2. Table inventory

| Table | Rows | Purpose | Read by |
|---|---|---|---|
| `ansible_arguments` | 176 | Option to `extra_*` inventory variable mapping for OS-node keywords | `ExecuteQueries` (`cmd/anydbver/anydbver.go:769`), keyword and option validation (`:1932`, `:2178`), defaults (`:2457`), completion (`:1470`), `deploy help` (`:2575`, `:2627`, `:2696`), cache keys (`cmd/anydbver/cacheimage.go:120`) |
| `k8s_arguments` | 79 | Option to `run_k8s_operator.py` flag mapping | same query (`cmd/anydbver/anydbver.go:1305`, `:1314`), validation, `deploy help` |
| `keyword_aliases` | 28 | Keyword aliases | `ResolveAlias` (`cmd/anydbver/anydbver.go:926`), validation, completion, `deploy help`, `versions` |
| `subcmd_aliases` | 1 | Option name aliases (`primary` to `master`) | `ParseDeploymentKeyword` (`cmd/anydbver/anydbver.go:1006`) |
| `version_series` | 55 | lts/ga/preview/eol status per series, drives unpinned versions | `defaultSeries` (`cmd/anydbver/anydbver.go:1058`), `seriesByStatus` (`cmd/anydbver/versions.go:829`) |
| `version_sources` | 24 | Which table holds the versions of a short keyword, for `versions` and validation | `loadVersionSources` (`cmd/anydbver/versions.go:51`) |
| `tests` | 59 | Built-in test deploy commands | `FetchTests` (`cmd/anydbver/anydbver.go:203`), `deploy help` |
| `test_cases` | 42 | Shell checks run after a test deploy (no primary key, test 28 has two rows) | `FetchTestCases` (`cmd/anydbver/anydbver.go:239`) |
| `help_examples` | 18 | Extra examples for `deploy help` | `cmd/anydbver/anydbver.go:2591`, `:2775` |
| `download_sites` | 54 | Repository URLs scraped by `update <program>` | `getProgramUrls` (`pkg/version_fetch/version_fetch.go:259`) |
| `general_version` | 462 | DB version row, plus versions of tools without their own table (pmm-client, percona-proxysql, percona-orchestrator, sysbench, percona-search-mongodb) | `ReadDatabaseVersion`, `versions`, validation, `resolveReleasePrefixes` (`cmd/anydbver/versions.go:674`), roles `tools_and_monitoring` (`roles/tools_and_monitoring/vars/main.yml:7`) and `mongodb` (`roles/mongodb/vars/main.yml:85`) |
| `k8s_operators_version` | 147 | Operator tags (no OS, no arch) | `versions` and validation only. Nothing in the deploy path reads it. |
| `percona_server_version` | 337 | PS package rows | `roles/mysql/vars/main.yml:12` |
| `percona_xtradb_cluster_version` | 237 | PXC package rows | `roles/mysql/vars/main.yml:14` |
| `mysql_server_version` | 308 | Oracle MySQL package rows | `roles/mysql/vars/main.yml:16` |
| `mydb_version` | 2 | MyDB package rows | `roles/mysql/vars/main.yml:18` |
| `mariadb_version` | 508 | MariaDB package rows | `roles/mariadb/vars/main.yml:13` |
| `percona_server_mongodb_version` | 571 | PSMDB package rows | `roles/mongodb/vars/main.yml:62` |
| `mongodb_version` | 665 | MongoDB Community package rows | `roles/mongodb/vars/main.yml:65` |
| `postgresql_version` | 1632 | PGDG package rows | `roles/postgresql/vars/main.yml:40`, `roles/barman/vars/main.yml:3` |
| `percona_postgresql_version` | 608 | Percona PG package rows | same two queries |
| `percona_xtrabackup_version` | 154 | PXB package rows | `roles/mysql/vars/main.yml:23` |
| `percona_backup_mongodb_version` | 137 | PBM versions | `roles/mongodb/vars/main.yml:72` |
| `clickhouse_version` | 4506 | ClickHouse package rows | `roles/clickhouse/vars/main.yml:8` |

No Python tool used at deploy time reads the DB. `tools/run_k8s_operator.py` gets everything through `k8s_arguments` flags. The three `tools/repro/gen_*_rows.py` scripts (`tools/repro/gen_version_rows.py:75`, `tools/repro/gen_pg_rows.py:54`, `gen_clickhouse_rows.py`) are maintainer tools that read the DB to write new `INSERT` lines. They are not user-visible.

The schema is in `anydbver_version.sql`. Notable constraints: `ansible_arguments.arg_type` has `CHECK(arg_type IN('VERSION','NODE','URL','CONST',''))`, `k8s_arguments` has no check and uses `TYPE`, `CLUSTER_NAME`, `NAMESPACE`, `DB_VERSION`; `version_series.status` has `CHECK(status IN ('lts','ga','preview','eol'))`; every package table has `PRIMARY KEY(version, os, arch)`; `keyword_aliases`, `subcmd_aliases`, `help_examples`, `test_cases` and `download_sites` have no key.

## 3. Argument tables

### 3.1 Columns

`cmd` (canonical keyword), `subcmd` (option name; `version` for the version slot; empty for rows that must always match), `version_filter` (LIKE pattern), `arg_type`, `arg` (the emitted name: `extra_*` or `--flag`), `arg_default`, `orderno` (1 or 2), `always_add` (1, 0 or NULL).

`arg_type` is read in one place only: `resolveUnpinnedVersion` looks up `arg_type = 'VERSION'` to print the operator default (`cmd/anydbver/anydbver.go:1114`). Everything else ignores it, so values such as `NODE` on `role` rows (`ansible_arguments` rowid 55, 56, 65, 66) have no effect.

### 3.2 The query (`ExecuteQueries`, `cmd/anydbver/anydbver.go:769`)

Parsed options go into a temporary table `provided_subcmd(subcmd, val)`, then:

```sql
SELECT aa.arg || CASE COALESCE(NULLIF(ps.val,''),aa.arg_default) WHEN '' THEN ''
       ELSE "='" || COALESCE(NULLIF(ps.val,''),aa.arg_default) || "'" END
FROM <table> aa LEFT JOIN provided_subcmd ps ON aa.subcmd = ps.subcmd
WHERE aa.cmd=? AND (always_add OR aa.subcmd = ps.subcmd)
  AND ((ps.val is not null AND ps.val LIKE aa.version_filter) or ? LIKE aa.version_filter)
GROUP BY arg HAVING orderno = max(orderno);
```

The second `?` is `values["version"]`. Results are joined with spaces. Behaviour verified by replaying the query:

1. A row is emitted when it is `always_add` or when the user gave the option, and when either the user's value or the keyword version matches `version_filter`. So `percona-xtradb-cluster` rowid 101 (`opts-file`, filter `5.7%`, `always_add`) turns `pxc:5.7` into `extra_db_opts_file='mysql/pxc5657.cnf'`, and `role` rows (filters `shard` and `cfg`) fire only on the matching value.
2. A user value always replaces the default, also for flag-like rows: `psmdb:8.0,role=cfg` emits `extra_mongo_configsrv='cfg'`, not `'1'`. A flag given without a value (`galera`) emits the default.
3. An option value that matches no row (`role=foo`) is dropped without error. Validation only checks option names (section 5.3).
4. Two rows that produce the same `arg`: SQLite's bare-column rule for `max()` makes the higher `orderno` row win, so `ps:8.0,group-replication` gets `extra_db_opts_file='mysql/gr.cnf'` (rowid 8, orderno 2) over the `opts-file` default (rowid 5). When both rows have the same `orderno` the winner is undefined. That happens with `mariadb:...,galera,nogtid` (rowids 118 and 122 both write `extra_replication_type` at orderno 2), and the rows are inserted from a Go map, so the result can change between runs.
5. A `k8s_arguments` row with an empty `subcmd` (the `--operator` rows) matches because `ParseDeploymentKeyword` stores an empty option for a keyword with no options (`cmd/anydbver/anydbver.go:1000`); it is also `always_add`.
6. The emitted text quotes every value with single quotes, which is why `quotedDeployValues` rejects a `'` in any argument with exit 8 (`cmd/anydbver/anydbver.go:2264`).
7. The output order is the `GROUP BY arg` order (alphabetical by `arg`).

### 3.3 Version slot

`ParseDeploymentKeyword` (`cmd/anydbver/anydbver.go:974`) puts the first comma field in `version` when `IsDeploymentVersion` accepts it (starts with a digit, `v` plus digit, `main`, `node`, or is `default`, and contains no `=`; `cmd/anydbver/anydbver.go:836`), otherwise `version=latest`. `resolveUnpinnedVersion` (`cmd/anydbver/anydbver.go:1087`) then removes `latest` and puts the default series in its place (section 5.2). With no series the `version` key is absent, the `version` row's `arg_default` fills the value (`always_add`), and `? LIKE version_filter` sees an empty string.

## 4. Aliases

`ResolveAlias` runs `SELECT keyword FROM <tbl> WHERE alias = ? ORDER BY 1 LIMIT 1` and returns the input unchanged when no row matches (`cmd/anydbver/anydbver.go:926`). The 28 keyword aliases and the single option alias (`primary` to `master`, applied to every keyword) are listed in `docs/PARITY_SEED.md`.

- Every alias target is a keyword with argument rows, except `pmm-server` (alias `pmm`), `coroot-server` (alias `coroot`) and `coroot-client` (alias `coroot-agent`), which exist only through these alias rows and are handled in Go. Validation accepts them because `knownDeployKeywords` unions both columns of `keyword_aliases` (`cmd/anydbver/anydbver.go:1932`).
- `keyword_aliases` has no key, and no alias maps to two keywords today, so `ORDER BY 1 LIMIT 1` never has to choose.
- `deploy help keywords` (`printKeywordList`, `cmd/anydbver/anydbver.go:2617`) lists only `cmd` values of the two argument tables: `pmm-server`, `coroot-server`, `coroot-client` and every alias are missing from the "authoritative" list the docs point to (`instructions.md:157`).
- Completion (`fetchDeployCompletions`, `cmd/anydbver/anydbver.go:1453`) completes options only when the text before `:` is an alias (`where cmd=(select keyword from keyword_aliases where alias='%s')`), so `percona-server:<TAB>` completes nothing while `ps:<TAB>` works. The query is built with `fmt.Sprintf` and writes a log to `/tmp/anydbver.log`.

## 5. Version resolution

### 5.1 Order of the steps in `deploy`

`cmd/anydbver/anydbver.go:3024`: `deploy help` short-circuit, then `validateDeployKeywords` (exit 6), `validateDeployOptions` (exit 8), `validateDeployVersions` (exit 7), `resolveReleasePrefixes`, `resolveUnpinnedForOS`, and only then the implicit destroy (`:3039`). Inside `deployHost`, `resolveUnpinnedVersion` and `ExecuteQueries` build the inventory line. The roles finally pick one package row.

### 5.2 Unpinned keywords

- `resolveUnpinnedForOS` (`cmd/anydbver/versions.go:739`): for a keyword with a `version_sources` row whose table has an OS column (not `general_version`, not `k8s_operators_version`), not `docker-image`, on an OS that `canonicalDeployOS` knows: take the newest `lts` series, else the newest `ga` series. If the node OS has no build of it (`availableOn` tries the prefix `series.` then `series`), pin the newest lts series the OS has, else the newest ga one, and log `<kw>: no version given, deploying <s> (newest <LTS|GA> series on <os>, <default> has no <os> build)` (`cmd/anydbver/versions.go:804`). If no series fits, the argument is left alone and the role fails later.
- `defaultSeries` (`cmd/anydbver/anydbver.go:1058`): newest lts, else newest ga, with no OS check. Logged once per keyword as `<kw>: no version given, deploying <s> (newest <LTS|GA> series)`. For `k8s_arguments` keywords without series it logs `<kw>: no version given, deploying <default> (default)` (`:1115`).
- "Newest" is `versionLess` (`cmd/anydbver/anydbver.go:857`): numeric per dot component, suffix after `-` or `+` ignored.
- `docs/BRIEF.md` says the newest series "that exists for the node OS". That holds only for per-OS tables. `pmm-client` and `percona-search-mongodb` (both in `general_version`) always get series 3 and 1.79, whatever the OS.

The effective default per OS and arch is in `docs/PARITY_SEED.md`. Highlights: `pg` deploys 19 on el9/el10/Debian/Ubuntu but 18 on el8 and 15 on el7; `ppg` deploys 19 on el8 (not 18 as `products.md:153` says) and 16 on el7; `ps`, `psmdb`, `pxc` and `mysql` have no default on el7 (and `ps` none on Debian/Ubuntu), so a bare keyword there fails inside the role.

Tools without series use the `arg_default` of their `version` row, which is often not the newest build: `percona-proxysql` 2.6.3-1.1 (newest 2.7.3-1.2), `percona-orchestrator` 3.2.6-13 (newest 3.2.6-22), `sysbench` 1.0.20-5 (newest in `general_version` 1.0.20-7, and 1.0.20-5 has no row at all), `percona-xtrabackup` 8.4, `mydb` 8.4, `patroni` 3.3.0 (the patroni role ignores the value). `:latest` on these keywords means that default.

### 5.3 Validation (exit 6, 8, 7)

- Keywords (`cmd/anydbver/anydbver.go:2116`): every argument not starting with `node` must have a known head (text before the first `:` or `,`). Known = both alias columns, both argument tables' `cmd`, plus `os` and `provider`. Message: `Error: unknown deploy keyword "<kw>" (in "<arg>") - it is not a known product, alias or option. It would be silently ignored, leaving a broken deployment.`, a hint or a `Did you mean "<x>"?` (Levenshtein distance 3 or less), then `Run 'anydbver deploy help keywords' to list valid keywords.` A bare `default` token is rejected here.
- Options (`cmd/anydbver/anydbver.go:2203`): skipped for any keyword with `docker-image` and for keywords with no rows (`pmm-server`, `coroot-server`). Valid options are the keyword's `subcmd` values plus `goDeployOptions`. Message: `Error: unknown option "<o>" for <kw> (in "<arg>"). It would be silently ignored.` plus `Did you mean` and `  Valid options for <kw>: <sorted list>`.
- Versions (`cmd/anydbver/anydbver.go:1964`): uses `version_sources`, indexed by the short keyword and by its alias target. `proxysql` and `orchestrator` have no alias, so `percona-proxysql` and `percona-orchestrator` versions are never validated. A version matches with `version LIKE '<v>%'` (`cmd/anydbver/versions.go:492`), then the arch (`packageArch`: `aarch64` on arm64 hosts, else `x86_64`), then the node OS (only for per-OS tables). Each failure has its own message and `Run 'anydbver versions ...'` hint, all exit 7.

### 5.4 Row selection in the roles (the install contract)

Every role builds the same query shape: `select * from <table> where version like '<v>%' and os='<dist>' and arch='<ansible_architecture>' ORDER BY <major> DESC, <minor> DESC, <patch> DESC, CAST(SUBSTR(version, INSTR(version,'-')+1) AS INTEGER) DESC, version DESC LIMIT 1` (for example `roles/mariadb/vars/main.yml:13`). Exceptions:

- ClickHouse matches `version = '<v>' or version like '<v>.%'` and orders four numeric parts then `LENGTH(version)` (`roles/clickhouse/vars/main.yml:8`).
- Barman has no arch filter (`roles/barman/vars/main.yml:3`).
- The MyDB query filters on `percona_server_version`, not on `mydb_version` (`roles/mysql/vars/main.yml:18`). On a `mydb` node that variable is empty, so `like '%'` takes the newest MyDB row for the OS whatever version was asked for. Harmless today (one row per OS) but wrong.
- The PS, MySQL and MyDB queries replace `systemd_service` with the literal `'mysqlrouter'` when `mysql-router` is set (`roles/mysql/vars/main.yml:12`).

The prefix match has no separator, which silently changes pinned versions. Replayed on the current DB (x86_64):

| Request | Rows matched | Installed |
|---|---|---|
| `pg:17.1,os:el9` (17.1-1 exists) | 17.1-1, 17.10-2, 17.11-1, 17.12-1 | 17.12-1 |
| `ps:8.4.1` on el8 (no 8.4.1 row) | 8.4.10-10.1 to 8.4.13-13.1 | 8.4.13-13.1 |
| `ps:8.0.4` on el8 | 8.0.40-31.1 to 8.0.46-37.1 | 8.0.46-37.1 |
| `pg:1` on el8 | every 1x major | 18.7-2 |

Validation uses the same `LIKE '<v>%'`, so it passes these requests. A full version with its build (`pg:17.1-1`) is the only way to get exactly 17.1. This is a user-visible behaviour that dbLaunch would reproduce by default; see open question 3.

### 5.5 Release prefixes for tools

`resolveReleasePrefixes` (`cmd/anydbver/versions.go:674`) rewrites `percona-proxysql:<prefix>` and `percona-orchestrator:<prefix>` to the newest `general_version` release that starts with `<prefix>.` or `<prefix>-` for the node OS and arch, and logs `<kw> <v> resolves to <full>`. An exact match is kept. Other tools (`pmm-client`, `mongot`, `pbm`) rely on the role's `LIKE` query.

## 6. Package tables

### 6.1 Columns and what reads them

| Table | Columns | Columns the roles read |
|---|---|---|
| `percona_server_version` | version, os, arch, repo_url, repo_file, repo_enable_str, systemd_service, cnf_file, packages, debug_packages, rocksdb_packages, tests_packages, mysql_shell_packages, mysql_router_packages | all (`roles/mysql/tasks/main.yml`) |
| `mysql_server_version` | same without rocksdb_packages | same |
| `mydb_version`, `mariadb_version` | PS columns without mysql_router_packages | same |
| `percona_xtradb_cluster_version` | version, os, arch, repo_*, systemd_service, cnf_file, packages, debug_packages, tests_packages, garbd_packages | includes `garbd_packages` |
| `percona_server_mongodb_version`, `mongodb_version`, `clickhouse_version` | version, os, arch, repo_*, systemd_service, conf_file, packages, debug_packages | `packages` split on `|` (`roles/mongodb/tasks/main.yml:60`, `roles/clickhouse/tasks/main.yml:44`), repo columns, systemd_service. `conf_file` and `debug_packages` are not read. |
| `postgresql_version`, `percona_postgresql_version` | version, os, arch, repo_*, systemd_service, packages, debug_packages | packages, repo columns, systemd_service |
| `percona_xtrabackup_version` | version, os, arch, repo_*, packages, debug_packages, tests_packages | `packages` |
| `percona_backup_mongodb_version` | version, os, arch, packages | `version` and `os` only: the role builds the package name `<version>.<os>.<arch>` (`roles/mongodb/vars/main.yml:76`). `packages` is unused. |

All package lists are `|`-separated. Columns read across roles, by count of references: `systemd_service` 12, `repo_enable_str` 11, `packages` 7, `repo_file` 7, `repo_url` 7, `cnf_file` 5, and fewer for the rest.

When a lookup returns nothing, some roles fall back to `common/vars/package_description.yaml` through `os[dist][soft]` (`roles/postgresql/vars/main.yml:47`). That path produced the `'dict object' has no attribute ''` failures that `validateDeployVersions` now prevents (comment at `cmd/anydbver/anydbver.go:1950`).

### 6.2 OS and arch coverage

The full OS by arch row counts are in `docs/PARITY_SEED.md`. Points that matter for dbLaunch:

- OS values in the tables: `el7`, `el8`, `el9`, `el10`, `focal`, `jammy`, `noble`, `bookworm`. `focal`, `jammy` and `noble` have exactly one `percona_server_version` row each, and `bookworm` one; Debian/Ubuntu support is real only for `postgresql`, `clickhouse` and `mydb` (bookworm).
- No table has `sles*` rows; `canonicalDeployOS` returns an empty string for SLES, which skips the per-OS checks (`cmd/anydbver/versions.go:569`).
- el7 rows are x86_64 only everywhere. aarch64 coverage is partial for PXC (8 el8 rows), PXB (3 per OS) and PBM.
- `general_version` tools: proxysql el7 to el9, orchestrator el8 and el9, sysbench el7 and el8 only, mongot el8 and el9, pmm-client el7 to el10.

## 7. `general_version`, `k8s_operators_version`, `download_sites`

- `general_version` has one row with empty `os` and `arch`: the DB version (`program='anydbver'`). `versionAvailability` treats an empty arch as arch-agnostic (`cmd/anydbver/versions.go:511`) and `osesForVersion` treats an empty OS as `*`.
- `k8s_operators_version` keys are GitHub `owner/repo` names (`version_sources.program`). The tags include `main` for the PSMDB operator, which `majorOf` keeps as is (`cmd/anydbver/versions.go:196`).
- `version_sources` row `pmm` uses the pseudo table `docker_hub`: `versions pmm` and the overview call the Docker Hub API at run time (`cmd/anydbver/versions.go:133`, up to 4 pages, 8 s timeout). Version validation treats docker_hub as always present.

## 8. `help_examples` and `deploy help`

`deploy help` (`cmd/anydbver/anydbver.go:2804`) always prints four fixed lines first; the first one is `Help on deployment commands:` and the next three advertise `anydbver help ...`, not `anydbver deploy help ...`.

- `deploy help` alone: a logger line `Help for all deployment keywords` (with timestamp), then every row of a `UNION` of `help_examples` and every `tests.cmd` (leading `./` stripped) that contains ` <alias> ` or ` <alias>:` for any keyword or alias, sorted by canonical keyword then command, printed without the keyword (`cmd/anydbver/anydbver.go:2562`). Duplicates across keywords are printed once per keyword. 131 lines on this DB.
- `deploy help <kw> [...]`: prints the raw argument slice (`[help ps]`), then for each argument its canonical keyword and its option names except `version` and `help` (an argument with no options prints an empty line for the empty option), then `Aliases for command(software) <kw>` with the aliases, then `Subcommands (parameters) for command <kw>` with `select distinct subcmd` from both tables (the empty `subcmd` of operator rows prints as an empty line), then the matching examples (`cmd/anydbver/anydbver.go:2719`). Exit 0.
- `deploy help keywords`: the same header and slice lines, then the `cmd` values of `ansible_arguments` sorted, then those of `k8s_arguments` sorted.
- The test match needs a space or a colon after the keyword, so a test whose command ends with the keyword is never shown: test 36 (`anydbver deploy mariadb`) appears in no help output, and tests 15, 18 and 31 do not show up under `pbm` or `pgbackrest`.
- The 18 `help_examples` rows are listed in `docs/PARITY_SEED.md`. All their keywords are canonical; two rows hold a placeholder-like but real value (`ps:8.0,rocksdb,sql=http://<minio key>:<minio secret>@172.17.0.1:9000/...` with the default MinIO credentials, and `minio:docker-image,admin-port=9091:9090`).

## 9. Built-in tests

### 9.1 How `anydbver test` runs them

`test` takes exactly one argument (`cobra.ExactArgs(1)`, `cmd/anydbver/anydbver.go:2961`), plus `--skip-os` and `--registry-cache`.

1. `FetchTests` selects `test_id, test_name, REPLACE(REPLACE(cmd,'./anydbver','anydbver'),'default','node0')` where `test_name LIKE ?`; `all` and `list` become `%`, so any LIKE pattern works as a name filter (`cmd/anydbver/anydbver.go:216`).
2. With `--registry-cache`, the regex `^(.*\s*k3d)(:\S+)?(\s.*|)$` appends `,registry-cache=<v>` (or `:latest,registry-cache=<v>`) to the last `k3d` token only (greedy `.*`); in test 35 only node1's cluster gets the mirror (`cmd/anydbver/anydbver.go:308`).
3. Each test prints `Test {id:<n> name:<name> cmd:<cmd>}` through the logger. For `list` that is all (exit 0, nothing deployed).
4. `--skip-os a,b` skips a test whose name contains `a` or whose command contains `os:a` and prints `SKIPPED`.
5. The deploy runs as `bash -c "<cmd>"` with a 600 s timeout (`COMMAND_TIMEOUT*2`, `pkg/runtools/runner.go:20`). It calls `anydbver` from `PATH`, not the running binary, and does not pass the outer `--namespace` or `--provider`, so every test deploys into the default namespace and destroys whatever is there.
6. Deploy failure: `FAILED`, output written to `$XDG_CACHE_HOME/anydbver/test_results/<id> - <name>.log`. Success: `DEPLOYED`, then each case from `FetchTestCases` (cmd rewritten: `./anydbver` to `anydbver`, `default` to `node0`, `anydbver ssh` to `anydbver exec`), ordered by test id then command text, each as `bash -c` with a 300 s timeout: `PASSED`, or `test case FAILED` and a log `<id> - <name> - <case index>.log`.
7. The command always exits 0, whatever failed: the error returned by `testAnydbver` is discarded (`cmd/anydbver/anydbver.go:2969`).

### 9.2 The `./anydbver ssh` cases are not broken

`docs/BRIEF.md` (section 3) and the old `PARITY_SEED.md` say test cases 1 to 23 call `./anydbver ssh`, which no longer exists, so they cannot pass. The case query rewrites `./anydbver` to `anydbver` and then `anydbver ssh` to `anydbver exec` (`cmd/anydbver/anydbver.go:248`). `exec` with one argument runs `docker exec -i <node> /bin/bash --login` and feeds it stdin; with no argument it uses node0 (`cmd/anydbver/anydbver.go:715`). So `echo "..." | ./anydbver ssh node0` works, and `|./anydbver ssh` with no node targets node0, as the test authors meant. `exec` exits with the remote exit code (`cmd/anydbver/anydbver.go:752`).

### 9.3 What each case really checks

| Status | Tests |
|---|---|
| No case at all (18) | 8, 24, 25, 35, 36, 37, 38, 39, 42, 46, 47, 49, 50, 51, 52, 53, 54, 55 |
| No-op, always passes (2) | 18: the case is `echo "sudo -u postgres pgbackrest backup ...;pgbackrest info \|grep -q full\|grep -q backup"` with no pipe into `exec`; it only echoes. 45: `echo \"patronictl list \| grep -q Standby\" \| anydbver exec node3` escapes the quotes, so bash pipes `echo "patronictl list` into `grep -q Standby"` on the host and node3 gets empty input, exit 0. |
| Weak (3) | 9, 16, 17: `kubectl -n <ns> get pods \| grep Running` passes as soon as the operator pod runs, before any database pod. |
| Exit code only (2) | 43, 44: `sleep 60; barman backup node0`. |
| Fragile (1) | 40: sysbench against the hard-coded `--mysql-host=172.18.0.3`, which is node0 only when the namespace network got `172.18.0.0/16` and node0 the first address. |
| Real functional checks | 1 to 4 (server version), 5 (operator pod ready, host `kubectl`), 6 and 7 (`sh.status()` lists rs1 on the mongos; 7 uses the legacy `mongo` shell), 10 (GR members ONLINE through router port 6446), 11 (orchestrator topology), 12 and 28 (Galera size 3, replica hosts), 13 and 14 (`wal_level` logical in `/var/lib/pgsql/*/data`, EL only, and a `walreceiver` row), 15 (`pbm version`), 19 and 20 (`--version` only), 21 (3 running repmgr nodes), 22 (key replicated node0 to node1), 23 (`patronictl list` running), 26 (3 GR members), 27, 29, 30 (async replica running, GTID off), 31 and 34 (pgBackRest backup and `info` ok, stanza `db`), 32 (`/usr/local/bin/run_sysbench.sh`), 33 (`pmm-admin list` shows mysql), 41 (`pbm status` shows S3), 48 (Patroni, pgBackRest, HAProxy stats on 8404, pgbouncer 6432), 56 to 58 (ClickHouse version, replication, cluster rows), 59 (mongot `/health` SERVING on 8080) |

Several real checks depend on node state that dbLaunch must reproduce exactly: `mysql` and `psql` without credentials inside the node (client config files with the default passwords), `sudo -u postgres`, `/usr/pgsql-*/bin/repmgr`, `/usr/local/bin/run_sysbench.sh`, `bash -ilc "pbm status"` (PBM env loaded by a login shell), the HAProxy stats page on port 8404, pgbouncer on 6432 and mongot health on 8080.

### 9.4 OS and provider each test needs

Default OS is el8. Per test (full list in `docs/PARITY_SEED.md`): el7 only in tests 1, 3 and 27; el9 in 56 and 59; k3d in 5, 9, 16, 17, 24, 25, 35, 38, 39, 49 to 55; docker-image nodes in 22, 26, 33, 34, 41, 46, 58; everything else el8 OS nodes. Tests 24 and 25 pin the old k3s image `v1.25.16-k3s4`. Every test passes today's pre-deploy validation on x86_64 (replayed: no exit 6, 7 or 8); no test exercises Debian or Ubuntu, el10, aarch64, `mydb`, `mongodb`, `percona-xtrabackup`, `kerberos`, `nfs-*`, `ldap` with a check, `coroot`, `valkey` on an OS node, `percona-haproxy` or `haproxy-galera`.

## 10. What the docs and the agent skill rely on

### 10.1 Behaviours relied on (each is a contract item for dbLaunch)

| Behaviour | Where relied on | Code |
|---|---|---|
| `anydbver --version` prints version, build and commit, exit 0 | `SKILL.md:29`, `troubleshooting.md:8` | cobra `Version` (`cmd/anydbver/anydbver.go:2861`) |
| `anydbver list`, `namespace list`, `destroy`, `--namespace=<n> destroy`, `destroy --remove-cache` | `SKILL.md:31`, `:105`, `:174`, evals 1, 4 | analysis 01, 02 |
| `deploy help keywords`, `deploy help <kw>`, `test list` as the canonical source | `SKILL.md:39`, `products.md:130`, `instructions.md:157` | section 8, 9 |
| `deploy` without `--keep` destroys the namespace first; validation errors happen before that | `SKILL.md:31`, `:174`, `troubleshooting.md:54` | `cmd/anydbver/anydbver.go:3032` |
| Exit 8 with the valid option list on an unknown option (since v0.1.44) | `options.md:5` | `cmd/anydbver/anydbver.go:2276` |
| An x86_64-only version is refused up front on arm64, naming the arch | `products.md:191` | `cmd/anydbver/anydbver.go:2030` |
| Log line `percona-server: no version given, deploying 9.7 (newest LTS series)` | `products.md:142` | `cmd/anydbver/anydbver.go:1096` |
| `anydbver versions [sw]` with `--latest`, `--os`, `--arch`, `--all`, `--json` | `products.md:5`, `:171`, `:188` | `cmd/anydbver/versions.go:246`. The detail header contains the character U+2014 (EM DASH) between the name and the count (`cmd/anydbver/versions.go:368`, `:440`); dbLaunch must print the same byte sequence. |
| `anydbver exec <node> [-- <cmd>]`, stdin piped, remote exit code returned | `README.md:190`, every verification step | `cmd/anydbver/anydbver.go:715` |
| `anydbver update` refreshes from GitHub master | `products.md:127`, `instructions.md:1399` | section 1.3 |
| `anydbver shell` gives kubectl (and helm) wired to the k3d cluster | evals `k3d-pg-operator-with-standby`, `README.md:251` | analysis 06 |
| Sharded keyfiles: `secret/cfg0-keyfile` copied to `secret/rsN-keyfile` before deploy, reused by the deploy | `SKILL.md:166`, `options.md:69`, evals `psmdb-sharded-cluster-keyfile` | analysis 05 (`SetupMongoKeyFiles`) |
| `Building <n> cache image(s) in the background, ... (log: ~/.cache/anydbver/cache-build/build.log)`, `Using cache image ... its packages are already installed`, `<hash>.failed` markers, 12 images kept, `ANYDBVER_NO_*` switches | `docker-image-and-cache.md:47` to `:63`, `CACHING.md:38` | `cmd/anydbver/cacheimage.go:171`, `:220` |
| `Refreshing dnf metadata for <os> once, in parallel with node creation` and the seed path `~/.cache/anydbver/data/dnf-seed/<os>-<arch>` | `docker-image-and-cache.md:69` to `:73` | `cmd/anydbver/dnfseed.go:157` |
| Container names `<ns>-<user>-node0`, sidecars such as `<ns>-<user>-node0-prometheus` | `topologies.md:24`, `examples.md:342` | analysis 01 |
| Operator repositories under `~/.cache/anydbver/data/k8s` | `README.md:249` | analysis 06 |
| Default credentials: `root` / `verysecretpassword1^`, PSMDB `dba` / `secret`, ProxySQL admin `admin` / `admin`, monitor user `repl`, coroot UI `admin` / `admin`, PMM HA `admin` | `troubleshooting.md:88` to `:90`, `SKILL.md:169`, `options.md:209` | `ansible_arguments` defaults, roles |
| Timings promised: repeat deploy 200 s vs 255 s (PXC), 43 s vs 113 s (PSMDB RS), 63 s vs 84 s (PG pair); coroot registration 1 to 2 minutes, app visible after about 3 minutes | `docker-image-and-cache.md:45`, `CACHING.md:17` to `:19`, `SKILL.md:170`, `:171` | measured, not enforced |

### 10.2 Where the docs disagree with the code

| Doc claim | Where | What the code does |
|---|---|---|
| `install <product>` and `cache:<name>` bake and reuse images | `anatomy.md:76`, `:77`, `:120`, `products.md:115`, `:116`, `SKILL.md:159`, `MONGO.md:13`, evals `install-cache-bug-repro-loop` | Unknown keywords, exit 6. `docker-image-and-cache.md:65` correctly calls them legacy, so the skill contradicts itself. |
| `default` is a node token (`deploy default psmdb ...`), `hostname:`, standalone `replica-set:rs0`, `master:default`, `shardsrv`, `configsrv` | `anatomy.md:16`, `:41`, `:121` to `:124`, `options.md:61`, `:62`, `:66`, `:76`, `MONGO.md:14` to `:45` | Exit 6 (unknown keyword) for the standalone tokens; `shardsrv`/`configsrv` as options of psmdb would be exit 8. Only `master=default` as an option value works. |
| `anydbver --namespace=X --keep deploy ...` | `anatomy.md:68`, `troubleshooting.md:201` | `--keep` is a `deploy` flag. Before `deploy`, cobra fails with `Error: unknown flag: --keep` and the usage of `help`, exit 1 (run on v0.1.58). |
| `mongo:X,docker-image` and `psmdb / mongo` with docker-image | `SKILL.md:151`, `anatomy.md:87`, `docker-image-and-cache.md:24` | `mongo` is an image name, not a keyword: exit 6. The keyword is `mongodb`. |
| PG option `etcd-ip=nodeN`; pmm-client `pgsql=nodeN` (and `mysql=` on an OS node) | `options.md:43`, `:108` | No such rows: exit 8 on OS nodes (`patroni:master=` sets `extra_etcd_ip`). On a docker-image pmm-client the options are not validated. |
| `pgbackrest --stanza=main` | `topologies.md:197`, `troubleshooting.md:115`, `:117`, evals `pgbackrest-minio-patroni`, `nfs-shared-backup-repo-patroni` | The stanza is `db` (14 uses in `roles/` and `tools/`, tests 18, 31, 34). |
| `anydbver exec node0` opens `/bin/sh` | `README.md:185`, `instructions.md:1224`, `examples.md:556` | `/bin/bash --login` (`cmd/anydbver/anydbver.go:723`). |
| Bare `ps` deploys 8.4 | `instructions.md:261` | 9.7 (newest lts series). |
| `pg` and `ppg` latest is 18.x | `products.md:153`, `:154` | 19 (newest ga) except `pg` on el8 (18) and el7 (15), `ppg` on el7 (16). |
| `deploy help keywords` prints a "Keyword / Description" table; `deploy help percona-server-mongodb-operator` prints six options | `README.md:74`, `:129` | Names only, after the four header lines and the argument echo; the operator has 12 options plus an empty one. |
| First `k8s-pg` deploys to the default namespace | evals `k3d-pg-operator-with-standby` (`evals.json:134`) | Default `namespace=pgo` (`k8s_arguments` rowid 4). |
| `--provider=kubectl` deploys to an existing cluster | `anatomy.md:60`, `README.md:254` | Not verified here; see analysis 06. |
| Current stable is v0.1.35 / v0.1.33 | `SKILL.md:29`, `troubleshooting.md:8` | v0.1.58. |
| `update [url]` | `docs/BRIEF.md` section 4 | `update [program]`, section 1.3. |
| Test cases 1 to 23 cannot pass because `ssh` is gone | `docs/BRIEF.md` section 3, old `PARITY_SEED.md` | They are rewritten to `exec` and run (section 9.2). |
| `valkey` without docker-image installs nothing | `docs/BRIEF.md` section 3 | The playbook fails early: `Nothing in this ansible image installs extra_sentinel, extra_valkey_version...` plus the hint to add `,docker-image` (`playbook.yml:254` to `:273`). Exit 4 through the Ansible failure path. |
| `percona-search-mongodb` default 1.70 | old `PARITY_SEED.md` | `arg_default` and newest ga series are 1.79. |

## 11. Bugs, inconsistencies and orphan rows

Bugs that change what gets installed (contract questions, not fixes):

1. Unseparated `LIKE '<v>%'` in every role query and in validation (section 5.4).
2. `mariadb:...,galera,nogtid` picks `extra_replication_type` at random (section 3.2, item 4).
3. MyDB role query filters on the wrong variable (`roles/mysql/vars/main.yml:18`).
4. Barman row lookup ignores the arch (`roles/barman/vars/main.yml:3`).
5. `:latest` on proxysql, orchestrator and sysbench means a stale `arg_default`, and `sysbench` 1.0.20-5 has no `general_version` row (section 5.2).

Inconsistencies in the DB:

6. `version_sources` keywords `proxysql` and `orchestrator` are not deploy keywords. `anydbver versions proxysql` ends with `tip: deploy with  proxysql:2.7.3-1.2`, which fails with exit 6; same for `orchestrator`. Because of the same mismatch, `percona-proxysql` and `percona-orchestrator` versions are never validated.
7. `download_sites` row `percona-postgresql` is unusable (bad URL, unbalanced regex, no writer). `update percona-postgresql` does nothing and exits 0.
8. Series rows with no packages for the node OS make the default fail inside the role on el7 (`ps`, `psmdb`, `pxc`, `mysql`) and Debian/Ubuntu (`ps`).
9. `ansible_arguments.arg_type` values are decorative except `VERSION` on `k8s_arguments`; `role` rows are typed `NODE`.
10. `mysql` has no `nogtid` and no `kerberos-server` rows while `percona-server`, `mariadb` and `mydb` have `nogtid`; `mariadb` and `mydb` accept `group-replication` and `mysql-router` (default `percona-server`), which the MariaDB role does not implement (see analysis 03).
11. `version_series` covers only 12 keywords; `percona-xtrabackup`, `mydb` and the general_version tools have none. Majors present in package tables but absent from `version_series` (for example PS 5.7, PSMDB 6.0, MySQL 9.0 to 9.6 and 26.10) can be pinned but never become the default.

Orphan rows and options with no consumer:

12. `valkey` rows `version` (`extra_valkey_version`) and `sentinel` (`extra_sentinel`): read by nothing in `playbook.yml`, `roles/` or `common/`. `cluster` maps to `extra_cluster_name`, also unused for valkey. On an OS node the playbook fails early (section 10.2).
13. `minio` rows `access-key`, `secret-key`, `bucket` on an OS node: listed in `ignored_extra_vars` (`playbook.yml:261` to `:264`), so they are silently dropped. Only the docker-image MinIO honours credentials (analysis 06).
14. `patroni` row rowid 26 (`extra_patroni_version`): ignored on purpose; the value that matters is `extra_percona_patroni_version` (`playbook.yml:50`), and the role installs whatever the repository ships (`cmd/anydbver/anydbver.go:1100`).
15. `k8s_operators_version` is read only by `versions` and validation; the operator version that deploys comes from `k8s_arguments` and `run_k8s_operator.py`.
16. Every `k8s_arguments` flag has an `add_argument` in `tools/run_k8s_operator.py` (checked: `--backup-url`, `--bucket`, ..., `--helm-values` at `tools/run_k8s_operator.py:2731`, `--db-version` at `:2687`). No orphan there.
17. `test_cases` rows reference no missing test; 18 tests have no case.
18. Every `keyword_aliases` target resolves to a keyword the CLI handles.

## Contract items

1. The DB path is `anydbver_version.db` next to the resolved config file (`./.anydbver` or `$XDG_CONFIG_HOME/anydbver/config`), created on first use by downloading the SQL dump (`pkg/common/profile.go:163`). dbLaunch uses the same file.
2. dbLaunch reads the existing schema unchanged: 24 tables as in `anydbver_version.sql` at `4ed34c7`, including the `CHECK` constraints and primary keys (section 2).
3. `update` deletes the DB and recreates it by executing `https://github.com/zelmario/anydbver/raw/master/anydbver_version.sql` as one script, with the failure behaviour in section 1.3 (`cmd/anydbver/anydbver.go:2926`, `pkg/common/profile.go:147`).
4. `update <program>` scrapes `download_sites` rows for that program and `REPLACE`s rows into `postgresql_version`, `mariadb_version` or `general_version`, printing one `OS: ..., Program: ..., Packages: ..., Versions: ...` line per source (`pkg/version_fetch/version_fetch.go:13`).
5. On every command the binary version is compared with `general_version.version` for `program='anydbver'` and one of two messages is logged (section 1.4, `cmd/anydbver/anydbver.go:2839`).
6. Options map to parameters exactly as `ExecuteQueries` does: `always_add`, `version_filter` on value or version, user value over default, higher `orderno` wins, values single-quoted, output ordered by `arg` (section 3.2, `cmd/anydbver/anydbver.go:793`).
7. Keyword aliases resolve with `ORDER BY 1 LIMIT 1`, unknown tokens pass through; `primary` is an alias of `master` for every keyword (`cmd/anydbver/anydbver.go:926`, `:1006`).
8. The version slot rules of `IsDeploymentVersion` and the raw node-list keywords (`cmd/anydbver/anydbver.go:836`, `:988`).
9. Unpinned versions: `resolveUnpinnedForOS` then `defaultSeries`, with their exact log lines (section 5.2, `cmd/anydbver/versions.go:739`, `cmd/anydbver/anydbver.go:1058`).
10. `percona-proxysql` and `percona-orchestrator` prefixes resolve to the newest release for the node OS and arch, with the log line `<kw> <v> resolves to <full>` (`cmd/anydbver/versions.go:674`).
11. Validation order, messages and exit codes 6, 8, 7 happen before the implicit destroy, with Levenshtein suggestions at distance 3 or less (section 5.3, `cmd/anydbver/anydbver.go:3032`).
12. A package row is chosen with `version LIKE '<v>%' AND os = <dist> AND arch = <arch>` and the role's numeric `ORDER BY ... LIMIT 1` (ClickHouse: exact or `<v>.%`, four-part order; barman: no arch filter), including today's prefix behaviour (section 5.4).
13. The package list, repository URL, repo file, repo enable string, systemd service and config file of a node come from the chosen row's columns as listed in section 6.1.
14. `versions` output, text and JSON, for overview, detail, `--latest`, `--all`, `--os`, `--arch`, including the U+2014 character in the detail header, the two-space `tip: deploy with  <kw>:<v>` lines (even when `<kw>` is not deployable), and the live Docker Hub lookup for `pmm` (`cmd/anydbver/versions.go:246` to `:446`).
15. `deploy help`, `deploy help <kw>`, `deploy help keywords` output as described in section 8, including the header that says `anydbver help`, the echoed argument slice, the empty lines, the logger timestamp line and the test matching rule (`cmd/anydbver/anydbver.go:2562` to `:2817`).
16. `test <name|all|list>`: LIKE filter, `REPLACE` rewrites, `--skip-os`, `--registry-cache` on the last `k3d` token, `bash -c` runs with 600 s and 300 s timeouts, `Test {...}`, `SKIPPED`, `FAILED`, `DEPLOYED`, `PASSED`, `test case FAILED` lines, logs in `$XDG_CACHE_HOME/anydbver/test_results/`, exit 0 always (section 9.1, `cmd/anydbver/anydbver.go:297`).
17. Node state the built-in checks and the skill verification steps rely on: password-less `mysql`/`psql` as root inside nodes, `/usr/local/bin/run_sysbench.sh`, pgBackRest stanza `db`, HAProxy stats on 8404, pgbouncer on 6432, mongot health on 8080, `pbm status` in a login shell (section 9.3).
18. Every command in `docs/analysis/deploy-corpus.txt` must produce the same validation outcome (exit 0 path, or exit 1, 6, 7, 8 with the same message) and the same resolved plan as anydbver.

## Deploy command corpus

`docs/analysis/deploy-corpus.txt` holds 373 lines (`source<TAB>command`), 187 distinct commands: all 59 `tests.cmd` rows (source `tests.cmd:<id>`), all 18 `help_examples` rows (source `help_examples:<keyword>`), and every `anydbver ... deploy ...` command in `README.md`, `instructions.md`, `CACHING.md`, `MONGO.md`, `SKILL.md`, `references/*.md` (source `<file>:<line>`) and `evals.json` (source `evals.json#<eval id>`). Continuation lines are joined. Placeholders and partial examples (with `<...>`, `[...]`, `...` or an open parenthesis, 23 occurrences, mostly `deploy help <keyword>`) are left out.

Replaying anydbver's pre-deploy validation on that corpus (x86_64, default el8) gives:

| Outcome | Count | Commands |
|---|---|---|
| passes validation | 367 | everything else |
| exit 6, unknown keyword | 5 | `anatomy.md:120`, `anatomy.md:121`, `MONGO.md:13`, `MONGO.md:14`, evals `install-cache-bug-repro-loop` (`install`, `cache:`, `default`, `hostname:`, `replica-set:`, `master:`) |
| exit 1, cobra flag error | 1 | `anatomy.md:68` (`--keep` before `deploy`) |

Passing validation does not mean the deploy succeeds: the corpus also holds commands that fail later in a role (for example `os:sles15 pg:17` at `instructions.md`, and bare `ps` on Debian or Ubuntu). The parser harness should compare the resolved plan for every line and the exit code and message for the six failing ones.

## Open questions

1. **Binary version and the DB version row.** dbLaunch reads a DB whose version row says `anydbver 0.1.58`. If dbLaunch has its own version scheme, the nag in section 1.4 fires on every command. Should dbLaunch report anydbver-compatible version numbers, compare against a separate "compatible DB version", or suppress the nag?
2. **Where `update` downloads from.** Keeping `zelmario/anydbver/raw/master/anydbver_version.sql` ties dbLaunch to the frozen anydbver repository. Should dbLaunch fetch the same URL, its own copy of the SQL (same schema), or both? And must the failure paths of section 1.3 (deleted DB on network error, 404 executed as SQL) be reproduced?
3. **Prefix collisions.** `pg:17.1` installs 17.12 and `ps:8.4.1` installs 8.4.13 today (section 5.4). Identical behaviour means keeping this. Do we keep it, or treat it as a bug that dbLaunch may fix (which a script could notice)?
4. **Nondeterministic ties.** `mariadb:galera,nogtid` resolves randomly. Is any deterministic choice acceptable?
5. **Tests that call `anydbver`.** `tests.cmd` and `test_cases.cmd` invoke `anydbver` from `PATH`. Should `dblaunch test` rewrite `anydbver` to `dblaunch` (as it already rewrites `./anydbver`), run whatever is on `PATH`, or require a `anydbver` symlink?
6. **Fixing the test corpus.** BRIEF section 6.4 asks to fix broken cases and add missing checks. The rows live in the shared DB. Do new and fixed cases go into the same tables (changing `anydbver test` for anydbver users after an `update`), or into a dbLaunch-only harness?
7. **Docs and skill errors.** The skill documents commands that fail today (section 10.2). The contract says the skill must work unchanged; it already does not. Should Phase 5 copy the skill with only the binary renamed (keeping the errors), or fix it?
8. **`versions` tips for `proxysql` and `orchestrator`, and the U+2014 in the `versions` header.** Reproduce byte for byte, including tips that point at keywords that do not exist?
9. **`deploy help` header text** says `anydbver help`. With the rename it would say `dblaunch help`, which is also not a valid command. Keep the same wrong text with the new name?
10. **Validation gaps that only fail later** (sysbench default version with no row, `percona-proxysql` and `percona-orchestrator` never validated, bare keywords on el7 or Debian failing inside the role). dbLaunch fails these in its own install step; the final error message and exit code will differ from Ansible's. Is "same exit code 4, different message" acceptable?
