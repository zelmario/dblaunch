# Deploy timings

Every deploy path is measured here. "Warm" means the node images already exist, which is the normal case after the first deploy of a combination. "Cold" builds the node image from the cached OS base image. Each deploy destroys the namespace's previous environment first, and ends only after `verify`-level checks pass (for replication, a database created on the source appears on the replica).

anydbver comparisons are measured at the end of Phase 2, side by side on the same machine (decision D11).

## Test box

Ubuntu 24.04, kernel 6.8, 20 cores, 31 GB RAM, Docker 29.9.1, cgroup v2.

## Base images (L0)

| OS | Cold build | Boot to `running` |
|---|---|---|
| el7 | 36 s | 5.7 s (docker-systemctl-replacement, D15) |
| el8 | 74 s | 1.4 s |
| el9 | 29 s | 1.1 s |
| el10 | 32 s | 1.4 s |
| focal | 71 s | 0.8 s |
| jammy | 68 s | 1.5 s |
| noble | 47 s | 3.2 s |
| bookworm | 71 s | 2.3 s |
| sles15 | 197 s | 2.6 s |

## Percona Server async replication (2026-12-18)

| Deploy | Cold node image | Warm deploy |
|---|---|---|
| `ps:8.4 node1 ps:8.4,master=node0` (el8) | 87 s | 5.3 s |
| `os:el9 ps:8.0 node1 os:el9 ps:8.0,master=node0` | 89 s | 5.3 s |
| `os:jammy ps:8.0 node1 os:jammy ps:8.0,master=node0` | 103 s | 5.5 s |
| `os:el7 ps:5.7 node1 os:el7 ps:5.7,master=node0` | 46 s | 8.9 s |
| `os:el9 ps:9.7` source and two replicas | 54 s | 4.9 s |
| `ps:8.4,nogtid node1 ps:8.4,nogtid,master=node0` (position based) | | 4.7 s |

Where a warm el8 deploy spends its time: destroy the previous environment 1.0 s, create containers 0.8 s, systemd boot 0.3 to 0.5 s, start PS and set credentials 3.1 s, start replication 0.4 s, verify 0.3 s. The data directory is initialized when the image is built, so a deploy never runs `mysqld --initialize`.

## MongoDB and PostgreSQL (2026-12-18)

| Deploy | Cold node image | Warm deploy |
|---|---|---|
| `os:el9 psmdb:8.0,replica-set=rs0` and two members | | 7.7 s |
| `os:el9 psmdb:7.0,replica-set=rs0` and two members | | 7.2 s |
| `os:el9 mongodb:9.0,replica-set=rs0` and two members | 49.7 s | |
| `os:el9 pg:17 node1 os:el9 pg:17,master=node0` (streaming) | | 10.9 s |
| `pg node1 pg:master=node0,wal=logical` (logical) | | 12.0 s |

PostgreSQL replicas copy their source with `pg_basebackup --no-sync` and start with `recovery_init_sync_method = syncfs` (14+): on overlayfs one `syncfs` call replaces an `fsync` per file. That took the warm streaming deploy from 29.8 s to 10.9 s.

## Clusters, backups and failover managers (2026-12-19)

Every row passed `dblaunch verify`. Cold includes building the node images; warm reuses them.

| Deploy | Cold | Warm | Checks |
|---|---|---|---|
| `pxc:8.0` three-node Galera cluster (el8) | 407 s image, 55 s deploy | | 9 |
| `os:el9 pxc:8.4` three-node cluster | 295 s | | 9 |
| `os:el7 pxc:5.7`, async replica node1, node2 joins node1's cluster | | 52 s | 10 |
| `mariadb:11.4 node1 mariadb:11.4,master=node0` | | 15.6 s | 5 |
| `mariadb:11.4,galera` three-node cluster | | 33.5 s | 9 |
| `ppg:17 patroni` three-node cluster with etcd | 97 s | | 12 |
| `minio:docker-image node1 pg pgbackrest:s3=node0` | 93 s | | 4, includes a full backup to MinIO |
| `ppg:17 pgbackrest` (local repository) | 80 s | | 3 |
| `minio:docker-image` and a three-node PSMDB 8.0 replica set with `pbm:s3=node0/backup` | | 22 s | 13, includes a logical backup |

Galera joiners start one after another from the bootstrap node (SST), so a three-node PXC cluster costs about 15 s per joiner. Patroni's leader bootstraps with `initdb --no-sync`, and dbLaunch waits on Patroni's REST API instead of the cluster view in etcd, which only changes every `loop_wait`.

## Vendor images (`--fast`, 2026-12-19)

| Deploy | Cold | Warm |
|---|---|---|
| `ps:8.4 node1 ps:8.4,master=node0` | 96 s (pull and prepare) | 12.1 s |
| `mysql:8.4 node1 mysql:8.4,master=node0` | 75 s | 11.0 s |
| `pg node1 pg:master=node0` | 46 s | 6.0 s |
| `pg node1 pg:master=node0,wal=logical` | | 4.6 s |
| `ppg` streaming | | 23.6 s |
| `psmdb,replica-set=rs0` three members | 46 s | 11.7 s |
| `mongodb:8.0,replica-set=rs0` three members | | 6.3 s |

MySQL images run their entrypoint's initialization (about 30 s) on every start. dbLaunch runs it once per image and settings, on a data directory outside the image's volume, and commits the stopped container as `dblaunch/fast-<keyword>`. That took the warm two-node Percona Server deploy from 43 s to 12 s.
