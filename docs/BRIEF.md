# Rewrite brief: dbLaunch, a drop-in successor to anydbver

> The project is named **dbLaunch**. The binary is `dblaunch` (lowercase), and that is how it appears in commands, paths and code.

> **Superseded in part (2026-12-18).** The maintainer decided that dbLaunch is a new tool written from scratch that keeps only anydbver's command syntax and its meaning. The goals of byte-identical behaviour, shared host state, identical node files, and keeping or porting anydbver pieces (section 5.1) no longer apply. `CLAUDE.md`, `docs/CONTRACT.md` and `docs/ANALYSIS.md` sections 5 to 7 are the current direction. The rest of this brief is kept for context.

## 1. Context

[anydbver](https://github.com/zelmario/anydbver) is a Go CLI that builds throwaway, multi-node database environments for reproducing bugs. Each node is a Docker container running a real OS (Rocky 8/9/10, CentOS 7, Ubuntu focal/jammy/noble, Debian bookworm, SLES 15) with systemd. Database and tooling packages are installed from the vendors' real repositories, pinned to exact versions taken from a SQLite version database. It also drives Kubernetes operators on k3d.

It works, and people and agent skills depend on it, but it is slow and hard to change:

- A separate Ansible container reaches every node over SSH and runs one big playbook. Every task is an SSH round trip, nodes are created one at a time, and the whole playbook has a 20+ minute global timeout.
- Package installs take about 4 minutes per node. Three home-grown caches paper over this: cache images made with `docker commit`, a per-user Squid proxy, and a host-side dnf metadata seed.
- Adding a keyword means touching four places: Go (`cmd/anydbver/anydbver.go` alone is about 3,200 lines), SQL rows that translate the CLI into `extra_*` Ansible variables, an Ansible role, and bash scripts in `tools/`.

## 2. Goal

Build **dbLaunch**, a new project with a new binary, that:

1. **Is behaviourally identical to anydbver from the user's and the agent skills' side.** The only change a user sees is the binary name. Anything that runs `anydbver <args>` today must work with `dblaunch <args>`, and leave the same environment behind. Section 4 defines exactly what "identical" covers.
2. **Keeps 100% OS and package fidelity.** Every node is still a real OS container with systemd, packages are installed by that OS's own package manager from the real vendor repos, and versions are resolved exactly as anydbver resolves them today. No official database images replace OS nodes unless the user asked for `docker-image` (as today) or for the new `--fast` mode (section 4c).
3. **Deploys much faster and is much simpler inside.** Ansible, SSH between containers, and the three ad hoc caches go away.
4. **Adds a fast mode** for tests that do not need a full OS: official images, no install, wired together in seconds (section 4c).

anydbver stays as it is: it is frozen, not changed by this project.

## 3. Phase 0 first: your own analysis, before any code

Do not start from the plan in section 5. First analyse the anydbver source yourself, end to end, and write down what you find. The notes in this brief and in `PARITY_SEED.md` come from a first pass by another session. Treat them as hypotheses to verify, not facts. Where the code says otherwise, the code wins, and you correct the docs.

Clone anydbver next to this repo (read-only reference, never modified):

```sh
git clone https://github.com/zelmario/anydbver ../anydbver
```

Read all of it:

- `cmd/anydbver/*.go` and `pkg/**`: the CLI, the DSL parser, validation, version resolution, providers, naming, caches, chaos, Everest.
- `anydbver_version.sql` / `.db`: every table, especially `ansible_arguments`, `k8s_arguments`, `keyword_aliases`, `subcmd_aliases`, `version_series`, `version_sources`, `tests`, `test_cases`, `help_examples`, and the `*_version` package tables.
- `playbook.yml`, `roles/**`, `common/**`, `library/**`, `configs/**`: what each keyword installs and configures, per OS family, and the order between nodes.
- `tools/*.sh`, `tools/*.py`, including `run_k8s_operator.py` (about 2,800 lines).
- `images-build/**`: the node base images.
- `README.md`, `instructions.md`, `CACHING.md`, `MONGO.md`, `.claude/skills/anydbver/**` (the agent skill and its references), `claude-skill-evals/evals.json`.

Deliverables of Phase 0, committed before any engine code:

- **`docs/ANALYSIS.md`**: how anydbver works, step by step, for each provider (`docker`, `docker-image`, `kubectl`). For every keyword: what it installs (from which table or URL), what it configures, which scripts it runs, which other nodes it waits for and how. Include dead or unreachable code, bugs and surprises.
- **`docs/CONTRACT.md`**: the complete, verified user-visible contract (section 4 is the starting list). Each item must point at the code that defines it.
- **`docs/PARITY_SEED.md`** regenerated from the live database and corrected.
- An updated plan, if your analysis shows section 5 is wrong somewhere. Write down the change and the reason.

Stop after Phase 0 and report: the main findings, every place where the contract is ambiguous or where being identical looks impossible or unreasonably expensive, and the questions you need answered.

### First-pass findings to verify

- Roles already split install from configure through `install_only` (mysql, postgresql, mongodb, mariadb, patroni, pmm-client, tools_and_monitoring, user_security). Everything before the split installs packages, everything after configures.
- The `*_version` tables already hold exact package lists per version, OS and arch, plus `repo_url`, `repo_file`, `repo_enable_str`, `systemd_service` and `cnf_file`. Roles pick a row with a `version LIKE '<v>%' AND os=<dist> AND arch=<arch>` query ordered by numeric version, `LIMIT 1` (see `roles/*/vars/main.yml`, `package_info_sql`). The legacy `common/vars/package_description.yaml` (696 lines) is a fallback for some products.
- Nodes are configured in parallel (`strategy: free`) and coordinate by polling: a replica loops until its primary answers, a router waits for group replication, and so on.
- `deployHost` turns each keyword into `extra_*` inventory variables with the SQL query in `ExecuteQueries`, then rewrites `nodeN` references with regexes: plain IPs, the PMM URL with credentials, S3/MinIO URLs with bucket, and node lists for mongos, haproxy and pgbouncer.
- 70 of the 136 `extra_*` variables declared in `playbook.yml` have no `ansible_arguments` row, so no CLI input can set them (NDB, Vault, Samba AD, Odyssey, WAL-G, pgpool, `sample_db`, the `kubernetes` and `docker` roles, and more). The `lookup('env', …)` fallbacks never fire, because the Ansible container gets no environment.
- `valkey` without `docker-image` installs nothing: `extra_valkey_version` and `extra_sentinel` are read by no role.
- 15 scripts in `tools/` are referenced by nothing.
- Test cases 1-23 call `./anydbver ssh`, which no longer exists. Several tests have no check.
- Docker containers are created sequentially in `createNamespace`.
- The k8s path runs `run_k8s_operator.py` inside the Ansible image and downloads kubectl and yq on every run.

## 4. The compatibility contract (starting list, verify and complete it)

Identical means a script or the agent skill cannot tell the difference, apart from the binary name. In particular:

1. **CLI surface.** Every command and subcommand, positional argument, flag (long and short), default, help text, and shell completion: `deploy` (incl. `--keep`, `deploy help …`), `destroy` (`--remove-cache`), `list`, `exec`, `shell`, `namespace create|list|delete`, `container create|list`, `update [url]`, `versions` (`--os`, `--arch`, `--latest`, `--all`, `--json`), `test`, `playbook`, `everest`, `chaos` and all its subcommands, and the global flags `-p/--provider`, `-n/--namespace`, `-m/--memory`, `--cpus`, `--verbose`. Help text may say `dblaunch` where it says `anydbver`. Nothing else changes, apart from the one new flag `deploy --fast` (section 4c).
2. **The deploy DSL**, character for character: implicit `node0`, `default` as an alias for `node0`, `kw:version,opt=val,flag`, the `kw,opt` form, keyword and option aliases, `os:`, `provider:kubectl`, `docker-image[=img[:tag]]`, `expose`, k3d and `*-operator` switching a node to kubectl, the node-list keywords, `nodeN` references, `version_filter` rows, unpinned version resolution per OS, release prefixes, and validation with the same "did you mean" suggestions, *before* the implicit destroy.
3. **Exit codes** and their meaning: 0, 1, 2 not configured, 3 backend, 4 deploy failure (named `ANSIBLE_PROBLEM` in anydbver; keep the number), 5 docker-image mixed with other keywords, 6 unknown keyword, 7 unknown version, 8 unknown option.
4. **Environment variables** read today: `ANYDBVER_NO_CACHE_IMAGES`, `ANYDBVER_NO_RPM_CACHE`, `ANYDBVER_NO_DNF_SEED`, `ANYDBVER_PROGRESS_INTERVAL`, `ANYDBVER_TC_IMAGE`, `ANYDBVER_PING_IMAGE`, `XDG_CONFIG_HOME`, `XDG_CACHE_HOME`, `USER`. Keep the `ANYDBVER_` names. The cache switches keep working by controlling the new cache.
5. **Shared state on the host.** dbLaunch uses the *same* locations and names as anydbver, so it can list, exec into and destroy environments created by anydbver and the other way round:
   - config: `./.anydbver` if present, else `$XDG_CONFIG_HOME/anydbver/config` (`PROFILE=` / `LXD_PROFILE=`), with `secret/` (SSH keys) next to it
   - version DB: `anydbver_version.db` next to the config, same schema, same `update` behaviour
   - cache: `$XDG_CACHE_HOME/anydbver`
   - naming: container `<ns>-<user>-<node>` (dots → dashes), network `<ns>-<user>-anydbver`, k3d cluster names shortened with the same hash rule
6. **Each node's state after a deploy:** OS image and hostname, exact installed packages, enabled and running systemd units, config file paths and contents, data directories, users, passwords and grants (defaults such as `root` / `verysecretpassword1^`, `dba` / `secret`, `postgres`), listening ports, replication topology, files left on the node (`/vagrant/tools`, `/vagrant/configs`, `/usr/local/bin/run_sysbench.sh`, …), and sshd running with the same key.
7. **Output of query commands:** `list`, `namespace list`, `versions` (text and JSON), `deploy help` (keywords, aliases, subcommands, examples), `test list`.
8. **docker-image and kubectl providers** behave the same: same images, tags, ports, credentials, setup steps, k3d flags, operator versions and CRs.

## 4b. Everything anydbver deploys today is in scope

dbLaunch must deploy **every** topology anydbver can deploy today, with nothing dropped, simplified or postponed indefinitely. anydbver's value for testing is that each node is its own OS, gets everything installed on it, and then all nodes are wired to each other: replication, backups to S3, monitoring, proxies, auth. That wiring is the product, not a detail.

### Deploy order that must be preserved

As anydbver does it today (verify in `deployHosts`):

1. Validate everything, then destroy the namespace (unless `--keep`).
2. Create the network and all nodes.
3. **docker-image nodes first** (PMM server, MinIO, ClickHouse, Valkey, database images…): create them, wait for them, and run their setup (`SetupContainer`, `WaitClickHouse`).
4. **OS nodes:** each node installs everything requested for it, then configures, then connects to the other nodes (replication, S3, PMM, LDAP, …), waiting for whatever it depends on.
5. **Post-deploy wiring:** Coroot registration of the databases (`SetupCoroot`).

k3d clusters and operators run in the same deploy as the other nodes. Several clusters can coexist (test 35).

### Node composition that must keep working

- Several keywords on one node, all installed and wired together (for example `psmdb:…,replica-set=rs0 pbm:…,s3=node0/backup pmm-client:…,server=node0`).
- Mixed providers in one deploy: docker-image nodes, OS nodes and k3d nodes side by side (tests 26, 33, 34, 41, 46).
- Any number of nodes, any OS per node (`os:` on each node), mixed OSes in one cluster.

### Cross-node integrations (all must work, verify and complete this list in Phase 0)

| From (keyword, option) | To | What gets wired |
|---|---|---|
| any DB `master=` / `primary=` | another DB node | async / streaming replication, galera join, group replication join, replica set join, ClickHouse replica + Keeper |
| `mysql-router` (on `percona-server`/`mysql`/`mydb`) `master=` | group replication primary | router bootstrap after GR is ONLINE |
| `percona-proxysql` `master=` | MySQL/PXC/GR nodes | hostgroups for async, galera and group replication |
| `percona-orchestrator` `master=` | MySQL nodes | topology discovery |
| `sysbench` `mysql=`, `port=` | MySQL node or router | benchmark target |
| `pmm-client` `server=nodeN[:port]` | PMM server node (docker-image) | `pmm-admin config`, then `pmm-admin add` for the MySQL / MariaDB / PostgreSQL / Patroni / MongoDB service on the same node |
| `pmm-client:docker-image` `server=`, `mysql=` | PMM server, DB node | containerised client monitoring another node |
| `percona-backup-mongodb` `s3=nodeN/bucket` | MinIO node | pbm-agent with S3 storage |
| `pgbackrest` `s3=nodeN`, `repo=` | MinIO node / repo host | stanza + S3 or repo-host backups |
| `barman` `source=` | PostgreSQL node | rsync or streaming-only backups |
| `patroni` `master=`, `standby=` | etcd / Patroni leader, other cluster | HA cluster, standby cluster |
| `repmgr` (with `postgresql` `master=`) | PG primary | repmgr cluster |
| `haproxy-pg:nodes`, `haproxy-patroni:nodes`, `haproxy-galera:nodes` | listed nodes | load balancing with health checks (clustercheck, Patroni REST) |
| `percona-haproxy` | node with a haproxy-* keyword | Percona's haproxy build instead |
| `pgbouncer:nodes` | listed PG nodes | pooling |
| `mongos-cfg:rs/nodes`, `mongos-shard:rs/nodes,…` | config / shard replica sets | sharded cluster |
| `percona-search-mongodb` (mongot) | local mongod | vector search |
| `ldap-master:nodeN` / `default` | `ldap` node | LDAP auth on the DB |
| `kerberos-server=` (ps, pg, ppg, psmdb) | `kerberos` node | GSSAPI auth |
| `nfs-client:server=` | `nfs-server` node | NFS mount |
| `coroot-client:server=` | `coroot-server` node (docker-image) | database registered for monitoring |

Every row needs at least one harness case that deploys it and checks the wiring works (for example `pbm status` shows S3 storage, `pmm-admin list` shows the service, `patronictl list` shows running members, the replica reports replication running). A keyword or integration that is not ported is a blocker, not a known gap.

## 4c. Fast mode: image-based environments (new, additive)

Often a test does not need a full OS node, package installs and systemd: a few official MongoDB containers wired into a replica set are enough. dbLaunch adds a **fast mode** for that: **no OS node, no package install, no systemd, no Ansible**. Each node is the vendor's official or published container image (for example `percona/percona-server-mongodb`, `mongo`, `percona/percona-server`, `mysql`, `postgres`, `percona/percona-distribution-postgresql`, `minio/minio`, `percona/pmm-server`), started and then wired to the other nodes. The target is a ready environment in seconds.

This is the existing `docker-image` provider (`pkg/unmodified_docker`), extended. Today it covers mysql / percona-server / mariadb (with `master=`, `group-replication`), postgresql / percona-postgresql (with `master=`), percona-server-mongodb / mongodb (with `replica-set`, `master=`), clickhouse (cluster), valkey (cluster), minio, pmm-server, pmm-client, coroot-server and coroot-client.

**Activation, both additive:**

- **Per node, existing syntax:** `kw:version,docker-image[=image[:tag]]`. Everything that works with `docker-image` today keeps behaving exactly the same, contract included.
- **Whole deploy, new flag:** `dblaunch deploy --fast <same DSL>`. It applies `docker-image` to every node. If a keyword in the command has no image-based implementation, fail before creating anything, with exit code 8 and a message naming the keyword and saying to drop `--fast` for a full OS deploy.

Without `--fast` and without `docker-image`, nothing changes: full OS nodes, as today.

**Scope:**

- Extend image-based support to every keyword that has a usable official or vendor image. In Phase 0, write a coverage table: keyword → image → which options and which section 4b integrations work in fast mode. Candidates to check include percona-xtradb-cluster, percona-backup-mongodb (agent next to each mongod, storage on a MinIO fast-mode node), mongos-cfg / mongos-shard (sharded cluster from images), percona-proxysql, haproxy-*, pgbouncer, patroni, pgbackrest, mysql-router, percona-orchestrator, percona-xtrabackup, and pmm-client monitoring any fast-mode DB node.
- Cross-node wiring works the same way as for OS nodes: same DSL references (`master=`, `replica-set=`, `server=`, `s3=`…), same users and passwords, same ports.
- Versions are limited to published image tags. Resolve the DSL version to a tag (an exact pinned tag when given, otherwise the newest matching tag). If no tag matches, fail with exit code 7 and suggest the full OS mode, which can install any version in the version DB.
- Fast-mode nodes support `dblaunch exec`, `list`, `destroy`, `chaos` and naming like any other node.
- Additive only: commands that work today must keep behaving identically. Only combinations that fail today (for example `docker-image` on a keyword without an image implementation) may start working.

### Known conflicts, raise them in the Phase 0 report

Deleting Ansible makes these impossible to keep byte-identical. Propose a solution for each and wait for a decision:

- **Progress output of `deploy`.** anydbver prints Ansible `TASK [...]` lines and cache messages. Proposal: keep every final success and error message identical, accept different progress lines.
- **`playbook`** runs Ansible against the generated inventory. Proposal: re-apply the configure step of the current namespace with the new engine.
- **`shell`** opens a shell "with ansible and kubectl". Proposal: keep a tools image that has both.
- **`--verbose`** means `ansible-playbook -vvv`. Proposal: verbose output from the new engine.
- **The 70 unreachable features.** Proposal: do not port them. They cannot be reached from the CLI today.

## 5. Target architecture (proposal, revise it after Phase 0)

### 5.1 Keep

- The DSL parser and validation, ported faithfully together with anydbver's existing Go tests (`deploy_args_test.go`, `issue_fixes_test.go`, `inventory_quote_test.go`, `k3d_name_test.go`, …).
- The SQLite version database as the single source of truth: same schema, same `update` flow. Keep resolving options to params through the `ansible_arguments` query, so defaults, `always_add` and `version_filter` behave identically. The `extra_*` names become plain recipe parameters.
- The node base images in `images-build/`, sshd included.
- `chaos`, k3d, Everest, `pkg/unmodified_docker` (the docker-image provider), and `run_k8s_operator.py` as it is for now, run from a tools image with kubectl and yq baked in.

### 5.2 Replace

1. **A typed deployment plan instead of an INI inventory plus regex rewriting.** Parse the DSL into `Plan{Nodes[{Name, OS, Provider, Components[{Keyword, VersionRow, Params}]}]}`. `nodeN` references become references to nodes, resolved to IPs and URLs once the containers exist, producing exactly the values anydbver produces today.
2. **Install = `docker build` of a generated Dockerfile** per node, from the resolved version rows:
   ```dockerfile
   FROM <anydbver node base image for this OS>
   RUN --mount=type=cache,target=/var/cache/dnf <add the vendor repo exactly as the role does>
   RUN --mount=type=cache,target=/var/cache/dnf dnf install -y <exact package list from the version row>
   ```
   Same OS, same package manager, same repos, same packages: the result must equal what the role installs before its `install_only` split. BuildKit layer caching and cache mounts replace the cache images, Squid and the dnf seed. Nodes with the same install share one image. This covers every node keyword, not only database servers.
3. **Configure = per-keyword recipes run with `docker exec`**, no Ansible and no SSH between containers. Port each role's post-`install_only` tasks into a recipe script, reusing the `tools/*.sh` scripts the roles already call, with the same arguments. Keep the coordination model (nodes configure in parallel, followers wait for their leader), but give every wait an explicit timeout and a clear error naming the node and the step.
4. **Parallelism everywhere:** build images concurrently, create containers concurrently, configure concurrently.
5. **One recipe directory per keyword** (for example `recipes/<keyword>/`) holding its install logic per OS family, its configure script and its checks, embedded in the binary. Adding a keyword should touch only its recipe plus version DB rows.

## 6. How identical is proven

Build a contract harness that runs **anydbver** and **dbLaunch** side by side and diffs them. This harness is the definition of done. "It looks the same" is not.

1. **CLI surface:** snapshot `--help` of every command, the completion output, and the exit code and final message of every error path (unknown keyword, version, option, docker-image mix, …). Diff, with `anydbver` normalised to `dblaunch`.
2. **Parser:** for every deploy command in `tests`, `help_examples`, `instructions.md`, `README.md` and the skill references, compare what anydbver resolves (inventory lines, k8s args, docker-image args) with dbLaunch's plan rendered into the same form. This uses an internal test hook, not a new user-facing command.
3. **Environment state:** deploy the same command with each tool and snapshot every node: `/etc/os-release`, installed packages with versions (`rpm -qa` / `dpkg -l`), enabled and active units, listening ports, the relevant config files, users and grants, replication status, container names, network and hostnames. Diff.
4. **Functional:** all 59 built-in tests, with their broken cases fixed and a check added where one is missing, across the OS matrix the version DB supports, on amd64 (and arm64 where available).
5. **Integrations:** one case per row of the table in section 4b, plus the worked examples in `instructions.md` and the skill references, each with a check that the nodes are really wired together.

## 7. Phases

- **Phase 0: analysis and contract** (section 3). Stop and report.
- **Phase 1: skeleton and harness.** New repo, CLI surface and DSL parser ported, contract harness running. CLI and parser diffs at zero. All commands that do not deploy (`list`, `versions`, `deploy help`, `test list`, `exec`, `namespace …`, `destroy`, `chaos …`) identical.
- **Phase 2: engine.** Plan, Dockerfile generation, parallel build and create, docker exec configure. Prove it on one keyword per family: `percona-server` async replication on el8, a 3-node `percona-server-mongodb` replica set on jammy, `postgresql` primary + replica on el9. Report timings against anydbver on the same machine.
- **Phase 3: every node keyword, by family,** each one done only when its tests pass the harness on every supported OS:
  - MySQL: percona-server, mysql, mydb, percona-xtradb-cluster, mariadb, percona-xtrabackup, group replication + router, percona-proxysql, percona-orchestrator, sysbench
  - PostgreSQL: postgresql, percona-postgresql, patroni, repmgr, pgbackrest, barman, pgbouncer, haproxy-pg, haproxy-patroni
  - MongoDB: percona-server-mongodb, mongodb, percona-backup-mongodb, percona-search-mongodb, mongos-cfg, mongos-shard
  - Other: clickhouse, haproxy-galera, percona-haproxy, ldap, ldap-master, kerberos, nfs-server, nfs-client, minio, pmm-client, valkey (docker-image path)
- **Phase 4: docker-image and kubectl providers** ported, diffs at zero: pmm-server, pmm-client (image), minio, mysql, percona-server, mariadb, postgresql, percona-postgresql, percona-server-mongodb, mongodb, valkey, clickhouse, coroot-server, coroot-client, k3d, cert-manager, k8s-minio, k8s-pmm, k8s-pmm-ha, and every operator. Phases 3 and 4 can overlap: an OS-node integration that needs a docker-image node (pmm-client → pmm-server, pbm → minio) is done only when both sides are ported.
- **Phase 4b: fast mode** (section 4c): the `--fast` flag, the extended image coverage, and the fast-mode integrations, each with harness cases and timings. It can start once Phase 4 has ported the existing docker-image provider.
- **Release gate:** every keyword, every option, every integration in section 4b, and every built-in test passes the harness. Nothing is left out.
- **Phase 5: release.** Docs and the skill copied with only the binary name changed, release binaries for linux/darwin amd64/arm64, the same `update` flow.

Agent-facing additions are part of the design **from Phase 2** (decision of 2026-12-18), because the main use case is an agent reproducing a support ticket. They are strictly additive: no existing command, flag or output may change.

- `--json` on `list`, `deploy`, `versions` and every other query command: nodes, IPs, ports, credentials and resolved versions as data.
- `plan`: resolve a deploy command (versions, OS, providers, wiring) without creating anything.
- `verify`: check that every node and every cross-node integration really works, with a clear exit code.
- Structured errors naming the node, the step and the timeout.
- An MCP server exposing these operations as tools. It is a thin layer and can land in any phase after the engine exists.

## 8. Working rules

- Everything in the repository is written in English: code, comments, commit messages, docs, CLI output.
- The anydbver checkout is read-only reference material. Never modify it.
- Do not change the contract to make the implementation easier. If something cannot be identical, stop and ask.
- Bugs in anydbver are fixed in dbLaunch, not reproduced (decision of 2026-12-18). Each one is recorded in `docs/ANYDBVER_ISSUES.md`, a report for the anydbver developer, and as a deviation in `docs/CONTRACT.md`.
- Each keyword lands with its harness results. Never mark a phase done with failing diffs.
- Keep the dependency list short. Prefer the Go standard library and the Docker CLI or API.
