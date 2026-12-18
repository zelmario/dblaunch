# anydbver analysis and dbLaunch plan

This is the Phase 0 analysis of anydbver v0.1.58 (commit `4ed34c7`), the reference for dbLaunch. It summarises how anydbver works, where its deploy time goes, what the brief got wrong, and the revised plan. The detail, with `path:line` references for every claim, is in `docs/analysis/`:

| Note | Area |
|---|---|
| `01-cli-dsl.md` | CLI, DSL parser, validation, version resolution, naming, host state, exit codes, verbatim help |
| `02-deploy-engine.md` | Deploy sequence, containers, base images, Ansible runner, inventory, caches, timings |
| `03-mysql-family.md` | MySQL, Percona Server, PXC, MariaDB, router, ProxySQL, Orchestrator, XtraBackup, sysbench, HAProxy |
| `04-postgresql-family.md` | PostgreSQL, Percona PG, Patroni, etcd, repmgr, pgBackRest, Barman, pgbouncer, HAProxy |
| `05-mongodb-and-others.md` | MongoDB, PBM, mongot, sharding, ClickHouse, LDAP, Kerberos, PMM client, NFS, MinIO, unreachable roles |
| `06-image-k8s-chaos.md`, `06b-k8s-operator-notes.md` | docker-image provider, k3d, operators, chaos, Everest, fast-mode coverage |
| `07-version-db-tests.md`, `deploy-corpus.txt` | Version DB, built-in tests, the docs and skill as a contract, 187 deploy commands for the parser harness |

Companion documents: `docs/CONTRACT.md` (the contract), `docs/ANYDBVER_ISSUES.md` (134 issues for the anydbver maintainers, all fixed in dbLaunch) and `docs/PARITY_SEED.md` (regenerated from DB 0.1.58 by `tools/phase0/gen_parity_seed.py`).

Method: seven parallel reads of the whole source tree (Go, SQL, playbook, roles, tools, images, docs, skill, evals). The binary ran only read-only commands, with a stubbed `docker` and a scratch config. End state was checked read-only on existing anydbver containers. No deploy was run, so items marked "code reading" still need a live check (section 8).

## 1. How anydbver works

### 1.1 One deploy, end to end

1. **Parse.** Arguments are split into nodes (`node0` is implicit). Each token becomes a keyword, a version and options. Aliases come from `keyword_aliases` and `subcmd_aliases`. A `k3d` or `*-operator` token creates the k3d cluster **during parsing**, before anything else.
2. **Validate.** Keywords (exit 6), options (exit 8) and pinned versions (exit 7). Unpinned versions, docker-image mixing, node references, OS names and unsupported combinations are not checked here.
3. **Destroy** the namespace, unless `--keep`.
4. **Create** the network `<ns>-<user>-anydbver`, then the OS containers one at a time, in Go map order (random). Each is a privileged systemd container from `zelmar/<os>-sshd-systemd:0.1.23` (or a cache image), with `/vagrant/secret`, `/nfs` and cgroup mounts.
5. **Per node** (`deployHost`, in node order): docker-image nodes are created and started inline. For OS nodes each keyword becomes `extra_*` inventory variables through the `ansible_arguments` SQL, and `nodeN` references are rewritten into IPs and URLs with regexes.
6. **docker-image setup**: ClickHouse wait, then `SetupContainer` for MongoDB replica sets, MySQL group replication, Valkey and PMM. A PMM server can block here for up to 4 minutes.
7. **Ansible**: a 2.5 GB Ansible container reads the inventory and runs `playbook.yml` over SSH against every OS node, with `strategy: free`. Each node runs a 45 to 70 s common preamble, then the roles: install, then configure. Cross-node ordering is done by polling loops inside shell scripts (`sleep 1` to `sleep 6`, most with no timeout), under one global timeout of 1200 s plus 240 s per node over three.
8. **Post-deploy**: Coroot registration, then background cache image builds (`docker commit` of an install-only run).

### 1.2 Providers

- **docker (OS nodes)**: steps 4, 5 and 7. Every keyword in sections 4b of the brief.
- **docker-image** (`pkg/unmodified_docker`): official or vendor images, started with `docker run`, wired by Go (`SetupContainer`). Covers mysql, percona-server, mariadb, postgresql, percona-postgresql, percona-server-mongodb, mongodb, clickhouse, valkey, minio, pmm-server, pmm-client, coroot-server, coroot-client. Any other keyword with `docker-image` silently creates nothing and exits 0.
- **kubectl**: k3d clusters, then `tools/run_k8s_operator.py` (2,800 lines) inside the Ansible image, once for infrastructure (cert-manager, MinIO, PMM, ingress) and once per operator. It clones the operator repository (21 git round trips on a cached checkout), edits the CR with yq and waits for pods.

### 1.3 Where the configuration lives

A keyword touches four places: Go (parsing and rewriting), SQL rows (`ansible_arguments`, `k8s_arguments`, version tables), an Ansible role (`roles/*`, with the install/configure split at `install_only`) and shell scripts in `tools/`. The `*_version` tables hold the exact package lists per version, OS and arch, and a role picks one row with `version LIKE '<v>%' AND os AND arch ORDER BY … LIMIT 1`.

## 2. Corrections to the brief

| Brief says | Code says | Note |
|---|---|---|
| docker-image nodes first, then OS nodes (4b) | k3d during parsing, OS containers, docker-image containers and operators interleaved in node order, docker-image setup, Ansible, Coroot | 02, 06 |
| docker-image on an unsupported keyword fails today (4c) | It creates nothing and exits 0 | 06 |
| Exit 5 is a validation error (4) | Checked after the destroy and after earlier nodes were created | 01 |
| docker-image failures exit 4 | Exit 1, and MongoDB, ClickHouse and Coroot setup failures are ignored | 06 |
| Test cases 1 to 23 cannot pass (`ssh` is gone) | The runner rewrites `anydbver ssh` to `anydbver exec`. The real problems are tests 18 and 45 (cannot fail), 18 tests with no case, and `test` always exiting 0 | 07 |
| The k8s path downloads kubectl and yq every run | They are baked into the Ansible image. The cost is git and waits | 06 |
| `valkey` without docker-image installs nothing | It fails in the playbook pre-check, exit 4 | 05 |
| Unpinned keywords deploy the newest series that exists for the node OS | The OS is not checked: `anydbver deploy pg` on el8 resolves to 19, which has no el8 row | 04, 07 |
| `update [url]` | `update [program]`, a name from `download_sites` | 01, 07 |
| `default` is an alias for `node0` | Only as an option value. As a token it fails with exit 6 | 01 |
| 15 unreferenced scripts in `tools/` | 13 | 05 |
| Phase 2 target: PSMDB replica set on jammy | The version DB has no Debian or Ubuntu rows for PSMDB or MongoDB | 05 |
| Roles split install from configure | Partly: configure scripts still install packages (xinetd, krb5, Samba, barman-cli on the PG node), and ClickHouse, NFS and MinIO have no split | 05 |

## 3. Where the deploy time goes

Real numbers from `CACHING.md`, `build.log` (2026-12-17) and two older deploy logs, on the maintainer's 20-core host unless noted:

| Deploy | anydbver first | anydbver cached image |
|---|---|---|
| PXC 8.0, 3 nodes | 270 s | 200 s |
| PSMDB 8.0, 3-node replica set | 101 s (207 s on an older binary) | 43 s |
| PostgreSQL 17, primary and replica | 82 s | 63 s |
| PSMDB 3-node replica set, 8-core WSL2 laptop | 290 s | 142 s |

Ranked time sinks:

1. **Package download and install**: 38 s for one PSMDB node, 83 to 86 s for one PXC node, 92 s for three PSMDB nodes in parallel. The cache image removes it only from the second deploy and only for database-server nodes.
2. **The common Ansible preamble**: 45 to 70 s per node on every deploy, cache image or not (`sudo`, `iproute`, `ca-certificates state=latest`, four rsyncs, `percona-release`, repo enabling, dnf metadata).
3. **Cluster formation by polling**: 46 s for a PSMDB replica set, most of the 200 s cached PXC deploy. Joins are serialized by SSH lock files and `sleep` loops.
4. **docker-image readiness serialized before Ansible**: a PMM server holds every OS node idle for up to 4 minutes.
5. **Ansible start and SSH**: 11 to 26 s to reach `PLAY`, then about 0.6 s per executed task and controller cost for about 46 skipped tasks per node.
6. **dnf metadata**: 48 s per EL node without the seed.
7. **First-use pulls**: the 2.5 GB Ansible image, which changes tag every release.
8. **Sequential container creation** and one Ansible-image container per MongoDB node just to copy a keyfile.

The k8s path adds 20 to 60 s per k3d cluster (sequential, during parsing), the git round trips, `helm repo update` for every helper, and pod waits of up to 12 to 20 minutes that only warn.

## 4. Main findings

1. **The external contract is large but well defined.** 39 CLI items, 29 engine items, 85 per-keyword end-state items and 19 provider items, each with a code reference. Section 4b's integration table is confirmed and extended in the family notes.
2. **134 issues** (`docs/ANYDBVER_ISSUES.md`): 122 bugs and 12 doc mismatches. 23 bugs make a command fail or hang (S1). 63 leave a wrong or half-configured environment that reports success (S2). 36 are wrong output, exit codes or validation (S3).
3. **Real end state depends on timing and randomness**: Go map order (IPs, suggestions), `$RANDOM` in etcd and Patroni member names, `server_id` from the IP, the Patroni leader race, replication that does not wait for the source, packages resolved against live mirrors on the deploy date. A byte-for-byte harness must normalise these, and dbLaunch removes the ones it can (section 10 of the contract).
4. **The configure scripts need node-to-node root SSH** (galera and GR join locks, barman, Kerberos, the PXC certificate copy), so sshd and the shared key stay on every node.
5. **Cross-node names resolve only by accident**: `haproxy-galera`, repmgr and barman use `nodeN` host names, which resolve only because Docker 29 adds the container host name to the network DNS names. dbLaunch sets network aliases explicitly.
6. **OS coverage is much narrower than the brief assumes.** MongoDB is EL-only. LDAP works only on el7 and el8. pmm-client fails on jammy, noble and bookworm. Patroni, repmgr, barman and Kerberos clients are EL-only. ProxySQL fails on el9+. SLES fails early for everything.
7. **The agent skill documents commands that fail today** (`install`, `cache:`, `default` as a node, stanza `main`, stats on 8008, `mongo:` as a keyword). The skill is not a reliable contract source.
8. **Fast mode is feasible for most of the catalogue.** Images exist for PXC, PBM (sidecar), mongos, ProxySQL, Orchestrator, router, pgbouncer, pgBackRest, XtraBackup and PMM client. Gaps: Patroni (no maintained standalone image), repmgr, barman, Kerberos, NFS, mydb. Versions need a mapping rule from package versions to tags (section 5.6 of `06-image-k8s-chaos.md`).

## 5. Revised architecture

The user decided on 2026-12-18 that dbLaunch shares **no code or runtime piece** with anydbver (no Ansible, roles, Go code, `run_k8s_operator.py` or caches). anydbver is reference material only. This replaces section 5.1 of the brief ("Keep"). What stays shared is what users see: the CLI, the DSL, the host paths and names, the version DB file and schema, and the node end state.

### 5.1 Plan

The DSL is parsed into a typed plan: nodes, OS, provider, components (keyword, resolved version row, parameters) and edges between nodes (`master=`, `s3=`, `server=`, node lists). Everything that can fail is checked on the plan before the destroy: keywords, options, versions per OS and arch, node references, OS support per keyword, option combinations, docker-image mixing. The plan is data, so `plan --json` and the harness parser diff come for free.

### 5.2 Install: layered images built in parallel

Each OS node's software is a container image built with BuildKit from a generated Dockerfile:

| Layer | Content | Shared by |
|---|---|---|
| L0 base | OS, systemd, sshd, `rc.local`, the same content as anydbver's base images (D1) | every node of that OS |
| L1 preamble | `sudo`, `iproute`, `ca-certificates`, `/vagrant/tools`, `/vagrant/configs`, a pinned yq | every node of that OS |
| L2 repositories | vendor repo files and enabled streams, `percona-release`, EPEL, module disables | nodes with the same products |
| L3 packages | the exact package list of each version row, from the vendor repo | nodes with the same versions |

Images are tagged by a content hash of the recipe, the version row and the base digest, so identical nodes share one image and a second deploy of the same versions builds nothing. `--mount=type=cache` keeps dnf and apt downloads across builds, which replaces the Squid proxy, the dnf seed and the `docker commit` cache images. Builds for different nodes run in parallel. Package freshness: D2.

### 5.3 Create: parallel containers, explicit names

All containers start in parallel with the same `docker run` flags as anydbver, plus `--network-alias <node>`. IPs are assigned in node order.

### 5.4 Configure: an orchestrator on the host

Configuration runs as per-keyword shell recipes, embedded in the binary and executed with `docker exec`. A host-side orchestrator in Go runs them as a dependency graph: a replica's join step depends on its source's "ready" step, mongos depends on every shard's primary, PBM depends on MinIO and the replica set, pmm-client depends on the PMM server. Each step has a bounded timeout, polls at 1 s, and reports a structured error that names the node, the step and what it waited for. Galera and group replication joins stay one at a time for correctness, coordinated by the orchestrator instead of SSH lock files. sshd stays on every node for the contract and for users.

### 5.5 Other providers

- **docker-image and fast mode**: reimplemented in Go on the same plan and orchestrator, so image nodes, OS nodes and their wiring share one engine. `--fast` sets docker-image on every node.
- **kubectl**: k3d through its CLI. The operator flows of `run_k8s_operator.py` are reimplemented in Go with the same sources, CR edits and waits (D8). Operator manifests are fetched with one shallow fetch of the release tag.

### 5.6 Agent-facing design (from Phase 2)

The user decided on 2026-12-18 that agent features are designed in from Phase 2. They are additive, no existing output changes:

- `--json` on `list`, `deploy`, `versions` and the other query commands: nodes, IPs, ports, credentials and resolved versions.
- `plan`: resolve a deploy command without creating anything.
- `verify`: run the integration checks of every node and edge (replica running, `pbm status` shows S3, `pmm-admin list` shows the service, `patronictl list` shows one leader). These same checks are the harness's integration cases.
- Structured errors per node and step.
- An MCP server over these operations, once the engine exists.

### 5.7 Speed targets for Phase 2

These are targets to measure against, not results. With images already built (second deploy of the same versions):

| Deploy | anydbver cached | dbLaunch target |
|---|---|---|
| PSMDB 3-node replica set, el9 | 43 s | 15 s |
| PostgreSQL primary and replica, el9 | 63 s | 15 s |
| Percona Server source and replica, el8 | not measured | 15 s |
| PXC 3 nodes | 200 s | 60 s (bound by SST) |
| Same deploys with `--fast` | | 10 s |

A first deploy still pays the package download once, in parallel across nodes. Published prebuilt images for the newest versions would remove that too (optional, needs a registry).

## 6. Revised phases

| Phase | Change from the brief |
|---|---|
| 0 | Done: this document, the contract, the issues report and the regenerated parity seed. |
| 1 | CLI, parser, validation (including the new early checks), host commands, `plan` and `--json` for query commands, and the harness (CLI and parser diffs against the 187-command corpus). Written from scratch, not ported. |
| 2 | Engine: layered images, parallel create, orchestrator, `verify`, structured errors. Targets: Percona Server async replication on el8, a 3-node PSMDB replica set on **el9** (MongoDB has no Debian rows), PostgreSQL primary and replica on el9. Timings against anydbver on the same machine. |
| 3 | Every OS keyword by family, each with its harness results on every OS the version DB supports for it. |
| 4 | docker-image provider and kubectl provider (operators reimplemented in Go, D8). |
| 4b | Fast mode and its coverage table. |
| 5 | Release: docs and the skill (with the fixes of issues section 8, D10), MCP server, binaries for linux and darwin on amd64 and arm64. |

## 7. Decisions needed

| # | Question | Recommendation |
|---|---|---|
| D1 | Base images. anydbver's `zelmar/*-sshd-systemd:0.1.23` were overwritten in place and the Dockerfiles no longer reproduce them. Use them pinned by digest, or build dbLaunch's own base images with the same content? | Build dbLaunch's own, from `images-build` as a specification, pinned by digest and published under a dbLaunch name. The harness compares node content, not the image name. |
| D2 | Package freshness. anydbver resolves dependencies and `ca-certificates` against live mirrors on every deploy (except with a cache image). A cached L2/L3 layer freezes them. | Accept frozen layers, rebuild them when the version DB changes, after 7 days, or with a `--refresh` flag. |
| D3 | Version DB source and the version nag. dbLaunch shares `anydbver_version.db`. `update` fetches anydbver's master SQL, and every command compares the binary version with the `anydbver` row. | Keep the same file and URL while anydbver's schema is the reference. Compare dbLaunch's version against a `dblaunch` row when present, and print no nag otherwise. |
| D4 | Branding inside messages (`Run 'anydbver update'`, `anydbver help`, release URLs). | `dblaunch` everywhere in dbLaunch's own output, help included. |
| D5 | `test` and the shared test tables. Tests call `anydbver` from `PATH`, and 20 need fixes. | `dblaunch test` runs the running binary. Fixed and new cases live in the dbLaunch harness, not in the shared DB, so anydbver users are not affected by an `update`. |
| D6 | Output with no Ansible: progress lines, `playbook`, `shell`, `--verbose`. | Keep final messages and exit codes identical, new progress lines. `playbook` re-runs the configure graph of the namespace. `shell` opens a tools container with kubectl and helm. `--verbose` prints every recipe step and its output. |
| D7 | The 70 unreachable `extra_*` features (NDB, Vault, Samba AD, Odyssey, WAL-G, pgpool and more). | Do not port them. No CLI input reaches them today. |
| D8 | The k8s path. "Nothing from anydbver" includes `run_k8s_operator.py`. Reimplementing it is about 2,800 lines of behaviour plus 29 bugs. | Reimplement in Go in Phase 4. If k8s is needed earlier, say so and it moves up. |
| D9 | Keywords with no image under `--fast` (Patroni, repmgr, barman, Kerberos, NFS, mydb). | Exit 8 before creating anything, naming the keyword, as the brief says. |
| D10 | The agent skill documents commands that fail. | Copy it in Phase 5 with the fixes from issues section 8, not with the errors. |
| D11 | Live verification. About 15 findings come from code reading (Debian streaming replicas, MongoDB Community sharding, Barman templates, ProxySQL client package, `mysql:9.7,mysql-router`, PS 5.5, LDAP on el8). Baseline timings on this host are also missing. | Allow anydbver deploys in a dedicated namespace (`-n dblp0`), never the default one, never `anydbver test` (it ignores `-n`). |

## 8. Risks

- **Scope.** Rewriting everything from scratch, including the operator flows, is the largest cost. The analysis notes are the specification, but each keyword still needs its harness case on every supported OS.
- **Moving vendor repositories.** Package versions and dependencies change under both tools. The harness must run both tools on the same day, or compare against recorded snapshots.
- **Docker and BuildKit versions.** Layered builds need BuildKit (Docker 23+). The network alias removes the dependency on Docker 29's DNS behaviour.
- **Shared host state.** Both tools write the same `secret/` and cache directories. dbLaunch must not break anydbver's files there (keyfiles, inventories, cache images).
