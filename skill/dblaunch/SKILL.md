---
name: dblaunch
description: Deploy throwaway multi-node database environments with dblaunch to reproduce bugs and support tickets. Percona Server, MySQL, MariaDB, PXC, AliSQL with DuckDB, PostgreSQL and Percona PG (Patroni, pgBackRest, PgBouncer, HAProxy), PSMDB and MongoDB (replica sets, sharding, PBM), ClickHouse, Valkey, ProxySQL, Orchestrator, PMM, MinIO, LDAP, Kerberos, NFS, sysbench, Coroot, and the Percona, CloudNativePG and Crunchy operators on k3d. Use when the user wants to build, check, change or tear down such an environment, or writes dblaunch or anydbver deploy syntax (ps:8.4, master=node0, replica-set=rs0, pbm:s3=node0/backup, k3d k8s-psmdb). Not for production systems or managed services.
---

# dblaunch

dblaunch builds database environments on Docker in seconds to minutes. Each node is a container. By default it is a real OS with systemd and vendor packages at the exact version asked for. With `--fast`, or `docker-image` on a node, it runs the vendor image instead.

The command syntax is anydbver's. A command written for anydbver works with dblaunch.

## Workflow

1. **Check the plan first.** `dblaunch plan <deploy arguments>` validates everything and shows the nodes, resolved versions and the vendor images of `docker-image` and `--fast` nodes, without creating anything. Add `--json` to read it.
2. **Deploy.** `dblaunch deploy <arguments>` replaces whatever the namespace held.
3. **Prove it works.** `dblaunch verify` runs real checks (a write read on every replica, a backup in MinIO, the service listed in PMM). Exit code 4 means a check failed; its output names the check.
4. **Read the addresses and logins.** deploy ends with a summary of every node: its IP, each service's port, user, password and client command. `dblaunch info` prints it again, `dblaunch --json info` as JSON. Use it instead of guessing ports or passwords. Kubernetes operator passwords come from the cluster's secrets.
5. **Work on the nodes.** `dblaunch exec node1 -- <command>` runs a command in a login shell, so the environment dbLaunch sets up applies; `dblaunch exec node1` opens a shell. Database clients work as root without a password inside a node: `mysql`, `psql`, `mongosh`, `clickhouse-client`.
6. **Tear down.** `dblaunch destroy`.

Use a namespace per task, so environments do not replace each other: `dblaunch -n ticket123 deploy ...`, then `-n ticket123` on every later command. Never destroy a namespace you did not create.

After you break something on purpose (stop a service, kill a member), `dblaunch playbook` configures the namespace again without recreating containers, then runs `verify`.

## Syntax

```
dblaunch deploy [node0 keywords] node1 [keywords] node2 [keywords] ...
```

- Arguments before the first `nodeN` belong to `node0`.
- Each keyword is `keyword[:version][,option=value][,flag]`, for example `ps:8.4,master=node0`.
- Options that name a node wire nodes together: `master=node0`, `s3=node0/backup`, `server=node0:8443`, `mongos-cfg:cfg0/node3`.
- `os:el9`, `os:jammy`, `os:noble`, `os:bookworm` and others pick a node's OS. The default is el8. `os:win2022 pg:17` is a Windows Server node with PostgreSQL (KVM needed; the first deploy takes about 15 minutes, later ones seconds); `dblaunch exec` opens PowerShell there. Details: https://github.com/zelmario/dblaunch/blob/main/docs/WINDOWS.md
- Versions: `dblaunch versions ps` lists what can be deployed. `ps:8.4` takes the newest 8.4; `ps:8.4.3-3` pins a release.

`dblaunch deploy help` prints the examples, `dblaunch deploy help keywords` the keywords, and `dblaunch deploy help <keyword>` the options of one keyword with their defaults. Read them instead of guessing an option.

## Defaults

The users and ports are anydbver's, so support notes keep working. Every password is `secret`:

| Product | User | Password |
|---|---|---|
| MySQL family (`ps`, `mysql`, `mariadb`, `pxc`, `alisql`) | `root` | `secret` |
| PostgreSQL family (`pg`, `ppg`) | `postgres` | `secret` |
| MongoDB family (`psmdb`, `mongodb`) | `dba` | `secret` |
| PMM | `admin` | `secret` |
| ProxySQL admin (6032) | `admin` | `secret` |
| Coroot | `admin` | `secret` |
| Kerberos (`dbauser01..03`, `devuser01..03`) | | `secret` |
| MinIO | `minioadmin` | `minioadmin` |

MinIO uses the bucket `backup`. `user=` and `password=` change the database user, and replicas, proxies and tools connect with it.

## Examples

Percona Server source and two replicas:

```
dblaunch deploy ps:8.4 node1 ps:8.4,master=node0 node2 ps:8.4,master=node0
```

PSMDB replica set with PBM writing to MinIO:

```
dblaunch deploy minio node1 psmdb:8.0,replica-set=rs0 pbm:s3=node0/backup node2 psmdb:8.0,replica-set=rs0,master=node1 pbm:s3=node0/backup
```

Sharded PSMDB, one shard and a config server replica set:

```
dblaunch deploy node0 psmdb:8.0,replica-set=rs0,role=shard node1 psmdb:8.0,replica-set=rs0,role=shard,master=node0 node2 psmdb:8.0,replica-set=cfg0,role=cfg node3 psmdb:8.0 mongos-cfg:cfg0/node2 mongos-shard:rs0/node0,node1
```

Patroni with pgBackRest to MinIO:

```
dblaunch deploy node0 minio:docker-image node1 ppg:17 patroni pgbackrest:s3=node0 node2 ppg:17,master=node1 patroni:master=node1 pgbackrest:s3=node0
```

PMM 3 monitoring a MySQL replica:

```
dblaunch deploy pmm:3.7.0,docker-image,port=12443 node1 ps:8.0 pmm-client:3.7.0-7,server=node0:8443 node2 ps:8.0,master=node1 pmm-client:3.7.0-7,server=node0:8443
```

PSMDB operator on k3d, two shards:

```
dblaunch deploy k3d cert-manager k8s-minio k8s-psmdb:1.23.1,replicas=3,shards=2
```

For Kubernetes deploys, `dblaunch shell` opens a shell with `kubectl` and `helm` set up for the cluster.

These are samples. Any keyword combines with any other, on any number of nodes, with any sizes.

## When the host is the problem

Exit code 2 or 3, a disk full, k3d pods with "too many open files", a repository that does not answer: run `dblaunch doctor`. It checks Docker, disk, kernel settings, network, the catalogue and the release, and prints the command that fixes each problem.

## Exit codes

0 success, 1 usage or internal error, 2 Docker not usable by this user, 3 backend problem, 4 deploy or verify failed, 5 `docker-image` mixed with other keywords on one node, 6 unknown keyword, 7 unknown or unavailable version (also: no release for that OS), 8 unknown option or unsupported combination. `exec` returns the command's exit code.

With `--json`, errors are structured: read the code and message instead of parsing text.

## Versions

`dblaunch update` downloads the newest version catalogue, regenerated every night from the vendor repositories, and replaces the binary when a newer dblaunch release exists (`--catalog-only` skips that). Run it when a release the user names is missing from `dblaunch versions <keyword>`.

## MCP

`dblaunch mcp` serves the same operations over the Model Context Protocol (plan, deploy, verify, info, exec, list, destroy, versions, keywords).

## More

`instructions.md` in the repository has every keyword, every option and examples by scenario: https://github.com/zelmario/dblaunch/blob/main/instructions.md With Claude Code: `claude mcp add dblaunch -- dblaunch mcp`.
