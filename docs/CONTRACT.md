<p align="center"><img src="images/logo.png" alt="dbLaunch" width="320"></p>

# dbLaunch interface contract

dbLaunch is a new tool that speaks anydbver's command syntax (decision of 2026-12-18, see `CLAUDE.md`). This file defines what that means: what a user or an agent types, what it means, and what the resulting environment must deliver. Everything not listed here is dbLaunch's own design.

References in brackets point at the numbered "Contract items" of the anydbver analysis notes, for example **[01 #23]** is item 23 of `docs/analysis/01-cli-dsl.md`. They say where anydbver defines the behaviour. They describe what to support, not code to port.

## 1. Same syntax, same meaning

### 1.1 Commands and flags

Every anydbver command, subcommand, positional argument and flag (long and short) is accepted with the same meaning **[01 #1]**, **[01 #2]**:

- `deploy` (`--keep`), `deploy help`, `deploy help keywords`, `deploy help <keyword>`
- `destroy` (`--remove-cache`), `list`, `exec [node] [-- cmd]`, `shell`
- `namespace create|list|delete`, `container create|list`
- `update [program]`, `versions [software]` (`--os`, `--arch`, `--latest`, `--all`, `--json`)
- `test <pattern|all|list>` (`--skip-os`, `--registry-cache`), `playbook`, `everest`, `chaos …`
- Global flags `-p/--provider`, `-n/--namespace`, `-m/--memory`, `--cpus`, `--verbose`, `-v/--version`

Output that users read the same way as with anydbver:

- `list` and `container list` print Docker's own `docker ps -a` table of the namespace's containers. With `--json`, dbLaunch's node list (node, provider, OS, state).
- `deploy help` prints the same three-line banner and then the full list of example deploys; `deploy help <keyword> [keyword...]` prints aliases, options with their defaults, and the examples that use the keyword; `deploy help keywords` lists the keywords. The examples are dbLaunch's own, `internal/corpus/{corpus,matrix,k8s}.txt`, and every one is proven by `verify`. `help keywords` and `help <keyword>` work too: anydbver's banner names them, but anydbver answers "Unknown help topic".

dbLaunch may add commands and flags (`plan`, `verify`, `--fast`, `--json` everywhere, `mcp`). It never changes the meaning of an existing one.

Where anydbver's behaviour is a bug (`docs/ANYDBVER_ISSUES.md` section 7), dbLaunch keeps the syntax and fixes the behaviour:

- `test` runs in the namespace given with `-n`, uses the running binary, adds `--registry-cache` to every `k3d` token, and exits 4 when a test fails. The tests are dbLaunch's own corpus, `internal/corpus/corpus.txt`, each proven by `verify`.
- `playbook` reruns the configuration steps of the recorded deploy on the existing OS nodes, then runs `verify`, which sets the exit code.
- `namespace create` and `container create` make bare OS nodes with systemd; `--privileged=false` gives an unprivileged node with a writable private cgroup (Docker 25 or later).
- `destroy --remove-cache` removes the `dblaunch/*` images no container uses, the k3d registry mirror volumes and the chart and manifest caches. dbLaunch adds `--dry-run` to print the list first. The images are shared by every user of the Docker host, so on a shared host it removes images other users would reuse.

### 1.2 The deploy DSL

The deploy language is the one users already type. All of these keep their meaning **[01 #8-22]**:

1. Node tokens `node0`, `node1`, … Tokens before the first node token belong to `node0`.
2. `keyword:version,option=value,flag`, and the `keyword,option` form when no version is given.
3. Keyword aliases (`ps`, `pxc`, `psmdb`, `pg`, `ppg`, `pbm`, `pmm`, `k8s-pg`, …) and the option alias `primary` for `master`. The full list is in `docs/PARITY_SEED.md`.
4. `os:<name>` per node, `provider:kubectl`, `docker-image[=image[:tag]]`, `expose=<port>`, `cpus=`.
5. `k3d` and any `*-operator` keyword make the node a Kubernetes node.
6. Node-list keywords: `mongos-cfg:rs/nodes`, `mongos-shard:rs/nodes,…`, `haproxy-pg:nodes`, `haproxy-patroni:nodes`, `haproxy-galera:nodes`, `pgbouncer:nodes`.
7. `nodeN` and `default` (as an option value) reference other nodes: `master=node0`, `s3=node0/bucket`, `server=node0:8443`, `source=node0`, `mysql=node0`, `kerberos-server=node2`, `ldap-master:node1`.
8. Every keyword and option in `docs/PARITY_SEED.md`, with the same defaults, except the password: for example `ps` user `root`, `psmdb` user `dba`, MinIO bucket `backup`, `cluster1` as the default cluster name. Every default password is `secret` (anydbver used `verysecretpassword1^` for most products, admin/admin for ProxySQL and admin for Coroot), decided by the maintainer on 2026-12-22, Kerberos users included. MinIO uses `minioadmin`/`minioadmin`, its own default, because it requires a secret key of 8 characters or more.
9. Unpinned and `latest` versions deploy the newest LTS series, else the newest GA series, that exists for the node OS and arch. A version prefix such as `8.4` deploys the newest matching release, and `8.4.1` never matches `8.4.13`.
10. The default OS is el8.

### 1.3 Validation and exit codes

1. Everything that can be checked is checked before anything is destroyed or created: keywords, options, versions per OS and arch, node references, OS support for each keyword, option combinations, and docker-image mixed with other keywords on one node.
2. Exit codes keep their numbers **[01 #27]**: 0 success, 1 usage or internal error, 2 Docker not usable by this user, 3 backend problem, 4 deploy failed, 5 docker-image mixed with other keywords on one node, 6 unknown keyword, 7 unknown or unavailable version, 8 unknown option or unsupported combination. `exec` returns the remote exit code.
3. Unknown keywords and options get a "did you mean" suggestion, chosen deterministically.
4. Message text is dbLaunch's own.

## 2. What a deploy must deliver

A deploy succeeds only when the environment works. `verify` checks each item below, and the harness runs `verify` on every case.

### 2.1 Every node

1. One container per node, reachable by `dblaunch exec nodeN`. Its hostname is `nodeN`, and other nodes in the namespace resolve that name.
2. Without `--fast` or `docker-image`: a real OS (`os:` value) with systemd as PID 1, packages from the vendor repository at the requested version, and services managed by systemd.
3. Inside a node, the root user can run the database client without a password (`mysql`, `psql`, `mongosh`, `clickhouse-client`) **[07 #17]**.
4. Default credentials and ports as in 1.2 item 8, so the commands in support notes keep working.
5. `user=` and `password=` name a database user that exists with full privileges, and replication, proxies and tools connect as it. anydbver never creates a `user=` other than root, so its replicas fail to connect (`docs/ANYDBVER_ISSUES.md` 3.24).
6. `start-db=0` installs and configures the server and leaves it stopped, on every database keyword.
7. `sql=` loads a SQL file once the server answers: an http(s) URL, signed when it carries S3 keys (`https://KEY:SECRET@node0:9000/bucket/file.sql`), and `.gz` files uncompressed. On `k8s-cnpg` and `k8s-crunchy` it also takes a local file, dbLaunch downloads it and loads it into the primary pod. anydbver's operator script never loads it on Crunchy 2.x clusters and needs a helper the container does not have (`docs/analysis/06b-k8s-operator-notes.md` section 18).

### 2.2 Products

The products and options that must deploy are the node keywords and Kubernetes keywords in `docs/PARITY_SEED.md`. The family notes list what anydbver configures for each one: users, grants, replication, plugins and services **[03]**, **[04]**, **[05]**, **[06]**. dbLaunch delivers the same function, configured its own way.

dbLaunch also deploys products anydbver does not have. They follow the same DSL rules and are proven by `verify` the same way:

- `alisql`: AliSQL, Alibaba's MySQL 8.0 branch, from the generic Linux tarballs of its GitHub releases (AliSQL publishes no package repository). The tarballs need OpenSSL 1.0, so AliSQL runs on `os:el8` (the default) and `os:el7`. It takes the MySQL options (`user`, `password`, `master`, `nogtid`, `sql`, `opts-file`, `start-db`). `duckdb` turns on the DuckDB storage engine and makes new tables DuckDB tables. With `master=` the node is an analytical replica of an InnoDB source (`ps`, `mysql` or another `alisql`), configured as AliSQL's DuckDB replica guide describes. `verify` writes rows to an InnoDB table on the source and reads them from the DuckDB table on the replica. It counts as a MySQL server for `pmm-client`, `percona-proxysql` and `coroot-client`.

### 2.3 Cross-node integrations

Each row needs a `verify` check and a harness case.

| From (keyword, option) | To | Works when |
|---|---|---|
| MySQL family `master=` | source | replica running, GTID auto-position (or position with `nogtid`) |
| `group-replication`, `master=` | GR primary | every member ONLINE |
| `mysql-router`, `master=` | GR primary | router ports 6446 and 6447 route to the cluster |
| `pxc` / `mariadb` `galera,master=` | donor | `wsrep_cluster_size` equals the member count |
| `percona-proxysql` `master=` | MySQL, PXC or GR nodes | hostgroups list the backends, queries route |
| `percona-orchestrator` `master=` | MySQL nodes | the cluster topology is discovered |
| `sysbench` `mysql=`, `port=`, `oltprw` | MySQL node or router | `sbtest` prepared, run script present |
| `pg` / `ppg` `master=` (`wal=logical`) | primary | streaming replica (or subscription) active |
| `repmgr` | PG primary | `repmgr cluster show` lists every node running |
| `patroni` `master=`, `standby=` | etcd and leader, other cluster | one leader, replicas running, standby leader follows |
| `pgbackrest` `s3=`, `repo=` | MinIO node, repo path | stanza created, a backup completes |
| `barman` `source=` (`method=`) | PG node | `barman check` passes, a backup completes |
| `haproxy-pg`, `haproxy-patroni`, `haproxy-galera` | listed nodes | backends healthy, writes reach the primary |
| `pgbouncer:nodes` | PG nodes | pooled connections reach PostgreSQL on 6432 |
| `psmdb` / `mongodb` `replica-set`, `master=` | primary | every member in the replica set |
| `mongos-cfg`, `mongos-shard` | config and shard sets | `sh.status()` lists every shard |
| `pbm` `s3=` | MinIO node | `pbm status` shows S3 storage, a backup completes |
| `pgbackrest`, `pbm` `s3=` | `minio` on an OS node | as with `minio:docker-image`: same keys, bucket, port 9000 and TLS. anydbver's OS MinIO listens on 9443 with other keys and `s3=` cannot reach it |
| `percona-search-mongodb` | local mongod | mongot health is SERVING |
| `clickhouse` `master=` | root node | Keeper quorum, replicas listed in `system.clusters` |
| `pmm-client` `server=nodeN[:port]` | PMM server | `pmm-admin list` shows the database service |
| `ldap-master:nodeN` | `ldap` node | an LDAP user logs in to the database |
| `kerberos-server=` | `kerberos` node | a Kerberos principal logs in to the database (PostgreSQL, PSMDB). Percona Server has no server-side Kerberos plugin, so there the principal gets a ticket on the node, as in anydbver |
| `nfs-client:server=` | `nfs-server` node | the export is mounted |
| `coroot-client:server=` | `coroot-server` node | the database is registered |
| `k8s-*` operators, `k8s-minio`, `k8s-pmm`, `cert-manager` | k3d cluster | the database CR is ready, backups reach MinIO when configured |

### 2.4 Mixed deploys

With `--fast`, a node runs from images when every keyword on it has one. A node with a keyword that has no image (`pbm`, `percona-proxysql`, `pgbouncer`...) runs a full OS, and the deploy says which nodes. An explicit `docker-image` on such a keyword is still an error (exit 8).

Several keywords on one node, docker-image nodes, OS nodes and k3d nodes in one deploy, any number of nodes, and a different OS per node all work together.

## 3. Not part of the contract

These are dbLaunch's own design and do not follow anydbver:

- All output text and formats, including `list`, `versions`, `deploy help` and progress lines. JSON output is the stable interface for scripts and agents.
- Config, cache and secret locations, the version database and its format, environment variable names.
- Container, network and image names on the host. dbLaunch does not list, enter or destroy anydbver environments, and the reverse.
- Files and layout inside nodes (anydbver's `/vagrant/*` tree included), as long as section 2 holds.
- The order and timing of deploy steps.
