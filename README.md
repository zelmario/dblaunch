# dbLaunch

Reproducing a support ticket usually means building the customer's topology first: a PXC cluster behind HAProxy, a sharded PSMDB cluster with PBM writing to MinIO, a Patroni cluster with pgBackRest. Doing that by hand takes an hour. Doing it with [anydbver](https://github.com/zelmario/anydbver) takes minutes per node, because every deploy runs Ansible and installs packages again.

dbLaunch builds the same environments in seconds. It speaks anydbver's command syntax, so the commands you already know work unchanged:

```
$ dblaunch deploy ps:8.4 node1 ps:8.4,master=node0 node2 ps:8.4,master=node0
$ dblaunch verify
All 10 checks passed.
```

## How it works

1. **Real OS nodes by default.** Each node is a container with systemd, and packages come from the vendor repositories at the exact version you ask for. Package installs are cached as image layers, so a repeat deploy only starts containers and configures them.
2. **Vendor images with `--fast`.** `--fast`, or `docker-image` on a node, runs the official or vendor image instead, without systemd.
3. **A step graph, not a playbook.** Every node configures in parallel. A step waits only for what it needs, for example a replica for its source.
4. **Proof with `verify`.** Each component ships checks that do real work: a row written on the primary is read on every replica, a backup lands in MinIO, PMM lists the service.

Warm timings on a 20-core test box, from `docs/TIMINGS.md`:

| Deploy | Deploy | Checks |
|---|---|---|
| Percona Server 8.4, source and two replicas | 5.5 s | 10 |
| PXC 8.0, three nodes | 16.8 s | 9 |
| ppg 17 Patroni with pgBackRest, HAProxy and PgBouncer, five nodes | 9.7 s | 17 |
| PSMDB sharded cluster with PBM, 10 nodes | 29.7 s | 39, with a backup |
| PMM 3 with PS, PG and PSMDB clients | 19.4 s | 11 |

Against anydbver v0.1.58 on the same box, a second deploy of the same topology is 8 to 30 times faster. A 16-node sharded PSMDB cluster with PBM and PMM takes 329 s with anydbver and 34 s with dbLaunch. The method, the full table and what failed are in `docs/BENCHMARKS.md`.

## Build

dbLaunch needs Go 1.22 or newer and Docker:

```
$ go build -o dblaunch ./cmd/dblaunch
$ ./dblaunch versions ps
```

## Commands

The commands are anydbver's. A few examples:

```
$ dblaunch deploy pxc:8.0,clustercheck node1 pxc:8.0,master=node0,galera,clustercheck node2 pxc:8.0,master=node0,galera,clustercheck node3 haproxy-galera:node0,node1,node2
$ dblaunch -n ticket123 deploy minio:docker-image node1 psmdb:8.0,replica-set=rs0 pbm:s3=node0/backup
$ dblaunch --fast deploy pg node1 pg:master=node0
$ dblaunch exec node1
$ dblaunch destroy
```

`dblaunch deploy help` lists every keyword and option. `dblaunch plan <deploy arguments>` shows what a deploy would create without creating anything.

When you break a node on purpose while you reproduce a problem, `dblaunch playbook` configures the namespace again without recreating containers. It starts what is stopped and leaves running members alone, then runs `verify`:

```
$ dblaunch exec node1 -- systemctl stop mysql
$ dblaunch playbook
```

## For agents

Agents are first-class users:

- `--json` on every command prints machine-readable output and structured errors.
- `dblaunch mcp` serves the Model Context Protocol on stdio, with the tools plan, deploy, verify, exec, list, destroy, versions and keywords.

To use it from Claude Code:

```
$ claude mcp add dblaunch -- /path/to/dblaunch mcp
```

## Tests

`go test ./...` runs the unit tests. `dblaunch test` runs the built-in deploy tests in `internal/corpus/corpus.txt`: each entry is deployed, verified and destroyed, with one line per test:

```
$ dblaunch -n corpus test list
$ dblaunch -n corpus test pxc
$ dblaunch -n corpus test all --skip-os el7
```

`tools/corpus/run.sh` runs the same entries and prints a Markdown timing table for `docs/TIMINGS.md`.

## Documentation

- `docs/CONTRACT.md`: what dbLaunch keeps from anydbver (syntax, meaning, exit codes) and what each deploy must deliver.
- `docs/TIMINGS.md`: measured deploy times.
- `docs/BENCHMARKS.md`: dbLaunch against anydbver on the same machine, with the method and the failures.
- `docs/ANYDBVER_ISSUES.md`: anydbver bugs that dbLaunch does not carry over, written for the anydbver maintainers.
- `docs/ANALYSIS.md`: the design and the decisions behind it.

Bug reports and contributions are welcome.
