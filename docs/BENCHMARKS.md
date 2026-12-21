<p align="center"><img src="images/logo.png" alt="dbLaunch" width="320"></p>

# dbLaunch against anydbver: deploy times

Reproducing a support ticket starts with building the customer's topology. With anydbver, a sharded MongoDB cluster with PBM and PMM takes five and a half minutes, every time. With dbLaunch the same cluster takes 34 seconds once its images exist, and `verify` proves that it works.

This page records how both tools were measured on the same machine, the numbers, and what failed. The raw results are in `tools/baseline/results/2026-12-19.tsv`.

## How the numbers were taken

- **Machine.** The test box: 20 CPUs, 31 GB of RAM, Ubuntu 24.04.3, kernel 6.8, Docker 29.9.1. Nothing else ran on it during the measurement, apart from idle containers that belong to someone else.
- **Versions.** anydbver v0.1.58, the release binary. dbLaunch at commit `5a18ab4` (2026-12-19).
- **Method.** `tools/baseline/bench.sh` deploys each topology of `tools/baseline/bench.txt` twice with each tool, from a destroyed namespace each time, and times the `deploy` command from start to exit. After its second deploy, dbLaunch also runs `verify`. anydbver has no equivalent.
- **First and second deploy.** Both tools had deployed other topologies before, so the first deploy is not a cold start for either. It does include, for dbLaunch, building the node images this topology needs (PBM, pmm-client, HAProxy...). The second deploy is what a user sees from then on.
- **Same syntax.** Every topology is written in anydbver's syntax and passed unchanged to both tools.

## Results

| Topology | anydbver 1st | anydbver 2nd | dbLaunch 1st | dbLaunch 2nd | Speedup (2nd) | dbLaunch verify |
|---|---|---|---|---|---|---|
| Sharded PSMDB 8.0: 3 shards x 3, config replica set, 2 mongos, PBM to MinIO, PMM on 14 nodes (16 nodes) | 351.4 s | 329.3 s | 175.9 s | 34.2 s | 10x | 70 checks passed (25.6 s) |
| PSMDB 8.0 replica set with PBM to MinIO | 97.2 s | 96.4 s | 76.7 s | 11.4 s | 8x | 13 checks passed (9.0 s) |
| PXC 8.0, 3 nodes, HAProxy, PMM | 290.0 s | failed | 275.7 s | 27.8 s | 10x (on the 1st) | 19 checks passed (1.2 s) |
| PS 8.4 Group Replication, 3 nodes, PMM | 393.7 s | 447.8 s | 214.6 s | 18.6 s | 24x | 15 checks passed (0.6 s) |
| PS 8.4 source and 2 replicas, XtraBackup, sysbench, ProxySQL, Orchestrator | failed | failed | 96.0 s | 13.7 s | n/a | 18 checks passed (8.6 s) |
| Patroni with PPG 17, pgBackRest, HAProxy, pgBouncer (5 nodes) | 137.4 s | 128.3 s | 65.9 s | 8.0 s | 16x | 17 checks passed (8.0 s) |
| PG 17 with repmgr, 3 nodes | 136.7 s | 127.2 s | 34.8 s | 6.7 s | 19x | 9 checks passed (0.4 s) |
| MariaDB 11.4 Galera, 3 nodes | 134.0 s | 155.0 s | 69.3 s | 15.2 s | 10x | 9 checks passed (0.6 s) |
| PG 17 with pgBackRest to MinIO | 71.4 s | 72.6 s | 39.2 s | 2.4 s | 30x | 4 checks passed (6.5 s) |

An earlier run with five simpler topologies, including a cold start of both tools, is in `docs/TIMINGS.md`.

## Why the second deploy is so different

anydbver runs Ansible on every deploy. Each node installs its packages from the vendor repositories again and runs every role, so the second deploy costs what the first one did, and sometimes more.

dbLaunch builds one image per node type, with the packages installed and the data directory initialized, and keeps it. A second deploy only starts containers and runs the configuration that depends on the topology: replication, group membership, backups, registration with PMM. That is why the sharded cluster drops from 176 s to 34 s, while anydbver stays at 330 s.

## What failed

anydbver failed 3 of its 18 deploys. dbLaunch failed none, and `verify` passed every time.

1. **sysbench hangs.** Both deploys of the PS topology with `sysbench:oltprw` stopped in the task `benchmarks : install db packages` for 28 minutes, until anydbver's command timeout. Reported as issue 3.22 in `docs/ANYDBVER_ISSUES.md`.
2. **PMM registration race.** One deploy of the PXC topology failed because `pmm-admin add mysql` ran before pmm-agent was set up: "pmm-agent is running, but not set up". The same race hit a MongoDB node in a later deploy of the sharded cluster. Reported as issue 3.23.

## What a deploy proves

A deploy that exits 0 is not proof that the environment works. dbLaunch's `verify` checks each piece: replication threads and a write that reaches every replica, group members ONLINE, shards listed and a sharded write through each mongos, a PBM backup in MinIO, the services registered in PMM, proxies routing to the primary.

anydbver has no such check, so its environments were checked by hand once, on the sharded cluster. The three shards were listed through mongos and a PBM backup reached MinIO. PMM was half set up: in that deploy, one node had no MongoDB service registered because of the race above.

## Kubernetes operators

An operator deploy mostly waits for the operator: it creates the StatefulSet pods one at a time, and each must be Ready before the next starts. Both tools run the same operator, so the gap is small next to the OS nodes above.

Measured on 2026-12-21 on the same box, `k3d cert-manager k8s-minio k8s-psmdb:1.23.1,replicas=3`, images already pulled by an earlier run. The operator's default custom resource is a sharded cluster: one shard, three config servers and three mongos.

| Topology | anydbver | dbLaunch |
|---|---|---|
| PSMDB operator, 1 shard (operator default) | 294.5 s | 203.3 s |
| PSMDB operator, `shards=2` | not offered | 201.0 s |

The second shard costs nothing because the operator starts the shards' pods in parallel. In both tools, about 60% of the time is the pods starting one after another: 13 pods from 47 s to 169 s in dbLaunch.

An earlier matrix run took 1001.5 s for `shards=2`. That run pulled every image for the first time through the registry mirrors, two hours before the mirrors were moved to HTTP/1.1. In the same run, CloudNativePG timed out because its registry reset HTTP/2 streams mid-layer. The same topology with the mirrors filled takes 201 s.

## Running it again

The harness needs both tools on the same machine:

```
$ tools/baseline/bench.sh -a ~/anydbver -d /tmp/dblaunch -o bench-out
$ tools/baseline/report.sh bench-out/results.tsv
```

It writes one line per deploy to `bench-out/results.tsv` as soon as the deploy ends, and keeps one log per deploy. It only destroys its own namespaces, `bench-any` and `bench-dbl`. To time one topology, pass part of its name: `bench.sh ... pgbackrest`.

Comments and more topologies are welcome: add a line to `tools/baseline/bench.txt`.
