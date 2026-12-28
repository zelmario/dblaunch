<p align="center"><img src="docs/images/header.jpg" alt="dbLaunch: instant test database environments" width="100%"></p>

# dbLaunch

[![CI](https://github.com/zelmario/dblaunch/actions/workflows/ci.yml/badge.svg)](https://github.com/zelmario/dblaunch/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/zelmario/dblaunch?sort=semver)](https://github.com/zelmario/dblaunch/releases/latest)
[![Version catalogue](https://github.com/zelmario/dblaunch/actions/workflows/catalog.yml/badge.svg)](https://github.com/zelmario/dblaunch/actions/workflows/catalog.yml)

Reproducing a support ticket usually means building the customer's topology first: a PXC cluster behind HAProxy, a sharded PSMDB cluster with PBM writing to MinIO, a Patroni cluster with pgBackRest. Doing that by hand takes an hour. Doing it with [anydbver](https://github.com/zelmario/anydbver) takes minutes per node, because every deploy runs Ansible and installs packages again.

dbLaunch builds the same environments in seconds. It speaks anydbver's command syntax, so the commands you already know work unchanged:

```
$ dblaunch deploy ps:8.4 node1 ps:8.4,master=node0 node2 ps:8.4,master=node0
$ dblaunch verify
All 10 checks passed.
```

## How it works

1. **Real OS nodes by default.** Each node is a container with systemd, and packages come from the vendor repositories at the exact version you ask for. Package installs are cached as image layers, so a repeat deploy only starts containers and configures them. The images of common combinations are prebuilt every night on ghcr.io, so even a first deploy of them downloads an image instead of installing packages.
2. **Vendor images with `--fast`.** `--fast`, or `docker-image` on a node, runs the official or vendor image instead, without systemd.
3. **Windows nodes with `os:win2022`.** A Windows Server 2022 virtual machine (KVM, through [dockur/windows](https://github.com/dockur/windows)) with PostgreSQL from the EDB installer. The first deploy installs Windows once, about 13 minutes; then two replicating nodes take 65 s. You get PowerShell with `dblaunch exec`, and Remote Desktop.
4. **A step graph, not a playbook.** Every node configures in parallel. A step waits only for what it needs, for example a replica for its source.
5. **Proof with `verify`.** Each component ships checks that do real work: a row written on the primary is read on every replica, a backup lands in MinIO, PMM lists the service.

Warm timings on a 20-core test box, from `docs/TIMINGS.md`:

| Deploy | Deploy | Checks |
|---|---|---|
| Percona Server 8.4, source and two replicas | 5.5 s | 10 |
| PXC 8.0, three nodes | 16.8 s | 9 |
| ppg 17 Patroni with pgBackRest, HAProxy and PgBouncer, five nodes | 9.7 s | 17 |
| PSMDB sharded cluster with PBM, 10 nodes | 29.7 s | 39, with a backup |
| PMM 3 with PS, PG and PSMDB clients | 19.4 s | 11 |

Against anydbver v0.1.58 on the same box, a second deploy of the same topology is 8 to 30 times faster. A 16-node sharded PSMDB cluster with PBM and PMM takes 329 s with anydbver and 34 s with dbLaunch. The method, the full table and what failed are in `docs/BENCHMARKS.md`.

## Install

dbLaunch needs Docker, and your user must be able to run `docker` without sudo. One command installs the latest release in `~/.local/bin`:

```
$ curl -fsSL https://raw.githubusercontent.com/zelmario/dblaunch/main/install.sh | sh
$ dblaunch versions ps
```

`dblaunch doctor` then checks the host: Docker access, free disk, kernel settings, network and catalogue. The script picks the build for your OS and CPU and checks its SHA-256. Releases ship builds for Linux and macOS on x86_64 and arm64, and Windows zips, which are not tested yet. To install by hand, download `dblaunch_<OS>_<arch>.tar.gz` from the [releases page](https://github.com/zelmario/dblaunch/releases/latest) and put `dblaunch` in your `PATH`.

To build from source, with Go 1.22 or newer:

```
$ go build -o dblaunch ./cmd/dblaunch
```

## New database versions

dbLaunch knows which versions exist from a version catalogue, read from the vendor repositories (Percona, PGDG, MariaDB, MongoDB, ClickHouse, GitHub releases). A GitHub Action regenerates it every night. Each binary carries the catalogue of the day it was built, and `dblaunch update` downloads the newest one:

```
$ dblaunch update
Version catalogue updated: 18 products, 23667 releases, generated 2026-12-21 03:21 UTC.
```

A new patch release, such as PSMDB 8.0.17 next to 8.0.16, reaches you with `dblaunch update`, no new binary needed. A new series, a new keyword or a fix needs a new dbLaunch release. `dblaunch update` also installs it: it downloads the release for your OS and CPU, checks its SHA-256 against `checksums.txt`, runs the new binary once and only then replaces the old one. `dblaunch update --catalog-only` leaves the binary alone. When the binary sits in a directory you cannot write, such as `/usr/local/bin`, it says so and keeps the old one.

## Commands

The commands are anydbver's. A few examples:

```
$ dblaunch deploy pxc:8.0,clustercheck node1 pxc:8.0,master=node0,galera,clustercheck node2 pxc:8.0,master=node0,galera,clustercheck node3 haproxy-galera:node0,node1,node2
$ dblaunch -n ticket123 deploy minio:docker-image node1 psmdb:8.0,replica-set=rs0 pbm:s3=node0/backup
$ dblaunch deploy --fast pg node1 pg:master=node0
$ dblaunch exec node1
$ dblaunch destroy
```

While a deploy runs, a status line shows the steps still running and for how long, so a first image build that downloads hundreds of MB never looks like a hang. When it finishes, deploy prints a summary of every node: its address, and each service's port, user, password and client command. `dblaunch info` prints it again.

`dblaunch deploy help` lists every keyword and option. `instructions.md` explains the syntax, every option and examples by scenario. `dblaunch plan <deploy arguments>` shows what a deploy would create without creating anything.

When you break a node on purpose while you reproduce a problem, `dblaunch playbook` configures the namespace again without recreating containers. It starts what is stopped and leaves running members alone, then runs `verify`:

```
$ dblaunch exec node1 -- systemctl stop mysql
$ dblaunch playbook
```

## For agents

Agents are first-class users:

- `--json` on every command prints machine-readable output and structured errors.
- `dblaunch plan` validates a deploy and shows what it would create, without creating anything.
- `dblaunch info` gives every address, port, user and password of the environment.
- `dblaunch verify` proves the environment works, with the failing check named and exit code 4.
- `dblaunch mcp` serves the Model Context Protocol on stdio, with the tools plan, deploy, verify, info, exec, list, destroy, versions and keywords.

To use it from [Claude Code](https://claude.com/claude-code), add the MCP server, the skill, or both:

```
$ claude mcp add dblaunch -- dblaunch mcp
$ mkdir -p ~/.claude/skills
$ curl -fsSL https://github.com/zelmario/dblaunch/releases/latest/download/dblaunch-skill.tar.gz | tar -xz -C ~/.claude/skills
```

The skill (`skill/dblaunch/SKILL.md`) tells the agent the syntax, the defaults, the plan-deploy-verify workflow and the exit codes.

## Tests

`go test ./...` runs the unit tests. `dblaunch test` runs the built-in deploy tests in `internal/corpus/corpus.txt`: each entry is deployed, verified and destroyed, with one line per test:

```
$ dblaunch -n corpus test list
$ dblaunch -n corpus test pxc
$ dblaunch -n corpus test all --skip-os el7
```

`tools/corpus/run.sh` runs the same entries and prints a Markdown timing table for `docs/TIMINGS.md`.

## Documentation

- `docs/WINDOWS.md`: Windows Server nodes with PostgreSQL: how they work, how to get in, and how to troubleshoot PostgreSQL on Windows.
- `docs/TODO.md`: work decided but not done yet.
- `docs/CATALOG.md`: how the version catalogue is built from the vendor repositories, and how to regenerate it.
- `docs/CONTRACT.md`: what dbLaunch keeps from anydbver (syntax, meaning, exit codes) and what each deploy must deliver.
- `docs/TIMINGS.md`: measured deploy times.
- `docs/BENCHMARKS.md`: dbLaunch against anydbver on the same machine, with the method and the failures.
- `docs/ANYDBVER_ISSUES.md`: anydbver bugs that dbLaunch does not carry over, written for the anydbver maintainers.
- `docs/ANALYSIS.md`: the design and the decisions behind it.

## Releasing

Tag a version and push the tag:

```
$ git tag v0.1.0
$ git push origin v0.1.0
```

`.github/workflows/release.yml` embeds the newest published catalogue, runs the tests and runs [GoReleaser](https://goreleaser.com), which publishes the archives, `checksums.txt`, `install.sh` and the skill. The nightly catalogue lives in the release tagged `catalog`, which never becomes the latest release.

Bug reports and contributions are welcome: open an issue or a pull request at [github.com/zelmario/dblaunch](https://github.com/zelmario/dblaunch).

## License

dbLaunch is licensed under the [Apache License 2.0](LICENSE).
