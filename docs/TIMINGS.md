<p align="center"><img src="images/logo.png" alt="dbLaunch" width="320"></p>

# Deploy timings

Every deploy path is measured here. "Warm" means the node images already exist, which is the normal case after the first deploy of a combination. "Cold" builds the node image from the cached OS base image. Each deploy destroys the namespace's previous environment first, and ends only after `verify`-level checks pass (for replication, a database created on the source appears on the replica).

anydbver comparisons are measured at the end of Phase 2, side by side on the same machine (decision D11).

## Test box

Ubuntu 24.04, kernel 6.8, 20 cores, 31 GB RAM, Docker 29.9.1, cgroup v2.

## dbLaunch against anydbver (2026-12-19)

Both tools ran on the test box with `tools/baseline/compare.sh`: anydbver v0.1.58 (the release binary, freshly installed) and dbLaunch at `206c145`. Each topology was deployed twice per tool. Before the run, `dblaunch destroy --remove-cache` removed every dbLaunch image, so the first cold deploy of each tool also paid for its shared base images.

| Topology | anydbver cold | anydbver warm | dbLaunch cold | dbLaunch warm |
|---|---|---|---|---|
| `ps:8.4 node1 ps:8.4,master=node0 node2 ps:8.4,master=node0` | 123.7 s | 134.4 s | 179.2 s | 9.5 s |
| `pxc:8.0 node1 pxc:8.0,master=node0,galera node2 pxc:8.0,master=node0,galera` | 449.9 s | 331.4 s | 172.7 s | 14.5 s |
| `pg:17 node1 pg:17,master=node0` | 84.1 s | 92.1 s | 34.1 s | 3.1 s |
| `psmdb:8.0,replica-set=rs0` with two members, `master=node0` | 81.0 s | 94.2 s | 73.1 s | 7.0 s |
| `ppg:17 patroni` with two replicas, `patroni:master=node0` | failed | 109.4 s | 63.3 s | 8.7 s |

1. **Warm deploys are 10 to 30 times faster.** anydbver runs Ansible and installs packages on every deploy, so its second run is no faster than its first. dbLaunch reuses the node images it built, and only the configure steps run.
2. **Cold deploys are faster except for the first one.** dbLaunch's first deploy (PS 8.4, 179.2 s) built the EL base image as well. anydbver pulls a prebuilt image instead.
3. **anydbver's cold Patroni deploy failed.** Its log was overwritten by the warm run, so the cause is not recorded. The script now keeps one log per run.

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

## Corpus run after the speedups (2026-12-19, 07:00 UTC)

The same corpus, now 35 entries, at commit `2ea9c48`, with every image built by a warm-up run first. "Before" is the warm run of the next section, at commit `9c82583`. All 35 entries passed.

| Name | Deploy before | Deploy now | Verify now | Result |
|---|---|---|---|---|
| ps-async | 14.3 s | 5.5 s | 0.6 s | 10 checks passed |
| ps-fast | 12.6 s | 4.8 s | 0.3 s | 4 checks passed |
| mysql-fast | 11.7 s | 4.7 s | 0.4 s | 4 checks passed |
| pxc80 | 73.0 s | 16.8 s | 0.9 s | 9 checks passed |
| pxc57-el7 | 136.3 s | 31.0 s | 0.5 s | 10 checks passed |
| pxc-haproxy | 76.8 s | 18.0 s | 0.9 s | 15 checks passed |
| mariadb-async | 12.6 s | 4.2 s | 0.4 s | 5 checks passed |
| mariadb-galera | failed | 18.2 s | 0.6 s | 9 checks passed |
| gr-router | 47.7 s | 26.0 s | 4.0 s | 13 checks passed |
| ps-tools | 25.7 s | 18.6 s | 8.8 s | 18 checks passed |
| pg-streaming | 13.5 s | 6.0 s | 0.5 s | 11 checks passed |
| pg-repmgr | 21.7 s | 10.7 s | 0.5 s | 9 checks passed |
| patroni-proxies | 43.3 s | 9.7 s | 8.4 s | 17 checks passed |
| pgbackrest-minio | 5.5 s | 3.6 s | 7.4 s | 4 checks passed |
| pgbackrest-nfs | 4.2 s | 2.8 s | 1.8 s | 6 checks passed |
| haproxy-pg | 7.2 s | 4.5 s | 0.9 s | 7 checks passed |
| barman-rsync | 6.9 s | 4.0 s | 7.3 s | 4 checks passed |
| barman-streaming | 5.0 s | 3.0 s | 34.9 s | 4 checks passed |
| psmdb-rs-pbm | 13.1 s | 13.5 s | 8.2 s | 12 checks passed |
| psmdb-sharded-pbm | 31.6 s | 29.7 s | 20.1 s | 39 checks passed |
| mongo-fast | 9.7 s | 8.6 s | 1.1 s | 6 checks passed |
| ldap-psmdb | 6.1 s | 4.9 s | 0.8 s | 6 checks passed |
| kerberos-pg | not in that run | 19.6 s | 2.4 s | 12 checks passed |
| kerberos-psmdb | 25.3 s | 23.6 s | 1.5 s | 10 checks passed |
| pmm3 | 21.9 s | 19.4 s | 1.0 s | 11 checks passed |
| valkey-sentinel | 4.6 s | 3.1 s | 0.4 s | 6 checks passed |
| clickhouse-shards | 12.2 s | 11.8 s | 3.4 s | 10 checks passed |
| coroot-psmdb | not in that run | 129.6 s | 29.4 s | 9 checks passed |
| mongot | not in that run | 10.9 s | 27.9 s | 13 checks passed |
| pmm-client-image | not in that run | 25.1 s | 0.2 s | 3 checks passed |
| os-el9 | not in that run | 12.4 s | 3.6 s | 17 checks passed |
| os-el10 | not in that run | 14.5 s | 3.3 s | 17 checks passed |
| os-jammy | not in that run | 17.4 s | 3.2 s | 17 checks passed |
| os-noble | not in that run | 18.6 s | 3.4 s | 17 checks passed |
| os-bookworm | not in that run | 17.0 s | 3.9 s | 17 checks passed |

What changed the numbers:

1. **PXC 8.0 and MariaDB Galera bake a Galera state into the image.** Joiners take IST instead of a full SST, in parallel. pxc80 went from 73.0 s to 16.8 s, pxc-haproxy from 76.8 s to 18.0 s.
2. **Patroni replicas get their slot before they start** (see the next section). patroni-proxies went from 43.3 s to 9.7 s.
3. **PXC 5.7 joiners use IST** through a shared `grastate.dat`. pxc57-el7 went from 136.3 s to 31.0 s; part of that run was an el7 image rebuild.
4. **Backup checks wait less.** The pgBackRest check backs up with 4 processes (18.4 s to 7.0 s on a 22.7 MB cluster with 970 files).

Entries that no change touched (ps-fast, mysql-fast, mariadb-async) are also faster: the first run shared the box with image builds of other work, so compare those rows with care. barman-streaming verify stays near 30 s: barman archives a streamed segment about 10 s after `pg_receivewal` closes it, and `pg_basebackup` fsyncs 970 files on a busy disk. coroot-psmdb deploys in about 2 minutes because Coroot needs that long to list a new application.

A last run at commit `fdb4b6d`, after the playbook guards and the Samba image change, passed all 35 entries again. The Kerberos entries are faster with the domain provisioned in the image: kerberos-psmdb 12.1 s (was 23.6 s) and kerberos-pg 11.0 s (was 19.6 s). The other rows stay within a second or two of the table above.

Kubernetes entries, one run each on the same box, including cluster creation and image pulls:

| Name | Deploy | Verify | Result |
|---|---|---|---|
| k8s-pg | 223.2 s | 1.8 s | 3 checks passed |
| k8s-pg-standby | 271.1 s | 92.8 s | 7 checks passed |
| k8s-operators | 199.2 s | 79.1 s | 8 checks passed |

## Corpus run, warm images (2026-12-19)

`tools/corpus/run.sh` deploys each entry of the corpus (then `tools/corpus/corpus.txt`, now `internal/corpus/corpus.txt`), runs `verify`, then destroys it. This run used the binary at commit `9c82583` on the test box, with every image already built. Verify time includes the proofs that take real work: backups to MinIO, NFS or barman, sysbench runs, PBM backups.

| Name | Deploy | Verify | Result |
|---|---|---|---|
| ps-async | 14.3 s | 1.9 s | 10 checks passed |
| ps-fast | 12.6 s | 1.9 s | 4 checks passed |
| mysql-fast | 11.7 s | 2.1 s | 4 checks passed |
| pxc80 | 73.0 s | 1.0 s | 9 checks passed |
| pxc57-el7 | 136.3 s | 1.8 s | 10 checks passed |
| pxc-haproxy | 76.8 s | 2.0 s | 15 checks passed |
| mariadb-async | 12.6 s | 1.1 s | 5 checks passed |
| mariadb-galera | failed | | a joiner timed out opening the group channel, fixed in the next commit |
| gr-router | 47.7 s | 5.8 s | 13 checks passed |
| ps-tools | 25.7 s | 12.6 s | 18 checks passed |
| pg-streaming | 13.5 s | 1.9 s | 11 checks passed |
| pg-repmgr | 21.7 s | 1.1 s | 9 checks passed |
| patroni-proxies | 43.3 s | 27.1 s | 17 checks passed |
| pgbackrest-minio | 5.5 s | 26.1 s | 4 checks passed |
| pgbackrest-nfs | 4.2 s | 4.1 s | 6 checks passed |
| haproxy-pg | 7.2 s | 0.8 s | 7 checks passed |
| barman-rsync | 6.9 s | 11.9 s | 4 checks passed |
| barman-streaming | 5.0 s | 34.1 s | 4 checks passed |
| psmdb-rs-pbm | 13.1 s | 9.3 s | 12 checks passed |
| psmdb-sharded-pbm | 31.6 s | 23.4 s | 39 checks passed |
| mongo-fast | 9.7 s | 1.3 s | 6 checks passed |
| ldap-psmdb | 6.1 s | 1.6 s | 6 checks passed |
| kerberos-psmdb | 25.3 s | 1.9 s | 10 checks passed |
| pmm3 | 21.9 s | 1.8 s | 11 checks passed |
| valkey-sentinel | 4.6 s | 0.5 s | 6 checks passed |
| clickhouse-shards | 12.2 s | 3.7 s | 10 checks passed |

Two speedups landed after this run:

1. **Patroni replicas start in 4 s instead of 25 s.** A replica waited up to `loop_wait` (10 s) for the leader to create its slot, and both `pg_basebackup` and recovery fsynced the whole data directory. dbLaunch now creates the member's slot on the leader first, which Patroni adopts. A three-node ppg 17 cluster went from 34.9 s to 12.5 s.
2. **PXC 5.7 joiners use IST.** Every member starts from the data directory in the image, so a shared Galera state at seqno 0 lets joiners skip the full SST. A 3-node PXC 5.7 deploy with an async replica went from 52.3 s to 43.0 s. PXC 8.0 also keeps the wsrep position in InnoDB, so it still uses SST, one joiner at a time.
