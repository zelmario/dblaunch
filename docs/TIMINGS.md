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
