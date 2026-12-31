<p align="center"><img src="docs/images/logo.png" alt="dbLaunch" width="320"></p>

# dbLaunch: deployment instructions

A support ticket rarely comes with a single server. You get "PXC 8.0 behind HAProxy, the backup fails", or "a sharded PSMDB cluster where PBM cannot reach the bucket". Before you can look at the bug, you have to build that topology. This guide shows how to describe it on one `dblaunch deploy` command line, what every building block means, and gives copy-paste examples for the common scenarios.

Every example below was deployed and proven with `dblaunch verify`. The topologies come from dbLaunch's own test lists (`internal/corpus/`).

If you read only two sections, read [Command anatomy](#command-anatomy) and the [Cheatsheet](#cheatsheet).

## Table of contents

1. [What dbLaunch does](#what-dblaunch-does)
2. [Install and update](#install-and-update)
3. [Command anatomy](#command-anatomy)
4. [Cheatsheet](#cheatsheet)
5. [Products you can deploy](#products-you-can-deploy)
6. [Versions](#versions)
7. [Operating systems](#operating-systems)
8. [Node options reference](#node-options-reference)
9. [Examples by scenario](#examples-by-scenario)
10. [Fast mode and docker-image](#fast-mode-and-docker-image)
11. [After the deploy: summary, info, exec, verify](#after-the-deploy-summary-info-exec-verify)
12. [Managing environments](#managing-environments)
13. [Injecting faults (chaos)](#injecting-faults-chaos)
14. [Agents: JSON, plan, MCP and the skill](#agents-json-plan-mcp-and-the-skill)
15. [Getting help from the CLI](#getting-help-from-the-cli)
16. [Troubleshooting](#troubleshooting)

## What dbLaunch does

dbLaunch builds throwaway, multi-node database environments on Docker, for reproducing bugs, testing upgrades and trying topologies. It speaks anydbver's command syntax: a command written for `anydbver` works with `dblaunch`.

1. **Each node is a container.** By default it is a real OS (Rocky Linux, Ubuntu, Debian, SLES) with systemd. Packages come from the vendor repositories at the exact version you ask for.
2. **Installs are cached as image layers.** The first deploy of a combination builds an image. A repeat deploy only starts containers and configures them, usually in seconds.
3. **Nodes configure in parallel.** A step waits only for what it needs, for example a replica for its source.
4. **`verify` proves the result.** A row written on the primary is read on every replica, a backup lands in MinIO, PMM lists the service.
5. **Kubernetes operators run on k3d**, a k3s cluster in containers, on the same machine.

## Install and update

dbLaunch needs Docker, and your user must be able to run `docker` without sudo. One command installs the latest release in `~/.local/bin`:

```
$ curl -fsSL https://raw.githubusercontent.com/zelmario/dblaunch/main/install.sh | sh
```

Releases ship builds for Linux and macOS on x86_64 and arm64, and Windows zips. `DBLAUNCH_VERSION=v0.1.0` installs a given release, `DBLAUNCH_INSTALL_DIR` picks the directory.

To learn about database versions released after your build, download the newest version catalogue:

```
$ dblaunch update
Version catalogue updated: 18 products, 23870 releases, generated 2026-12-21 16:11 UTC.
```

A GitHub Action regenerates the catalogue every night from the vendor repositories. New patch releases reach you with `dblaunch update`. A new dbLaunch release (new keywords, options or fixes) needs a new binary. `dblaunch update` also installs it: it downloads the release for your OS and CPU, checks its SHA-256 against `checksums.txt`, runs the new binary once and only then replaces the old one. `dblaunch update --catalog-only` leaves the binary alone. When the binary sits in a directory you cannot write, such as `/usr/local/bin`, it says so and keeps the old one.

## Command anatomy

A deploy is a list of node blocks:

```
dblaunch deploy  <node0 block>  node1 <node1 block>  node2 <node2 block> ...
```

- A node block is one or more items to install on that node, separated by spaces.
- The literal word `nodeN` (`node1`, `node2`, ...) starts the next node.
- Items before the first `nodeN` belong to `node0`. Writing `node0` explicitly is allowed.

Each item has this shape:

```
keyword[:version][,option=value][,flag]
```

| Separator | Meaning |
|---|---|
| `:` | between the keyword and its version |
| `,` | between the version and the options, and between options |
| `=` | between an option and its value |
| space | the next item on the same node, or the next node when the word is `nodeN` |

The simplest deploy installs the default Percona Server on node0:

```
$ dblaunch deploy ps
```

A source and a replica:

```
$ dblaunch deploy ps:8.4 node1 ps:8.4,master=node0
```

Read it left to right. node0 gets Percona Server 8.4. node1 gets Percona Server 8.4 with `master=node0`, so it replicates from node0.

**Options that name a node wire nodes together**: `master=node0`, `s3=node0/backup`, `server=node0:8443`, `mongos-cfg:cfg0/node3`. Any keyword combines with any other, on any number of nodes. The examples here are samples, not a fixed list of topologies.

Before you deploy, `plan` validates the command and shows the nodes, OS, resolved versions and the vendor image of each `docker-image` or `--fast` node, without creating anything. It also checks that those images and the operator versions you name exist:

```
$ dblaunch plan ps:8.4 node1 ps:8.4,master=node0
```

## Cheatsheet

```
# Default Percona Server on one node
dblaunch deploy ps

# PostgreSQL 17
dblaunch deploy pg:17

# Percona Server source and two replicas
dblaunch deploy ps:8.4 node1 ps:8.4,master=node0 node2 ps:8.4,master=node0

# Three-node PXC 8.4
dblaunch deploy pxc:8.4 node1 pxc:8.4,master=node0,galera node2 pxc:8.4,master=node0,galera

# Three-node PSMDB 8.0 replica set
dblaunch deploy psmdb:8.0,replica-set=rs0 node1 psmdb:8.0,replica-set=rs0,master=node0 node2 psmdb:8.0,replica-set=rs0,master=node0

# Patroni cluster with pgBackRest writing to MinIO
dblaunch deploy node0 minio:docker-image node1 ppg:17 patroni pgbackrest:s3=node0 node2 ppg:17,master=node1 patroni:master=node1 pgbackrest:s3=node0

# PMM 3 monitoring a Percona Server node
dblaunch deploy pmm:3.7.0,docker-image,port=12443 node1 ps:8.4 pmm-client:3.7.0-7,server=node0:8443

# PSMDB operator on k3d, two shards, with MinIO for backups
dblaunch deploy k3d cert-manager k8s-minio k8s-psmdb:1.23.1,replicas=3,shards=2

# Addresses and logins, a shell on node1, proof, cleanup
dblaunch info
dblaunch exec node1
dblaunch verify
dblaunch destroy
```

## Products you can deploy

Use the keyword or any alias. The CLI has the authoritative list:

```
$ dblaunch deploy help keywords
$ dblaunch deploy help percona-server
```

### Databases

| Keyword | Aliases | What it is |
|---|---|---|
| `percona-server` | `ps`, `percona-server-mysql` | Percona Server for MySQL |
| `percona-xtradb-cluster` | `pxc` | Percona XtraDB Cluster (Galera) |
| `mysql` | | MySQL Community |
| `mariadb` | | MariaDB |
| `alisql` | | AliSQL, Alibaba's MySQL 8.0 branch, with the DuckDB engine (not in anydbver) |
| `postgresql` | `pg`, `postgres` | PostgreSQL from PGDG |
| `percona-postgresql` | `ppg`, `percona-postgres` | Percona Distribution for PostgreSQL |
| `percona-server-mongodb` | `psmdb` | Percona Server for MongoDB |
| `mongodb` | `mongodb-community` | MongoDB Community |
| `percona-search-mongodb` | `mongot` | mongot, full-text and vector search next to PSMDB 8.3+ |
| `clickhouse` | `clickhouse-server` | ClickHouse, with ClickHouse Keeper for replicas |
| `valkey` | | Valkey, from its image |

### Replication, HA and proxies

| Keyword | What it is |
|---|---|
| `patroni` | PostgreSQL HA with etcd |
| `repmgr` | PostgreSQL replication manager with automatic failover |
| `percona-orchestrator` | MySQL topology manager |
| `percona-proxysql` | ProxySQL in front of MySQL replication or PXC |
| `haproxy-galera` | HAProxy in front of a Galera cluster |
| `haproxy-pg` | HAProxy in front of PostgreSQL, with `clustercheck` |
| `haproxy-patroni` | HAProxy in front of Patroni, with Patroni's REST checks |
| `percona-haproxy` | Percona's HAProxy build on the HAProxy node |
| `pgbouncer` | PostgreSQL connection pooler |
| `mongos-cfg`, `mongos-shard` | mongos of a sharded MongoDB cluster |

### Backup

| Keyword | Aliases | What it is |
|---|---|---|
| `pgbackrest` | | PostgreSQL backups, to a directory or MinIO |
| `barman` | | PostgreSQL backups over rsync or streaming |
| `percona-backup-mongodb` | `pbm` | MongoDB backups, to MinIO or a directory. Put it on every member of the replica set: PBM needs an agent next to each `mongod` |
| `percona-xtrabackup` | `pxb` | MySQL hot backups |

### Monitoring

| Keyword | Aliases | What it is |
|---|---|---|
| `pmm-server` | `pmm` | PMM Server, always from its image |
| `pmm-client` | | PMM agent, registers the node's database |
| `coroot-server` | `coroot` | Coroot (eBPF and database metrics) |
| `coroot-client` | `coroot-agent` | Registers a node's database with Coroot |

### Storage, directory and auth

| Keyword | Aliases | What it is |
|---|---|---|
| `minio` | | MinIO S3 storage |
| `nfs-server` | `nfs` | NFSv4 server exporting `/srv/nfs` |
| `nfs-client` | | Mounts the export at `/mnt/nfs` (or `mount=`) |
| `ldap` | | OpenLDAP server |
| `ldap-master` | | Makes the node an LDAP client: `ldap-master:node1`, or `ldap-master:node1,native` for PSMDB's own LDAP support. MongoDB Community has no LDAP logins: use `psmdb` |
| `kerberos` | | Samba AD domain controller (Kerberos KDC) |

### Kubernetes

| Keyword | Aliases | What it is |
|---|---|---|
| `k3d` | | A k3d cluster on this node |
| `cert-manager` | | cert-manager |
| `percona-xtradb-cluster-operator` | `k8s-pxc` | Percona Operator for PXC |
| `percona-server-mysql-operator` | `k8s-ps`, `k8s-mysql` | Percona Operator for MySQL |
| `percona-server-mongodb-operator` | `k8s-psmdb`, `k8s-mongo` | Percona Operator for MongoDB |
| `percona-postgresql-operator` | `k8s-pg` | Percona Operator for PostgreSQL |
| `cloudnative-pg-operator` | `k8s-cnpg`, `cnpg` | CloudNativePG |
| `crunchy-postgres-operator` | `k8s-crunchy`, `crunchy` | Crunchy Postgres for Kubernetes |
| `k8s-minio` | | MinIO in the cluster |
| `k8s-pmm` | | PMM Server in the cluster, monitoring the node's Percona operator clusters |
| `k8s-pmm-ha` | `pmm-ha` | PMM HA (Tech Preview) |

### Benchmark

| Keyword | What it is |
|---|---|
| `sysbench` | sysbench, prepared against a MySQL server |

## Versions

You can be as precise as you need:

```
dblaunch deploy ps            # the default series
dblaunch deploy ps:latest     # the same, written out
dblaunch deploy ps:8.4        # the newest 8.4 release
dblaunch deploy ps:8.4.3-3    # exactly this release
```

`dblaunch versions` shows what each keyword can deploy, end-of-life series included, one line per series:

```
$ dblaunch versions psmdb --latest
Percona Server for MongoDB (percona-server-mongodb): 12 versions
  8.3  preview  8.3.18-6
  8.0  lts      8.0.40-17
  7.0  lts      7.0.50-26
  6.0  eol      6.0.30-24
Output omitted
```

- `dblaunch versions` without a keyword gives every product with its newest version.
- `--latest` keeps the newest version of each series, `--os` and `--arch` filter by platform.
- `--all` lists each version with the OS and architectures it exists for.
- An unpinned keyword deploys the newest `lts` series (else `ga`). `preview` and `eol` series deploy only when you name them, for example `psmdb:4.4`.

- Versions come from the version catalogue, read from the vendor repositories. Each binary carries the catalogue of its build day. `dblaunch update` downloads the newest one, and the newest dblaunch release when there is one.
- A version is resolved for the node's OS and CPU. When a release does not exist there, the deploy stops before creating anything, with exit code 7 and the platforms that do have it.
- PMM client versions carry the package release: `pmm-client:3.7.0-7`.
- `version=` is the same as the version after the colon: `pg,version=16.4` is `pg:16.4`. Giving both with different values is an error.
- PostgreSQL tools are pinned the same way: `patroni:4.0.6`, `pgbackrest:2.55.0`, `barman:3.13.0`, and `pgbouncer:1.26.2,node1` (the version comes before the node list). Percona's apt repositories keep only recent builds, so an old version may exist on EL and not on Ubuntu: `dblaunch versions patroni --all` shows where. `verify` checks that the package installed is the build asked for. repmgr takes no version: its package is built for each PostgreSQL major.
- A physical replica (`master=`, or Patroni) needs the same PostgreSQL major as its source. `plan` rejects `pg:17 node1 pg:16,master=node0`; add `wal=logical` for logical replication across majors.

## Operating systems

Add `os:<name>` to a node block to choose its OS. The default is `el8`.

```
dblaunch deploy os:el9 pg:17
dblaunch deploy os:jammy ps:8.4 node1 os:jammy ps:8.4,master=node0
dblaunch deploy os:bookworm minio node1 os:bookworm psmdb:8.0,replica-set=rs0 pbm:latest,s3=node0/backup
```

| OS | Family |
|---|---|
| `el7`, `el8`, `el9`, `el10` | Rocky Linux (CentOS 7 for el7) |
| `focal`, `jammy`, `noble` | Ubuntu 20.04, 22.04, 24.04 |
| `bookworm` | Debian 12 |
| `sles15` | SUSE Linux Enterprise 15 |

Not every vendor builds for every OS. `dblaunch versions <keyword> --os <name>` tells you before you deploy. Two cases worth knowing: AliSQL runs on el7 and el8 only (its builds need OpenSSL 1.0), and Kerberos needs a Debian or Ubuntu node.

### Windows nodes

A customer runs PostgreSQL on Windows, and the problem only shows up there. `os:win2022` gives you a Windows Server 2022 node with PostgreSQL from the EDB installer, the one Windows users install:

```
dblaunch deploy os:win2022 pg:17
dblaunch deploy os:win2022 pg:17 node1 os:win2022 pg:17,master=node0
```

Each node is a KVM virtual machine in a container, run by [dockur/windows](https://github.com/dockur/windows). The first deploy downloads Microsoft's evaluation ISO (5 GB, 4 minutes on our test host), installs Windows (5 minutes) and PostgreSQL (4 minutes) once. dbLaunch keeps both disks as Docker volumes (`dblaunch-windows-*`), so later deploys start every node from a copy: two replicating PostgreSQL nodes take 65 s, a bare Windows node 23 s.

Get in the way you get into any node, plus the desktop:

| What | How |
|---|---|
| PowerShell | `dblaunch exec node0`, or `dblaunch exec node0 -- Get-Service postgres*` |
| psql | `dblaunch exec node0 -- psql`, or port 5432 at the node address from Linux |
| Remote Desktop | the `localhost` port `info` shows, user `dba`, password `secret` |
| The screen in a browser | the `http://localhost` URL `info` shows |

On a remote Docker host, open a tunnel first: `ssh -L <rdp port>:127.0.0.1:<rdp port> -L <browser port>:127.0.0.1:<browser port> host`.

What you need and what to know:

- **KVM on the Docker host** (`/dev/kvm`), an x86_64 host, and the `ssh` client on the machine you run dblaunch from. Linux has KVM when virtualization is on in the BIOS, and Docker Desktop with WSL 2 passes it to containers; Docker Desktop on a Mac has none. `dblaunch doctor` tells you on Linux.
- **4 GB of RAM per node** (`--memory` changes it) and about 10 GB of disk per node, beside 20 GB of cached disks and the 1 GB dockur image. `docker system df` shows each disk at 64 GB: that is its size inside Windows, not what it takes on the host.
- **Evaluation license.** Windows Server evaluation runs 180 days from the cached install, and Microsoft does not allow redistributing it: each host builds its own disks, and no image is published.
- **PostgreSQL options on Windows:** `master=`, `password=` and `sql=`. Physical replication works between Windows nodes only: PostgreSQL cannot stream between Windows and Linux. A replica takes about 30 s to copy even an empty primary: the Windows server is slow to serve a base backup.
- **Not yet:** MySQL, Percona Server and MongoDB on Windows, Windows Server 2025, and the PostgreSQL tools (Patroni, pgBackRest, PgBouncer) on a Windows node. `plan` refuses them with exit code 8.

The full guide, with troubleshooting commands for PostgreSQL on Windows and how to manage the cached disks, is [docs/WINDOWS.md](docs/WINDOWS.md).

## Node options reference

These are the options you will use most. `dblaunch deploy help <keyword>` lists every option of a keyword with its default.

### MySQL family (`ps`, `mysql`, `mariadb`, `pxc`, `alisql`)

| Option | Meaning |
|---|---|
| `master=nodeN` | Replicate from nodeN (GTID by default) |
| `nogtid` | Replicate by binary log position. Set it on the replica and on its source |
| `group-replication` | Join a Group Replication cluster (ps, mysql) |
| `mysql-router` | Run MySQL Router, read-write on 6446, read-only on 6447 |
| `galera` | Join a Galera cluster (pxc, mariadb) |
| `clustercheck` | Run clustercheck on 9200 (pxc), for HAProxy |
| `rocksdb` | Enable MyRocks (ps) |
| `duckdb` | Enable DuckDB tables (alisql); with `master=`, an analytical replica |
| `user=`, `password=` | The database user (default `root` / `secret`) |
| `sql=URL` | Load a SQL file once the server answers (http, https or MinIO URL, `.gz` too) |
| `opts-file=` | Add a configuration file |
| `start-db=0` | Install and configure, leave the server stopped |
| `kerberos-server=nodeN` | Kerberos logins with the KDC on nodeN (ps) |

### PostgreSQL family (`pg`, `ppg`)

| Option | Meaning |
|---|---|
| `master=nodeN` | Streaming replica of nodeN. nodeN may be a replica itself (cascading) |
| `wal=logical` | `wal_level=logical`. With `master=`, a logical replica (subscriber) of nodeN, which may run another major |
| `logical-db=db` | Database to replicate logically (default `sbtest`). With `master=`, it makes the node a logical replica |
| `opts-file=` | Add a `postgresql.conf` file (`name = value` lines); it wins over dbLaunch's settings. With Patroni, its lines go to `patroni.yml` |
| `clustercheck` | Health check on 9200, for `haproxy-pg` |
| `tde`, `tde=vault`, `tde-wal` | pg_tde with a key file or Vault, and WAL encryption (ppg 17+) |
| `user=`, `password=` | The database user (default `postgres` / `secret`), a superuser; with Patroni too |
| `sql=URL`, `start-db=0`, `kerberos-server=nodeN` | As for MySQL |

### MongoDB family (`psmdb`, `mongodb`)

| Option | Meaning |
|---|---|
| `replica-set=rs0` | Member of replica set rs0 |
| `master=nodeN` | Join the replica set started on nodeN |
| `role=shard`, `role=cfg` | Shard member or config server |
| `user=`, `password=` | The admin user (default `dba` / `secret`) |
| `kerberos-server=nodeN` | GSSAPI logins with the KDC on nodeN (psmdb) |

A mongos node runs `psmdb` (for the binaries) plus `mongos-cfg:cfg0/node3,node4` and `mongos-shard:rs0/node0,node1,rs1/node2`.

### Tools that point at other nodes

| Option | Used by | Meaning |
|---|---|---|
| `s3=nodeN[/bucket]` | `pbm`, `pgbackrest` | Store backups in MinIO on nodeN |
| `repo=/path` | `pgbackrest` | Store backups in a directory |
| `source=nodeN` | `barman` | Back up the PostgreSQL server on nodeN |
| `method=rsync`, `method=streaming-only` | `barman` | How Barman takes backups |
| `server=nodeN[:port]` | `pmm-client`, `coroot-client`, `nfs-client` | The server to register with or mount |
| `master=nodeN` | `percona-proxysql`, `percona-orchestrator`, `patroni` | The source or cluster to work with |
| `mysql=nodeN`, `port=` | `sysbench` | The MySQL server (or proxy) to load. sysbench, ProxySQL, Orchestrator and Barman log in with the `user=` and `password=` of the server they use, unless you give their own |
| `node0,node1,...` | `haproxy-*`, `pgbouncer` | The backends, as the version part. `pgbouncer:1.26.2,node1` pins PgBouncer too, and options follow the nodes: `pgbouncer:node1,password=foo` |

### Container options

| Option | Meaning |
|---|---|
| `docker-image` | Run the vendor image instead of a real OS |
| `docker-image=repo/image:tag` | Run this image |
| `expose=3306` or `expose=13306:3306` | Publish a port on this host |
| `port=12443` | Host port of PMM Server's web UI |
| `cpus=2`, `cpuset=0-3`, `memory=2g` | Limits of an image node |

`--cpus` and `--memory` on the command line limit every node.

### Kubernetes

| Option | Used by | Meaning |
|---|---|---|
| `nodes=3` | `k3d` | k3d server nodes |
| `ingress=443`, `ingress-type=nginx` | `k3d` | Ingress controller and its host port |
| `registry-cache=URL` | `k3d` | A registry mirror to try first |
| `replicas=3` | operators | Database pods |
| `shards=2` | `k8s-psmdb` | Shards (0 for a replica set) |
| `proxysql` | `k8s-pxc` | ProxySQL instead of HAProxy |
| `db-version=` | `k8s-pxc`, `k8s-psmdb`, `k8s-pg`, `crunchy`, `k8s-cnpg` | Database image version |
| `helm` | operators | Install with Percona's Helm charts |
| `namespace=`, `cluster-name=` | operators | Where and under which name |
| `s3=https://KEY:SECRET@host/bucket`, `bucket=` | operators | Backup storage other than `k8s-minio` |
| `standby` | `k8s-pg` | A standby cluster of the first one |

## Examples by scenario

### MySQL, Percona Server and MariaDB

```
# Source and replica, binary log positions instead of GTID
dblaunch deploy ps:8.0,nogtid node1 ps:8.0,master=node0,nogtid

# Chained replication: node2 replicates from node1
dblaunch deploy ps:8.4 node1 ps:8.4,master=node0 node2 ps:8.4,master=node1

# MyRocks
dblaunch deploy ps:8.4,rocksdb node1 ps:8.4,master=node0,rocksdb

# Your own user, on every node
dblaunch deploy ps:8.4,user=bob,password=Pa55word node1 ps:8.4,master=node0,user=bob,password=Pa55word

# MySQL Community and MariaDB
dblaunch deploy mysql:8.0 node1 mysql:8.0,master=node0
dblaunch deploy os:noble mariadb:11.4 node1 os:noble mariadb:11.4,master=node0
```

### Percona XtraDB Cluster and Galera

```
# Three PXC nodes, plus an async replica
dblaunch deploy pxc:8.0 node1 pxc:8.0,master=node0,galera node2 pxc:8.0,master=node0,galera node3 ps:8.0,master=node0

# PXC behind HAProxy, with clustercheck
dblaunch deploy pxc:8.0,clustercheck node1 pxc:8.0,master=node0,galera,clustercheck node2 pxc:8.0,master=node0,galera,clustercheck node3 haproxy-galera:node0,node1,node2

# MariaDB Galera behind HAProxy, on Ubuntu
dblaunch deploy os:jammy mariadb:11.4,galera node1 os:jammy mariadb:11.4,master=node0,galera node2 os:jammy mariadb:11.4,master=node0,galera node3 os:jammy haproxy-galera:node0,node1,node2
```

### Group Replication and MySQL Router

```
dblaunch deploy ps:8.4,group-replication node1 ps:8.4,group-replication,master=node0 node2 ps:8.4,group-replication,master=node0

# With MySQL Router on a fourth node
dblaunch deploy mysql:8.4,group-replication node1 mysql:8.4,group-replication,master=node0 node2 mysql:8.4,group-replication,master=node0 node3 mysql:8.4,mysql-router,master=node0
```

### ProxySQL, Orchestrator and XtraBackup

```
# ProxySQL in front of a source and a replica, sysbench through ProxySQL
dblaunch deploy ps:8.4 node1 ps:8.4,master=node0 node2 percona-proxysql:master=node0 node3 ps:8.4 sysbench:latest,mysql=node2,port=6033,oltprw

# Orchestrator watching a replication topology
dblaunch deploy os:jammy ps:8.0 node1 os:jammy ps:8.0,master=node0 node2 os:jammy percona-orchestrator:master=node0

# XtraBackup next to every server
dblaunch deploy ps:8.4 pxb node1 ps:8.4,master=node0 pxb
```

### AliSQL with DuckDB

AliSQL replicates an InnoDB source into DuckDB tables, for analytical queries:

```
dblaunch deploy ps:8.0 node1 alisql,duckdb,master=node0
```

`verify` writes rows to an InnoDB table on the source and reads them from the DuckDB table on the replica.

### PostgreSQL replication

```
dblaunch deploy pg:18 node1 pg:18,master=node0 node2 pg:18,master=node0

# Cascading replica: node2 copies node1, which copies node0
dblaunch deploy pg:17 node1 pg:17,master=node0 node2 pg:17,master=node1

# Logical replication of the postgres database, from PostgreSQL 16 to 17
dblaunch deploy pg:16,wal=logical node1 pg:17,master=node0,wal=logical,logical-db=postgres

# Your own postgresql.conf settings
dblaunch deploy pg:17,opts-file=./tuning.conf

# Percona Distribution for PostgreSQL with pg_tde
dblaunch deploy ppg:17,tde node1 ppg:17,tde,master=node0
dblaunch deploy ppg:18,tde=vault,tde-wal node1 ppg:18,tde=vault,tde-wal,master=node0
```

### PostgreSQL HA: Patroni, repmgr, HAProxy, PgBouncer

```
# Patroni, three nodes
dblaunch deploy ppg:18 patroni node1 ppg:18,master=node0 patroni:master=node0 node2 ppg:18,master=node0 patroni:master=node0

# Patroni with pgBackRest, HAProxy and PgBouncer, on Ubuntu
dblaunch deploy os:jammy ppg:17 patroni pgbackrest node1 os:jammy ppg:17,master=node0 patroni:master=node0 pgbackrest node2 os:jammy haproxy-patroni:node0,node1 node3 os:jammy pgbouncer:node2

# repmgr with automatic failover
dblaunch deploy pg:16 repmgr node1 pg:16,master=node0 repmgr node2 pg:16,master=node0 repmgr

# PgBouncer in front of the primary
dblaunch deploy pg:17 node1 pg:17,master=node0 node2 pgbouncer:node0
```

### PostgreSQL backups

```
# pgBackRest to MinIO
dblaunch deploy minio node1 pg:17 pgbackrest:s3=node0/backup

# pgBackRest to an NFS share
dblaunch deploy nfs node1 pg nfs-client:server=node0 pgbackrest:repo=/mnt/nfs/pgbackrest

# Barman, streaming only
dblaunch deploy pg:17 node1 barman:source=node0,method=streaming-only
```

### MongoDB replica sets and backups

```
dblaunch deploy psmdb:8.0,replica-set=rs0 node1 psmdb:8.0,replica-set=rs0,master=node0 node2 psmdb:8.0,replica-set=rs0,master=node0

# PBM writing to MinIO
dblaunch deploy minio node1 psmdb:8.0,replica-set=rs0 pbm:s3=node0/backup node2 psmdb:8.0,replica-set=rs0,master=node1 pbm:s3=node0/backup

# MongoDB Community
dblaunch deploy mongodb:8.0,replica-set=rs0 node1 mongodb:8.0,replica-set=rs0,master=node0 node2 mongodb:8.0,replica-set=rs0,master=node0

# Full-text and vector search with mongot (PSMDB 8.3+)
dblaunch deploy psmdb:8.3,replica-set=rs0 mongot node1 psmdb:8.3,replica-set=rs0,master=node0 mongot node2 psmdb:8.3,replica-set=rs0,master=node0 mongot
```

### MongoDB sharded clusters

One shard of three members, a config server and a mongos:

```
dblaunch deploy node0 psmdb:7.0,replica-set=rs0,role=shard node1 psmdb:7.0,replica-set=rs0,role=shard,master=node0 node2 psmdb:7.0,replica-set=rs0,role=shard,master=node0 node3 psmdb:7.0,replica-set=cfg0,role=cfg node4 psmdb:7.0 mongos-cfg:cfg0/node3 mongos-shard:rs0/node0,node1,node2
```

Add shards the same way: more `role=shard` replica sets (`rs1`, `rs2`), each listed in `mongos-shard:rs0/node0,node1,node2,rs1/node3,node4,node5`. Add `pbm` to every member for backups. Any number of shards, members and mongos nodes works.

### ClickHouse

Two shards with two replicas each. Nodes with the same `master=` form one replicated shard:

```
dblaunch deploy clickhouse:26.8 node1 clickhouse:26.8,master=node0 node2 clickhouse:26.8,shard=2 node3 clickhouse:26.8,master=node2,shard=2
```

### Valkey

Valkey runs from its image. A primary, a replica, and a replica with Sentinel:

```
dblaunch deploy valkey:latest,docker-image node1 valkey:latest,docker-image,master=node0 node2 valkey:latest,docker-image,master=node0,sentinel
```

### PMM

PMM Server always runs from its image. `port=` publishes its web UI on this host. Each `pmm-client` registers its node's database:

```
dblaunch deploy pmm:3.7.0,docker-image,port=12443 node1 ps:8.4 pmm-client:3.7.0-7,server=node0:8443 node2 pxc:8.0 pmm-client:3.7.0-7,server=node0:8443 node3 ppg:17 pmm-client:3.7.0-7,server=node0:8443 node4 psmdb:8.0,replica-set=rs0 pmm-client:3.7.0-7,server=node0:8443 node5 mariadb:11.4 pmm-client:3.7.0-7,server=node0:8443
```

Open `https://localhost:12443` and log in as `admin` / `secret`. PMM 3 listens on 8443 inside its node, PMM 2 on 443.

### Coroot

```
dblaunch deploy node0 coroot node1 psmdb:latest,replica-set=rs0 coroot-client:server=node0 node2 psmdb:latest,replica-set=rs0,master=node1 coroot-client:server=node0
```

The UI listens on 8080, login `admin` / `secret`.

### LDAP and Kerberos

```
# PSMDB replica set with LDAP logins
dblaunch deploy ldap node1 ldap-master:default psmdb:8.0,replica-set=rs0 node2 ldap-master:default psmdb:8.0,replica-set=rs0,master=node1

# The same with PSMDB's native LDAP (security.ldap in mongod.conf, roles from LDAP groups)
dblaunch deploy ldap node1 ldap-master:node0,native psmdb:8.0,replica-set=rs0 node2 ldap-master:node0,native psmdb:8.0,replica-set=rs0,master=node1

# Percona Server and PostgreSQL as LDAP clients
dblaunch deploy ldap node1 ldap-master:node0 ps:8.4 node2 ldap-master:node0 pg:17

# PostgreSQL with Kerberos (the KDC needs Debian or Ubuntu)
dblaunch deploy kerberos os:jammy node1 pg:17,kerberos-server=node0 node2 pg:17,master=node1,kerberos-server=node0
```

The LDAP directory is `dc=percona,dc=local`, with users `dba`, `perconaro` and `postgres`. On PSMDB, `ldap-master` logs `perconaro` in through saslauthd (PLAIN, `$external`), as anydbver does. With `ldap-master:node0,native`, mongod binds to LDAP itself and takes roles from LDAP groups: `dbas` (`dba`) is root, `developers` (`perconaro`) reads database `percona`. The Kerberos realm is `EXAMPLE.NET`, with users `dbauser01` to `dbauser03` and `devuser01` to `devuser03`, all with password `secret`.

### Kubernetes operators on k3d

The first word `k3d` creates the cluster. The operators and their databases follow:

```
# PXC with backups to MinIO in the cluster
dblaunch deploy k3d k8s-minio cert-manager k8s-pxc:1.20.0,replicas=3

# PXC with ProxySQL
dblaunch deploy k3d cert-manager k8s-pxc:1.20.0,replicas=3,proxysql

# Sharded PSMDB
dblaunch deploy k3d cert-manager k8s-minio k8s-psmdb:1.23.1,replicas=3,shards=2

# Percona PostgreSQL, and a standby cluster in another namespace
dblaunch deploy k3d cert-manager k8s-minio k8s-pg:3.1.0,replicas=2
dblaunch deploy k3d k8s-minio:latest,certs=self-signed cert-manager k8s-pg:2.7.0,replicas=1 k8s-pg:2.7.0,namespace=pgo1,standby,replicas=1

# CloudNativePG and Crunchy
dblaunch deploy k3d k8s-cnpg:1.30.1,replicas=3
dblaunch deploy k3d crunchy:replicas=2

# PMM in the cluster, monitoring PXC
dblaunch deploy k3d cert-manager k8s-pmm k8s-pxc:1.20.0,replicas=1

# PMM 3, monitoring PostgreSQL and MongoDB
dblaunch deploy k3d cert-manager k8s-pmm:3.9.1 k8s-pg:3.1.0,replicas=1 k8s-psmdb:1.23.1,replicas=1
```

With `k8s-pmm` on the node, every `k8s-pxc`, `k8s-psmdb`, `k8s-pg` and `k8s-ps` cluster is deployed with its `pmm-client` sidecar enabled and pointed at `monitoring-service.monitoring`. On PMM 3, dbLaunch creates a service account token through PMM's API and puts it in the key the operator reads (`pmmservertoken`, or `PMM_SERVER_TOKEN`). On PMM 2, PXC and PSMDB log in with the admin password, and PG and PS get an API key. `k8s-pmm` without a version deploys PMM 2.42.0, as anydbver does, unless an operator on the node supports PMM 3 only (k8s-pg 3.1.0+, k8s-psmdb 1.24.0+, k8s-ps 0.10.0+): then it deploys PMM 3.9.1. `verify` proves PMM lists each cluster's services.

`dblaunch shell` opens a shell with `kubectl`, `helm` and `k3d`, and `KUBECONFIG` set for the cluster. `dblaunch info` shows each cluster's passwords, read from the operators' secrets, and the `kubectl exec` command to open a client.

The operators start their pods one at a time, so a cluster takes minutes, not seconds. The PSMDB operator with 13 pods takes about 200 s on a 20-core machine. `docs/BENCHMARKS.md` has the numbers.

`dblaunch everest` deploys Percona Everest on k3d, with its UI on port 8080.

### NFS

```
dblaunch deploy nfs node1 pg nfs-client:server=node0 pgbackrest:repo=/mnt/nfs/pgbackrest
```

The NFS server needs the host kernel's `nfsd` module.

### sysbench

sysbench prepares its tables against the server you name, and `oltprw` runs a short read-write load:

```
dblaunch deploy node0 ps:8.4,group-replication node1 ps:8.4,group-replication,master=node0 node2 ps:8.4,mysql-router,master=node0 node3 ps:8.4 sysbench:latest,mysql=node2,port=6446,oltprw
```

## Fast mode and docker-image

Without options, each node is a real OS with systemd and vendor packages. That is what a customer runs, and what you want for most reproductions.

When you only need the database, `--fast` runs every node from the vendor image, with no package install and no systemd:

```
$ dblaunch deploy --fast pg node1 pg:master=node0
```

`docker-image` does the same for one node, and `docker-image=repo/image:tag` picks the image:

```
dblaunch deploy pg:17,docker-image node1 pg:17,docker-image,master=node0
dblaunch deploy psmdb:8.0,docker-image,replica-set=rs0 node1 psmdb:8.0,docker-image,replica-set=rs0,master=node0
```

A node with `docker-image` cannot run other keywords, because the image is the node (exit code 5). With `--fast`, nodes whose keywords have no image (pbm, proxysql, pgbouncer) run a real OS instead, and dbLaunch says so.

Images apply fewer options than a full OS: replication (`master=`, `replica-set=`, `role=`, `wal=logical`), `password=`, `group-replication`, `nogtid`, and `opts-file` for PostgreSQL. With `--fast`, a node that uses another option (`user=`, `sql=`, `start-db=0`, `kerberos-server=`, `tde`, `galera`…) runs a real OS, so the option takes effect. With `docker-image`, `plan` refuses it (exit code 8) rather than ignore it.

## After the deploy: summary, info, exec, verify

While a deploy runs, finished steps print as they end. A status line shows the steps still running, for how long, and what they do: the package being downloaded (`(69/72): percona-postgresql16-libs-16.16 559 kB/s`) or the layers of a prebuilt image. A first image build never looks like a hang. Without a terminal (CI, a pipe), the same status prints every 30 s.

When the deploy ends, dbLaunch prints how to get into every node:

```
node0 (el9, 192.168.240.2): percona-server-mongodb 8.0.40-17
  To connect to MongoDB:          dblaunch exec node0 -- mongosh
  MongoDB:                        192.168.240.2:27017, user dba, password secret, authentication database admin
  To open a shell on the node:    dblaunch exec node0

node1 (el9, 192.168.240.3): percona-server-mongodb 8.0.40-17
  To connect to MongoDB:          dblaunch exec node1 -- mongosh
  MongoDB:                        192.168.240.3:27017, user dba, password secret, authentication database admin
  To open a shell on the node:    dblaunch exec node1

Replica set rs0 (node0, node1)
  To connect to the replica set:  dblaunch exec node0 -- mongosh 'mongodb://dba:secret@192.168.240.2:27017,192.168.240.3:27017/?replicaSet=rs0&authSource=admin'
```

`dblaunch info` prints it again, and `dblaunch --json info` returns it as JSON.

The commands you will use next:

```
$ dblaunch exec node1                     # a login shell on node1
$ dblaunch exec node1 -- mysql -e 'SHOW REPLICA STATUS\G'
$ dblaunch verify                         # prove replication, backups, monitoring
$ dblaunch playbook                       # configure the namespace again
```

Inside a node, root runs the database client without a password: `mysql`, `psql`, `mongosh`, `clickhouse-client`, `valkey-cli`. `exec` runs commands in a login shell, so `psql`, `pbm status` and `patronictl list` work as in an interactive shell. It returns the command's exit code.

`playbook` helps after you break something on purpose: it starts what is stopped and configures what is missing, without recreating containers, then runs `verify`.

## Managing environments

```
$ dblaunch list                 # the namespace's containers
$ dblaunch list -a              # every namespace
$ dblaunch destroy              # remove the namespace's nodes and network
```

### Namespaces

Namespaces let environments run side by side. Name one after the ticket:

```
$ dblaunch -n CS0012345 deploy ps:8.4 node1 ps:8.4,master=node0
$ dblaunch -n CS0012345 info
$ dblaunch -n CS0012345 destroy
```

`dblaunch namespace list` lists them, `dblaunch namespace create ticket123 --os node0=el9,node1=jammy` creates bare OS nodes, and `dblaunch namespace delete` destroys namespaces.

### Adding to an environment

A deploy replaces what the namespace runs. `--keep` adds or updates nodes instead:

```
$ dblaunch deploy ps:8.4 node1 ps:8.4,master=node0
$ dblaunch deploy --keep node2 ps:8.4,master=node0
```

### Images and caches

Repeat deploys are fast because installs are images, tagged by a hash of what they contain. A node image is a chain with one image per component, in the order you wrote them: `psmdb:8.0 pmm-client` is the `psmdb:8.0` image with pmm-client installed on top. A new combination builds only the components that are new to this host.

1. **Prebuilt images.** A nightly job publishes the images of common combinations (`internal/corpus/prebuilt.txt`) to `ghcr.io/zelmario/dblaunch`, for x86_64 and arm64. Before building an image, dbLaunch pulls it when it is published: a first `ps:8.4` deploy downloads one image instead of installing packages. The tags hash the exact package versions, so they match when your catalogue is the night's one: run `dblaunch update`. `DBLAUNCH_IMAGE_REGISTRY=off` turns pulling off, and another value names your own registry.
2. **Build ahead.** `dblaunch images build <deploy arguments>` builds the images a deploy needs without creating containers. Run it before a session or a demo, and the deploys during it take seconds.
3. **Clean up.** `dblaunch destroy --remove-cache` removes dbLaunch's images and download caches; `--dry-run` shows what it would remove. The images are shared by every user of the Docker host: on a shared host it also removes the unused images other users' next deploys would reuse, and they build them again.

## Injecting faults (chaos)

Reproducing a replication problem often needs a slow or broken network. `dblaunch chaos` shapes traffic between nodes and breaks nodes, without touching the database configuration:

```
$ dblaunch chaos link node0 node1 delay=100ms jitter=20ms loss=5%
$ dblaunch chaos partition node0 node2
$ dblaunch chaos measure node0 node1
$ dblaunch chaos pause node1
$ dblaunch chaos status
$ dblaunch chaos clear
```

`kill` and `start` stop and start a node's container. `dblaunch chaos ui` serves a web page to do the same with a click.

For example, to make Patroni fail over, partition the leader from the other members and watch `patronictl list` on a replica:

```
$ dblaunch chaos partition node0 node1
$ dblaunch chaos partition node0 node2
$ dblaunch exec node1 -- patronictl list
```

## Agents: JSON, plan, MCP and the skill

Agents are first-class users of dbLaunch:

1. **`--json` on every command.** Deploy events, results and errors are JSON, with the exit code in the result.
2. **`plan` before `deploy`.** It validates everything and shows what would be created.
3. **`verify` after `deploy`.** A failing check is named, and the exit code is 4.
4. **`info` for logins.** Every address, port, user and password, read from the deploy, never guessed.
5. **An MCP server.** `dblaunch mcp` serves plan, deploy, verify, info, exec, list, destroy, versions and keywords on stdio:

```
$ claude mcp add dblaunch -- dblaunch mcp
```

6. **A skill.** It teaches an agent the syntax, the defaults and the workflow:

```
$ mkdir -p ~/.claude/skills
$ curl -fsSL https://github.com/zelmario/dblaunch/releases/latest/download/dblaunch-skill.tar.gz | tar -xz -C ~/.claude/skills
```

## Getting help from the CLI

```
$ dblaunch deploy help              # the syntax and every example
$ dblaunch deploy help keywords     # every keyword
$ dblaunch deploy help pg           # options, defaults and examples of one keyword
$ dblaunch help <command>           # any command
$ dblaunch versions <keyword>       # what can be deployed
```

## Troubleshooting

### Exit codes

| Code | Meaning |
|---|---|
| 0 | Success |
| 1 | Usage or internal error |
| 2 | Docker is not usable by this user |
| 3 | Backend problem (Docker, k3d) |
| 4 | The deploy, or a `verify` check, failed |
| 5 | `docker-image` mixed with other keywords on one node |
| 6 | Unknown keyword |
| 7 | Unknown version, or no release for that OS and CPU |
| 8 | Unknown option or unsupported combination |

Unknown keywords and options come with a "did you mean" suggestion.

### Check the host first

`dblaunch doctor` checks what deploys depend on before one fails half way: Docker access, free disk where Docker keeps images, the inotify limits k3d needs, the nfsd module, access to the vendor repositories and registries, the age of the version catalogue, and whether a newer dblaunch exists. Each problem comes with the command that fixes it:

```
$ dblaunch doctor
ok    Docker                Ubuntu 24.04.3 LTS 29.9.1, cgroup v2 (systemd driver), 20 CPUs, 31 GB memory
warn  Disk                  23 GB free in /var/lib/docker
                            fix: a new combination needs up to 3 GB and a k3d cluster several GB: dblaunch destroy --remove-cache --dry-run shows what dbLaunch can free
ok    Catalogue             generated 2026-12-21, 0 days ago
Output omitted
```

### Common problems

1. **"permission denied" on the Docker socket (exit 2).** Add your user to the `docker` group and log in again.
2. **A version is missing (exit 7).** Run `dblaunch update`, then `dblaunch versions <keyword> --os <os>`. The vendor may not build that release for your node's OS.
3. **A deploy failed (exit 4).** The failing step prints its output. Run it again with `--verbose` to see every step. `dblaunch exec nodeN` lets you look at the node, and `journalctl -u <service>` shows the service log.
4. **The first deploy of a combination is slow.** It builds an image: package downloads dominate. Later deploys reuse it. The status line shows what is running.
5. **You cannot reach a node address from the host.** On Docker Desktop (macOS, Windows, WSL), node addresses work between nodes but not from the host. Use `dblaunch exec`, or publish a port with `expose=` (`port=` for PMM). The deploy summary says when this applies.
6. **k3d nodes fail with "too many open files".** Every k3s node and pod runs as root on the host, and they share root's inotify instances. With the common default of 128, k3s 1.35 agents exit at start with `failed to create image import watcher: too many open files`. A k3d deploy raises the limits to 512 instances and 524288 watches through a privileged container, and never lowers them. Rootless Docker cannot, so raise them by hand: `sudo sysctl fs.inotify.max_user_instances=1024 fs.inotify.max_user_watches=524288`. `dblaunch doctor` says when they are low.
7. **k3d deploys fail to pull images.** Large images over a slow link time out. `k3d:registry-cache=URL` points k3d at a registry mirror.

## Where to go next

- `README.md`: install, how dbLaunch works, and timings.
- `docs/CONTRACT.md`: what dbLaunch keeps from anydbver and what each deploy must deliver.
- `docs/BENCHMARKS.md`: dbLaunch against anydbver on the same machine.
- `docs/CATALOG.md`: how the version catalogue is built.

Found a topology that does not work, or a ticket you could not reproduce? Open an issue at [github.com/zelmario/dblaunch](https://github.com/zelmario/dblaunch/issues), with the command line and the output.
