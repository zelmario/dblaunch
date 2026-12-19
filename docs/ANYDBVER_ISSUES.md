# anydbver issues found during the dbLaunch analysis

This report is for the anydbver maintainers. It lists the bugs, silent failures and doc mismatches found while analysing anydbver v0.1.58 (commit `4ed34c7`) for dbLaunch. dbLaunch fixes every item below instead of reproducing it, so each item is also a documented deviation in `docs/CONTRACT.md`.

Each item gives the location, how to trigger it, the impact and a proposed fix. Paths are relative to the anydbver repository. Items marked **(code reading)** were found by reading the code and were not executed, because Phase 0 ran no deploys. The detailed notes behind each item are in `docs/analysis/`.

Severity:

- **S1**: the deploy fails or hangs, or a documented command cannot work.
- **S2**: the deploy reports success but the environment is wrong or half configured.
- **S3**: wrong output, wrong exit code, poor validation or a doc mismatch.

## 1. CLI, DSL and validation

| # | Sev | Issue | Where | Trigger | Proposed fix |
|---|---|---|---|---|---|
| 1.1 | S1 | Unpinned keywords resolve to the newest lts/ga series without checking the node OS. `pg` resolves to 19, el8 (the default OS) has no PostgreSQL 19 row, and version validation skips unpinned versions, so the deploy fails inside the role with an empty `package_info`. Tests 23, 34, 43, 44 and 47 are affected as written. | `cmd/anydbver/anydbver.go:1057-1099`, `2001-2003` | `anydbver deploy pg` | Pick the newest lts/ga series that has a row for the node OS and arch, and validate unpinned versions too. |
| 1.2 | S2 | Comma-form tokens lose their options when a version is pinned for the node OS. `pg,master=node0` becomes `pg,master=node0:18`, so the replica silently becomes a primary. | `cmd/anydbver/versions.go:739-863` | `anydbver deploy pg node1 pg,master=node0` on el7/el8 | Insert the version after the keyword (`pg:18,master=node0`), not at the end. |
| 1.3 | S2 | `destroy <ns>` ignores its argument and destroys the `-n` namespace, or the default one. | `cmd/anydbver/anydbver.go:2913-2925` | `anydbver destroy ns1` | Use the argument as the namespace, or reject positional arguments. |
| 1.4 | S2 | Mixing `docker-image` with other keywords on one node is detected after the implicit destroy and after earlier nodes were created (exit 5). | `cmd/anydbver/anydbver.go:1281-1300` | `anydbver deploy pg:docker-image pgbackrest` | Check it in validation, before the destroy. |
| 1.5 | S3 | "Did you mean" ties, the option lines of `deploy help <kw>` and container creation order (so node IPs) follow Go map iteration order. In 12 runs, `bar` got 9 different suggestions. | `anydbver.go:2099-2110`, `2351` | `anydbver deploy bar` | Sort candidates (distance, then name) and create nodes in index order. |
| 1.6 | S3 | `percona-proxysql` and `percona-orchestrator` versions are never validated. The `versions` tip suggests `proxysql:2.7.3-1.2`, which is not a deploy keyword (exit 6). | `versions.go:674-732`, `anydbver.go:1964-2056` | `anydbver versions proxysql` then copy the tip | Validate both, and print the deploy keyword in the tip. |
| 1.7 | S2 | `node01`, `node1x` and `nodes` tokens create containers whose keywords are never deployed. | `anydbver.go:2305-2423` | `anydbver deploy node01 ps` | Reject node tokens that are not `node<integer>`. |
| 1.8 | S2 | `os:` after a `docker-image` or `k3d` keyword on the same node rewrites the previous node's OS (regex `=[^=]+$`). Unknown OS names silently fall back to el8. | `anydbver.go:2321-2327`, `pkg/common/images.go:76-79` | `node1 pg:docker-image os:el9` | Parse per node, and reject unknown OS names. |
| 1.9 | S3 | `namespace create` without `--os` does nothing. `--expose` is read but never defined as a flag. | `anydbver.go:2874` | `anydbver namespace create ns1` | Default the OS to el8 and define or drop `--expose`. |
| 1.10 | S1 | `update` deletes the DB before downloading it. An HTTP error leaves an empty DB. `update percona-postgresql` inserts nothing. The help text names the `/blob/` URL. | `pkg/common/profile.go:150-156`, `pkg/version_fetch` | `anydbver update` with no network | Download to a temp file and rename on success. |
| 1.11 | S3 | `namespace list` shows other users' networks whose names end with this user's name. | `anydbver.go:150-170` | Users `bob` and `ob` on one host | Match on `-<user>-anydbver` with the separator. |
| 1.12 | S3 | Exit code 3 (`ANYDBVER_ERROR_BACKEND_PROBLEM`) is never produced. `printVersion` is dead. The `args[0] == "--"` branches in `containerExec` are unreachable. | `pkg/runtools/runner.go:19-28`, `anydbver.go:719`, `728` | | Remove, or use code 3 for backend failures. |
| 1.13 | S3 | Completion writes a world-writable `/tmp/anydbver.log` (0666) and builds SQL with `fmt.Sprintf`. | `anydbver.go:1453-1504` | Shell completion | Log to the cache dir, use query parameters. |
| 1.14 | S3 | `anydbver shell` runs the interactive command twice, the second time without a TTY, and probably exits 4 after a clean session **(code reading)**. | `pkg/common/profile.go:334-346` | `anydbver shell`, then `exit` | Return after the interactive run. |
| 1.15 | S3 | `IsDeploymentVersion` accepts `main`, but `k8s-pg:main` fails version validation. | `anydbver.go:836-860`, `1964-2056` | `anydbver deploy k3d k8s-pg:main` | Accept `main` in validation for operators. |
| 1.16 | S3 | The general-version query sorts versions as text (`0.1.9` > `0.1.58`), so the version-mismatch warning can be wrong. | `anydbver.go:901` | | Sort numerically. |
| 1.17 | S3 | The PersistentPreRun warning can leak into `__complete` output. | `anydbver.go:2839-2860` | Completion with an old DB | Skip warnings for `__complete`. |
| 1.18 | S3 | Behaviour depends on the working directory: `./.anydbver`, `./tools/k3d` and a local `roles/`, `tools/` or `playbook.yml` replace the image's copies. | `anydbver.go:1511-1577` | Run anydbver from inside a checkout | Use an explicit flag or env var for a development override. |
| 1.19 | S3 | `default` works only as an option value meaning node0. As a token it fails with exit 6, while docs use it as a node name. For docker-image keywords `master=default` is not mapped to node0. | `anydbver.go:844`, `1408-1424` | `anydbver deploy default ps` | Accept `default` as an alias of `node0` everywhere. |

## 2. Deploy engine

| # | Sev | Issue | Where | Trigger | Proposed fix |
|---|---|---|---|---|---|
| 2.1 | S2 | A failed IP lookup returns Docker's error text as the IP, and it is written into the inventory **(code reading)**. | `pkg/runtools/runner.go:250`, `anydbver.go:111-112`, `1353-1421` | Reference to a missing node, or to a higher-numbered docker-image node | Fail validation on references to undefined nodes. |
| 2.2 | S1 | Possible infinite loop: for mongos, haproxy and pgbouncer node lists, the rewrite loop runs until the line stops changing, and Docker's error text contains `nodeN` again **(code reading)**. | `anydbver.go:1345-1426` | `pgbouncer:node7` with no node7 | Same as 2.1, plus a bounded loop. |
| 2.3 | S2 | A `docker run` that hits the 300 s timeout is not fatal. The deploy continues without that node. | `pkg/runtools/runner.go:96-99` | Slow image pull | Fail the deploy and name the node. |
| 2.4 | S3 | `full_output` is appended from two goroutines without a lock (data race). | `pkg/runtools/runner.go:149` | Any command with stdout and stderr | Guard it with a mutex. |
| 2.5 | S3 | The failure summary prints every RECAP line, because `failed=` also matches `failed=0`. | `anydbver.go:1626` | Any failed playbook | Match `failed=[1-9]`. |
| 2.6 | S1 | Debian-family base images have no `yq`: the Dockerfile tries to fetch it, but `curl` is missing at build time. Any role that calls `yq` there fails. | `images-build/{focal,jammy,noble,bookworm}/Dockerfile` | MongoDB-style yq merges on Debian | Install curl first, or copy yq from a build stage. |
| 2.7 | S3 | The `0.1.23` node base images were overwritten in place at least twice, and the Dockerfiles no longer reproduce them (floating bases, `latest` yq). | `pkg/common/images.go:10-11`, `images-build/**` | | Version the base images per change and pin by digest. |
| 2.8 | S3 | Every deploy downloads the k3d installer on a host without k3d, because destroy looks for k3d first. | `anydbver.go:449`, `profile.go:207-228` | Any deploy on a host without k3d | Only look for k3d when a k3d cluster exists on the network. |
| 2.9 | S3 | A cache-image node carries `anydbver.cache=1` and a regenerated machine-id, a fresh node does not. Node state differs by cache hit. | `cmd/anydbver/cacheimage.go` | Second deploy of the same product | Same labels and machine-id handling on both paths. |
| 2.10 | S2 | One MongoDB keyfile (`secret/cluster1-keyfile`) is shared by every replica set on the host, forever, unless `cluster=` differs. | `pkg/unmodified_docker/percona-server-mongodb.go:18-82` | Two namespaces with replica sets | Generate keyfiles per namespace. |
| 2.11 | S3 | The PXC SSL tarball is written to the host-shared `secret/<cluster>-ssl.tar.gz`, so a later cluster with the same name can reuse a stale copy. | `tools/galera_join:58-80` | Two PXC clusters named `cluster1` | Key it by namespace, or remove it after the join. |
| 2.12 | S3 | A node with only `os:` still runs the whole common preamble (about 60 s) for no software. | `playbook.yml:283-364` | `anydbver deploy node1 os:el9` | Skip the preamble when the node has no keywords. |
| 2.14 | S1 | The el7 base image (`zelmar/centos:7-sshd-systemd-0.1.23`) does not boot on a cgroup v2 host: CentOS 7's systemd 219 has no unified-hierarchy support, PID 1 hangs and `systemctl` fails with `Failed to get D-Bus connection`. Every el7 deploy (tests 1, 3 and 27) fails on current Ubuntu, Fedora, Debian and Docker Desktop hosts. Checked on Ubuntu 24.04 (kernel 6.8, Docker 29.9.1). | `pkg/common/images.go:19`, `images-build/centos7` | `anydbver deploy os:el7 pg:12.17` | Document that el7 needs a cgroup v1 host, or run el7 without systemd as PID 1. |
| 2.15 | S1 | **(code reading)** On Ubuntu 24.04+ hosts, key logins to service accounts of EL nodes fail. EL ships `/etc/shadow` with mode 0000, and the host AppArmor profile `unix-chkpwd` also attaches to `unix_chkpwd` inside containers and denies `CAP_DAC_OVERRIDE`. sshd logs `Access denied for user postgres by PAM account configuration`, so barman rsync never receives WAL. Seen in dbLaunch on an el9 node with OpenSSH 9.9, not run with anydbver. | EL node images, `tools/setup_barman.sh` | `os:el9 pg:16 node1 os:el9 barman:source=node0,method=rsync` on an Ubuntu 24.04 host | `chmod 0400 /etc/shadow /etc/gshadow` in the EL images. |
| 2.13 | S2 | Cross-node names (`haproxy-galera`, repmgr and barman `conninfo`) resolve only because Docker 29 adds the container hostname to the network DNS names. anydbver never sets a network alias. | `anydbver.go:617-651` | Older Docker, or Podman | Add `--network-alias <node>` on `docker run`. |

## 3. MySQL family

| # | Sev | Issue | Where | Trigger | Proposed fix |
|---|---|---|---|---|---|
| 3.1 | S2 | `mydb` picks its version row from `percona_server_version`. | `roles/mysql/vars/main.yml:18` | `anydbver deploy mydb` | Query the `mydb` table. |
| 3.2 | S2 | `mydb` gets no password, no opts file and no replication, so root keeps the package's random password and most `mydb` options do nothing. | `roles/mysql/tasks/setup.yaml:3-10`, `38`, `126` | `anydbver deploy mydb node1 mydb,master=node0` | Include `mydb` in those tasks. |
| 3.3 | S2 | `kerberos-server=` on `percona-server` does nothing: no MySQL role reads `extra_kerberos_samba_ip`. | `roles/mysql` | `ps:8.0,kerberos-server=node0` | Implement it or reject the option. |
| 3.4 | S2 | `start-db=0` is ignored by the mysql role. | `roles/mysql/tasks/setup.yaml:91-96` | `ps,start-db=0` | Honour it. |
| 3.5 | S2 | The `nogtid` clone check rejects 5.7, 8.0.0-8.0.17 and 8.4.0-8.4.17, so those replicas end unconfigured with no error. `nogtid` never writes `/root/replication.configured`. | `tools/setup_mysql_replication.sh:39-60`, `51-57` | `ps:8.4.10,nogtid node1 ps:8.4.10,nogtid,master=node0` | Fix the version comparison, fail loudly when clone is unavailable. |
| 3.6 | S2 | `soft` has no value for PS 8.4/9.7 and PXC 9.7, so PXC 9.7 async replication takes the non-PXC branch. | `playbook.yml:195-220` | `pxc:9.7 node1 pxc:9.7,master=node0` | Add the missing entries. |
| 3.7 | S2 | Async GTID replication and ProxySQL setup never wait for the source. The result depends on which node finishes first. | `setup_mysql_replication.sh:241-254`, `setup_proxysql_repl.sh:7-41` | Slow source node | Wait for the source with a bounded timeout. |
| 3.8 | S2 | `galera_join` gives the donor 120 s and has no lock between joiners. | `tools/galera_join:21-41` | Loaded host, 3-node PXC | Longer bounded wait, one joiner at a time. |
| 3.9 | S2 | The MariaDB Galera join is not idempotent: a rerun with `--keep` wipes and rejoins the node. | `setup_mysql_replication.sh:336-373` | `--keep` redeploy | Write the marker file. |
| 3.10 | S1 | `mariadb` with `nogtid`, `group-replication` or `mysql-router` cannot work, and is accepted. | `roles/mariadb` | `mariadb,group-replication` | Reject these options for mariadb. |
| 3.11 | S1 | `percona-orchestrator` without `master` loops forever. | `roles/mysql/tasks/setup.yaml:233` | `percona-orchestrator` alone | Require `master` in validation. |
| 3.12 | S1 | `sysbench,oltprw` on a node without a mysql client loops forever. Without `oltprw`, no `run_sysbench.sh` is written. | `roles/benchmarks/tasks/main.yml:27-37`, `tools/setup_sysbench.sh` | `node1 sysbench,mysql=node0,oltprw` | Install the client, bound the wait. |
| 3.13 | S1 | `percona-proxysql` fails on el9+ and Debian. `sysbench` fails on el9+. | `roles/mysql`, `roles/benchmarks` | `os:el9 percona-proxysql` | Add packages for those OSes, or reject in validation. |
| 3.14 | S2 | `mysql-router` on a DB node installs and initializes the server but leaves mysqld stopped. Its replication step then reports success after failing. | `roles/mysql/tasks/setup.yaml:55-59`, `91-96` | `ps:8.0,mysql-router,master=node0` | Skip the server and replication steps on router nodes. |
| 3.15 | S2 | `clustercheck` on PXC 9.7 writes no xinetd service. | `roles/mysql/tasks/setup.yaml:185` | `pxc:9.7,clustercheck` | Add the 9.7 branch. |
| 3.16 | S2 | `percona-xtrabackup` on Debian/Ubuntu installs nothing, with no error. | `roles/mysql/tasks/main.yml:177-195` | `os:jammy pxb` | Install from the Percona apt repo. |
| 3.17 | S3 | `latest` for `percona-proxysql`, `percona-orchestrator` and `sysbench` means the DB default, not the newest row. | `ansible_arguments` | `percona-proxysql:latest` | Resolve `latest` to the newest row. |
| 3.18 | S2 | The ProxySQL galera and group scripts are unreachable from a dedicated ProxySQL node. The `repl` monitor user cannot be created on 9.x. | `tools/setup_proxysql_*.sh` | `percona-proxysql,master=node0` on a GR cluster | Detect the topology from the source. |
| 3.19 | S2 | The first PXC node keeps `wsrep_node_name=pxc-cluster-node-1` and `gcomm://`. | `tools/galera_join` | Any PXC cluster | Set the node name and the full address on the first node. |
| 3.20 | S3 | `haproxy-galera` node names are not rewritten to IPs, unlike `haproxy-pg`. | `anydbver.go:1345-1426` | `haproxy-galera:node1,node2` | Rewrite like the other lists, see 2.13. |
| 3.21 | S2 | `haproxy-galera` checks backends with HTTP on port 9200 even when the PXC nodes have no `clustercheck`, so every backend is DOWN and port 3306 refuses connections. | `roles/haproxy` | `pxc:8.0 node1 pxc:8.0,master=node0,galera node2 haproxy-galera:node0,node1` | Use a TCP check when the backends do not run clustercheck. |

## 4. PostgreSQL family

| # | Sev | Issue | Where | Trigger | Proposed fix |
|---|---|---|---|---|---|
| 4.1 | S1 | pgBackRest `Create stanza` fails on el10, jammy, noble and bookworm `pg` nodes: the condition reads `package_description.yaml`, which has no key for those OSes. | `roles/postgresql/tasks/setup.yaml:298` | `os:el10 pg pgbackrest` | Use the version row's `systemd_service`. |
| 4.2 | S2 | `pg1-path`, the Kerberos script and the Patroni scripts hard-code the EL paths and unit names, so they are wrong on Debian/Ubuntu. | `setup.yaml:215-300`, `tools/setup_patroni.sh` | `os:jammy pg pgbackrest` | Use the row's data dir and unit. |
| 4.3 | S1 | Streaming replicas on Debian/Ubuntu look broken: the script stops `postgresql-<maj>`, which does not exist there, then wipes the data dir of a running server **(code reading)**. | `roles/postgresql/tasks/setup.yaml:96` | `os:jammy pg node1 os:jammy pg:master=node0` | Use the row's unit name. |
| 4.4 | S1 | pgBackRest on a non-Patroni replica runs `stanza-create` on a standby, which pgBackRest refuses **(code reading)**. | `setup.yaml:215-300` | `node1 pg:master=node0 pgbackrest` | Create the stanza only on the primary. |
| 4.5 | S2 | With Patroni, only the node without `master=` creates the stanza. Other members archive into a local repo with no stanza. | `setup.yaml:215-300` | Test 48 | Point every member at one repo, or create the stanza per member. |
| 4.6 | S3 | `repo=` is a filesystem path, not a repo host. The `/bucket` part of `s3=` is ignored (always `backup`). | `setup.yaml:215-300`, `anydbver.go:1388-1405` | `pgbackrest:s3=node0/mybucket` | Honour the bucket, and document `repo=`. |
| 4.7 | S2 | repmgr replicas copy the data twice (`pg_basebackup`, then `repmgr standby clone --force`) and leave an inactive physical slot on the primary that keeps WAL forever. | `setup.yaml:308-395` | Test 21 | Skip the base backup on repmgr replicas, or drop the slot. |
| 4.8 | S2 | With `ppg`, repmgr silently does nothing. With `pmm-client`, `repmgr` is not preloaded because `ALTER SYSTEM` wins over the appended line. | `setup.yaml:308-395`, `tools/setup_pmm.sh` | `ppg repmgr`, or `pg repmgr pmm-client` | Support ppg, and use `ALTER SYSTEM` for both. |
| 4.9 | S2 | `tde` or LDAP together with `pmm-client`: `-A md5` makes `sudo -u postgres psql` need a password, and postgres has no `.pgpass`. | `roles/postgresql/tasks/pg_tde.yaml` | `ppg:17,tde pmm-client` | Write `.pgpass` for postgres, or keep `peer` for local. |
| 4.10 | S2 | Barman reaches into the PG node: it installs `barman-cli`, sets `archive_command` and restarts PostgreSQL there. | `tools/setup_barman.sh` | Test 43 | Document it, or configure archiving from the PG node itself. |
| 4.11 | S2 | Barman `streaming-only`: a sed replaces `streaming_conninfo` with a duplicate `conninfo` line. The section rename may not match the template, and `receive-wal --create-slot` runs before PostgreSQL is known to be up. | `tools/setup_barman.sh:105-120` | Test 44 | Fix the sed, check the template name, wait for PG. |
| 4.12 | S2 | `cluster=` on `pg`/`ppg` is overridden by Patroni's default `cluster1` unless `patroni:cluster=` is also given. | Last-wins `extra_cluster_name` | `pg:cluster=c2 patroni` | Do not emit the Patroni default when the DB sets it. |
| 4.13 | S2 | `start-db=0` does not stop PostgreSQL from starting. It only skips a second `systemctl start etcd`. | `setup.yaml` | `pg,start-db=0` | Honour it. |
| 4.14 | S1 | `wal=logical` with `patroni` appends to `postgresql.conf` in the empty data dir before Patroni's initdb, which then refuses a non-empty directory. | `setup.yaml:53-59` | `pg:wal=logical patroni` | Pass the setting through the Patroni config. |
| 4.15 | S2 | A Kerberos setup on a replica is wiped by the base backup. | `tools/setup_pg_kerberos_samba.sh` | `pg:master=node0,kerberos-server=node2` | Configure Kerberos after the base backup. |
| 4.16 | S2 | etcd and Patroni member names after the first contain `$RANDOM`. Slot and subscription names come from the IP. | `tools/setup_etcd.sh:41` | Any Patroni cluster | Use `<cluster>-<n>` from the node index. |
| 4.17 | S2 | The Kerberos wait (300 s) and the Patroni standby wait (600 s) continue silently after the timeout, leaving a half-configured node. | `setup_pg_kerberos_samba.sh`, `setup_patroni.sh` | KDC or leader not ready | Fail after the timeout. |
| 4.18 | S1 | Patroni (uses `yum`), repmgr, barman and the Kerberos script are EL-only. `ppg` has no Debian rows. | `tools/install_patroni.sh` and others | `os:jammy pg patroni` | Support apt, or reject in validation. |
| 4.19 | S3 | `pgbouncer` on Debian/Ubuntu points at `/var/log/pgbouncer` and `/var/run/pgbouncer`, which the package may not create **(code reading)**. | `roles/pgbouncer` | `os:jammy pgbouncer:node1` | Create the directories. |
| 4.20 | S2 | The PostgreSQL Kerberos setup inserts `host all all 0.0.0.0/0 gss` as the first `pg_hba.conf` line, so every remote password login (pgbouncer, HAProxy checks, barman, an application user) now needs a Kerberos ticket and fails. | `tools/setup_pg_kerberos_samba.sh:41-51` | `pg,kerberos-server=node2` with any remote md5 client | List only the domain users in that line. |
| 4.21 | S3 | PostgreSQL replication slots are created without reserving WAL. When two replicas take base backups at once, the second backup's checkpoint can invalidate the first replica's slot on PostgreSQL 17 (`max_slot_wal_keep_size` exceeded by a segment), and its `pg_basebackup` fails. | `tools/setup_postgresql_replication.sh:20-29` | Three replicas of one PG 17 primary | Create the slot with `immediately_reserve => true`. |

## 5. MongoDB, ClickHouse and other node keywords

| # | Sev | Issue | Where | Trigger | Proposed fix |
|---|---|---|---|---|---|
| 5.1 | S2 | The version match `LIKE '<v>%'` has no separator, in every role query and in validation: `pbm:2.1` installs 2.17.1, `psmdb:7.0.5` installs 7.0.50, `pg:17.1` installs 17.12, `ps:8.4.1` installs 8.4.13. | `roles/*/vars/main.yml` (`package_info_sql`), `anydbver.go:1964-2056` | `pbm:2.1` | Match `version = v OR version LIKE 'v.%' OR LIKE 'v-%'`, as ClickHouse does. |
| 5.2 | S2 | The PBM URI and `setup_mongos.sh` hard-code `dba:secret`, ignoring `password=`. | `tools/setup_pbm_agent.sh`, `tools/setup_mongos.sh` | `psmdb:password=x pbm` | Use `extra_db_password`. |
| 5.3 | S2 | `pbm config` runs once, as soon as an agent process exists, with no retry. If the replica set has no primary yet it fails silently. | `tools/setup_pbm_agent.sh:56` | 3-node replica set with PBM | Wait for a primary, retry. |
| 5.4 | S2 | `mongos-cfg` without `mongos-shard` never starts mongos. mongos is never enabled, so it does not survive a restart. | `roles/mongodb/tasks/setup.yaml:172-206` | `mongos-cfg:cfg0/node1` alone | Start and enable mongos in both cases. |
| 5.5 | S1 | MongoDB Community `mongos.service` calls `percona-server-mongodb-helper.sh`, which `mongodb-org` does not ship **(code reading)**. | `configs/mongo/mongos.rpm.service` | Sharded `mongodb` | Use a unit without the helper. |
| 5.6 | S2 | `kerberos` on EL (the default OS) silently does nothing, but rewrites `/etc/resolv.conf` to `nameserver 127.0.0.1`. | `tools/setup_samba_kerberos.sh:6-46` | `anydbver deploy kerberos` | Support EL or reject it before deploying. |
| 5.7 | S2 | PSMDB with `kerberos-server` and `replica-set`: the user is created before the replica set is initiated, so it fails silently. | `tools/setup_mongodb_kerberos.sh` | `psmdb:replica-set=rs0,kerberos-server=node2` | Create the user on the primary after `rs.initiate`. |
| 5.8 | S1 | `ldap` works only on el7 and el8. On el9, el10 and Debian/Ubuntu the install step fails on a missing `package_description.yaml` key, so `setup_ldap_server_ubuntu.sh` never runs. `ldap-master` on el9+ fails because `authconfig` does not exist, but the task still succeeds. | `common/tasks/install_db_packages.yml:29-70`, `tools/setup_ldap_client.sh` | `os:el9 ldap` | Add keys and an sssd-based client for el9+. |
| 5.9 | S2 | Nothing waits for the LDAP server. With `password=` other than `secret`, the PSMDB LDAP step fails. | `tools/setup_mongo_ldap.sh` | `ldap:password=x` | Wait for slapd, pass the password. |
| 5.10 | S1 | `pmm-client` fails on jammy, noble and bookworm (missing `pmm_client` key). | `roles/tools_and_monitoring/tasks/pmm-client.yaml:5-9` | `os:jammy pmm-client` | Add the keys. |
| 5.11 | S2 | An OS-node `minio` listens on 9443 with credentials that differ from the docker-image MinIO, so `pbm s3=` and `pgbackrest s3=` cannot use it. | `roles/tools_and_monitoring/tasks/main.yml:43-70` | `minio node1 psmdb pbm:s3=node0` | Same port and keys as the image path. |
| 5.12 | S2 | The MinIO client tasks read `secret/minio-certs.tar.gz`, which nothing creates. LDAP reads `ldap-certs.tar.gz`, also never written. | `minio-client.yaml:4`, `tools/setup_ldap_server.sh:147` | `pgbackrest:s3=node0` | Create the archives, or drop the steps. |
| 5.13 | S1 | `valkey` without `docker-image` fails in the playbook pre-check (exit 4) after containers are created. | `playbook.yml:254-273` | `anydbver deploy valkey` | Reject in validation with the same message. |
| 5.14 | S1 | `psmdb mongot` always fails with the default `psmdb` 8.0. It needs 8.3, a preview series. | `roles/mongodb/tasks/main.yml:3-27` | `psmdb:replica-set=rs0 mongot` | Validate before deploying, and say which version to use. |
| 5.15 | S2 | With `ldap` or `kerberos` on the same node, `soft` is set and the wrong service is restarted. | `roles/mongodb/tasks/setup.yaml:107-110` | `psmdb ldap-master:node1` | Restart the row's `systemd_service`. |
| 5.16 | S3 | The PSMDB `enable-auth` helper always fails (user already exists), and the error is ignored. mongod restarts up to four times. | `roles/mongodb/tasks/setup.yaml` | Any PSMDB node | Drop the helper call. |
| 5.17 | S3 | `/etc/mongod.conf` bytes depend on the yq version baked into the Ansible image ("latest" at image build time). | `roles/mongodb/tasks/setup.yaml:6-59` | Rebuild the Ansible image | Pin yq. |
| 5.18 | S2 | ClickHouse `user=default` cannot work: the generic regex rewrites any option value `default` to node0's IP. | `anydbver.go:1408-1424` | `clickhouse:user=default` | Rewrite only node-reference options. |
| 5.19 | S3 | Samba packages are installed twice. | `roles/user_security` | `kerberos` on Debian | Install once. |
| 5.20 | S3 | Unreachable features: 70 `extra_*` variables read by `playbook.yml` have no `ansible_arguments` row (NDB, Vault, Samba AD, Odyssey, WAL-G, pgpool, `sample_db`, the `docker`, `kubernetes` and `vault` roles, and more). 13 `tools/` scripts are referenced by nothing. `extra_valkey_version` and `extra_sentinel` have rows and no reader. | `playbook.yml`, `tools/` | | Remove the dead code, or add rows for what should be reachable. |

## 6. docker-image provider, k3d, operators and chaos

| # | Sev | Issue | Where | Trigger | Proposed fix |
|---|---|---|---|---|---|
| 6.1 | S2 | `docker-image` on an unsupported keyword creates nothing and exits 0. | `pkg/unmodified_docker/container.go:14-81` | `pxc,docker-image` | Fail in validation with exit 8. |
| 6.2 | S1 | `docker-image=registry:5000/img:tag` is split at the registry port colon. | `container.go:9-13` | Private registry image | Split at the last colon after the last slash. |
| 6.3 | S2 | docker-image MySQL has no async replication: `master=` works only with `group-replication`. `server-id=` is ignored. MariaDB with `group-replication` gets MySQL-only flags and no setup. | `ud/mysql.go:57-133` | `mysql:docker-image node1 mysql:docker-image,master=node0` | Implement async replication, reject GR for MariaDB. |
| 6.4 | S2 | docker-image MongoDB ignores replica set errors, does not wait for PRIMARY before `rs.add`, and assumes `mongosh`. | `ud/percona-server-mongodb.go` | Older `mongo` tags | Wait and check errors. |
| 6.5 | S2 | Valkey `cluster` never runs a cluster create. | `ud/valkey.go` | `valkey:docker-image,cluster` | Run `valkey-cli --cluster create`. |
| 6.6 | S2 | MinIO data is not persisted (mount at `/mnt/data`, data in `/data`). The cfssl helper container is left behind. The OS-side URL is always https, even with `certs=none`. | `ud/minio.go` | `minio:docker-image,certs=none` | Mount `/data`, remove the helper, honour `certs`. |
| 6.7 | S1 | The pmm-client image sets no port in `PMM_AGENT_SERVER_ADDRESS`, so it likely fails against PMM 3 on 8443. `server=nodeN:port` is unsupported, and only MySQL can be added. | `ud/pmm-client.go` | Test 33 with PMM 3 | Add the port, support PostgreSQL and MongoDB. |
| 6.8 | S3 | docker-image failures exit 1, not 4. MongoDB, ClickHouse and Coroot setup failures are ignored (exit 0). docker-image keywords skip option and version validation. | `anydbver.go:2005-2009`, `2211-2215` | | Exit 4 on setup failure, validate like OS keywords. |
| 6.9 | S2 | k3d `nodes=1` gives three nodes. `--keep` with an existing cluster is fatal. | `anydbver.go:1681-1802` | `k3d:latest,nodes=1` | Fix the agents rule, reuse existing clusters. |
| 6.10 | S2 | `k8s-pmm-ha` plus an operator on the same node never deploys the operator. | `anydbver.go:1132-1193` | `k3d k8s-pmm-ha k8s-pg` | Run both. |
| 6.11 | S3 | The operator failure filter looks for `^fatal:` lines that the script never prints, so failure output is swallowed. | `anydbver.go:1184-1193` | Any operator failure | Print the tail of the output. |
| 6.12 | S2 | Everest's port-forward is not detached, Everest destroys the namespace first, and a helm error is ignored. | `anydbver.go:1804-1917` | `anydbver everest` | Detach, keep the namespace, check errors. |
| 6.13 | S3 | Chaos dead-man timers stack, and chaos lists sidecars and k3d containers as nodes. | `cmd/anydbver/chaos.go` | Repeated chaos actions | One timer per target, filter by node label. |
| 6.14 | S1 | `run_k8s_operator.py` imports `distutils`, which Python 3.12 removed. `StrictVersion` crashes on non-numeric operator versions. `wait()` before `communicate()` can deadlock. | `tools/run_k8s_operator.py:10`, `37-61`, `659`, `732` | Base image with Python 3.12 | Use `packaging.version`, `communicate()` with a timeout. |
| 6.15 | S2 | PMM on k8s: `--cert-manager` with `--pmm` lacking `certs` raises KeyError. Custom certificates can never be used. The API key loop has no sleep and no limit, and Grafana API keys do not exist on PMM 3. | `run_k8s_operator.py:1054-1066`, `1352-1359`, `1985-1986` | `k8s-pmm:3.x` | Use service accounts on PMM 3, bound the loop. |
| 6.16 | S2 | MinIO on k8s: https is decided from `minio_certs != ""` while TLS is only enabled with cert-manager. PG v2 S3 always uses https on 443. A URL without a port yields `:None`. | `run_k8s_operator.py:1222-1223`, `1459-1480`, `1686-1688` | `k8s-minio:certs=self-signed` without cert-manager | One source of truth for TLS. |
| 6.17 | S2 | PSMDB operator: `--db-replicas` is honoured only for `1`, `--db-shards` only for `0`. | `run_k8s_operator.py:2153-2158` | `k8s-psmdb:replicas=5` | Set the values as given. |
| 6.18 | S2 | `populate_pg_db` hard-codes `cluster1` and 1.x labels, so SQL is never loaded on PG operator 2.x and 3.x. | `run_k8s_operator.py:2324-2325`, `439` | `k8s-pg:sql=...` | Use the cluster name and current labels. |
| 6.19 | S2 | In `--helm` mode, PMM and MinIO are never installed. PS helm forces cluster name `my-db` and installs without `--version`. | `run_k8s_operator.py:1846-1850`, `2774-2784` | `k8s-pg:helm k8s-minio` | Run the setup step in helm mode too. |
| 6.20 | S3 | Smaller script bugs: `--smart-update` is inverted, the PG 1.x TLS yq has a `.+opspec` typo, the PXC `--proxysql` yq uses `,` instead of `|`, `sed s/: cluster1\>/` renames every matching value, `merge_cr_yaml` ignores yq failures, `info_mongo_operator` prints `mongo`, and the Loki datasource hard-codes `svc.cluster.local`. | `run_k8s_operator.py:636`, `1149`, `1297-1308`, `2016`, `2061`, `2302` | | Fix each. |
| 6.21 | S3 | Each cached operator checkout makes 21 git round trips, then copies the full tree. Helm `repo update` runs every time. | `run_k8s_operator.py:192-257` | Any operator deploy | Shallow fetch of the tag, or fetch the two manifests directly. |

## 7. Version database and built-in tests

| # | Sev | Issue | Where | Trigger | Proposed fix |
|---|---|---|---|---|---|
| 7.1 | S2 | `mariadb:...,galera,nogtid` sets `extra_replication_type` from two rows with the same `orderno`, so the result is random. | `ansible_arguments` (mariadb) | `mariadb:galera,nogtid` | Reject the combination, or give the rows distinct `orderno`. |
| 7.2 | S2 | The barman row lookup ignores the arch. | `roles/barman/vars/main.yml:3` | `barman` on aarch64 | Filter on arch. |
| 7.3 | S1 | `latest` on proxysql, orchestrator and sysbench means a stale `arg_default`. The sysbench default 1.0.20-5 has no `general_version` row at all. | `ansible_arguments`, `general_version` | `sysbench:latest` | Resolve to the newest row, update the defaults. |
| 7.4 | S1 | `version_series` defaults that have no packages for the node OS fail inside the role on el7 (`ps`, `psmdb`, `pxc`, `mysql`) and on Debian/Ubuntu (`ps`). Same root cause as 1.1. | `version_series` | `os:el7 ps` | See 1.1. |
| 7.5 | S3 | The `download_sites` row for `percona-postgresql` is unusable (bad URL, unbalanced regex), so `update percona-postgresql` does nothing and exits 0. | `download_sites` | `anydbver update percona-postgresql` | Fix or remove the row. |
| 7.6 | S3 | `mysql` has no `nogtid` row. `mariadb` and `mydb` accept `group-replication` and `mysql-router`, which their roles do not implement. Majors present in package tables but absent from `version_series` (PS 5.7, PSMDB 6.0, MySQL 9.0 to 9.6) can be pinned but never become the default. | `ansible_arguments`, `version_series` | | Align the rows with what the roles implement. |
| 7.7 | S2 | `anydbver test` always exits 0, whatever failed. | `anydbver.go:2969` | `anydbver test all` | Return non-zero when a test fails. |
| 7.8 | S2 | `anydbver test` ignores `--namespace`, so every test deploys into the default namespace and destroys whatever is there. It runs `anydbver` from `PATH`, not the running binary. | `anydbver.go:203-365` | `anydbver -n x test 1` | Pass the namespace and use the running binary. |
| 7.9 | S3 | Tests 18 and 45 can never fail (18 only echoes; 45 escapes the quotes so the check runs on the host). 18 tests have no case. Tests 9, 16 and 17 pass as soon as the operator pod runs. Test 40 uses the hard-coded IP `172.18.0.3`. | `test_cases` | | Fix the cases and add checks. |
| 7.10 | S3 | `--registry-cache` is added only to the last `k3d` token, so in test 35 only node1's cluster gets the mirror. | `anydbver.go:308` | `anydbver test 35 --registry-cache=...` | Apply it to every `k3d` token. |

## 8. Documentation and agent skill mismatches

| # | Issue | Where |
|---|---|---|
| 8.1 | The pgBackRest stanza is documented as `main`. The code creates `db`. | `topologies.md:197`, `troubleshooting.md:115-117`, evals `pgbackrest-minio-patroni`, `nfs-shared-backup-repo-patroni` |
| 8.2 | The haproxy-patroni stats are documented on 8008. The code puts them on 8404 (8008 is the Patroni REST check port). | skill references, `roles/haproxy` |
| 8.3 | `install <product>` and `cache:<name>` are documented as ways to bake and reuse images. Both are unknown keywords (exit 6). `docker-image-and-cache.md:65` calls them legacy, so the skill contradicts itself. | `anatomy.md:76-77`, `:120`, `products.md:115-116`, `SKILL.md:159`, `MONGO.md:13`, evals `install-cache-bug-repro-loop` |
| 8.4 | `default` as a node token, `hostname:`, standalone `replica-set:rs0`, `master:default`, `shardsrv`, `configsrv` are documented and fail with exit 6 or 8. | `anatomy.md:16`, `:41`, `:121-124`, `options.md:61-76`, `MONGO.md:14-45` |
| 8.5 | `anydbver --namespace=X --keep deploy ...` is documented. `--keep` is a `deploy` flag, so this fails with exit 1. | `anatomy.md:68`, `troubleshooting.md:201` |
| 8.6 | `mongo:X,docker-image` is documented. `mongo` is an image name, the keyword is `mongodb` (exit 6). | `SKILL.md:151`, `anatomy.md:87`, `docker-image-and-cache.md:24` |
| 8.7 | `etcd-ip=nodeN` (PG) and `pgsql=nodeN` (pmm-client on an OS node) are documented and do not exist (exit 8). | `options.md:43`, `:108` |
| 8.8 | `anydbver exec node0` is documented as opening `/bin/sh`. It opens `/bin/bash --login`. | `README.md:185`, `instructions.md:1224`, `examples.md:556` |
| 8.9 | Default versions in the docs are stale: bare `ps` deploys 9.7, not 8.4; `pg` and `ppg` default to 19, not 18. The skill says the current release is v0.1.35 or v0.1.33. | `instructions.md:261`, `products.md:153-154`, `SKILL.md:29`, `troubleshooting.md:8` |
| 8.10 | `deploy help keywords` is documented as a "Keyword / Description" table, and `deploy help percona-server-mongodb-operator` as six options. The real output is names only, and the operator has 12 options. | `README.md:74`, `:129` |
| 8.11 | The eval `k3d-pg-operator-with-standby` assumes the first `k8s-pg` goes to the default namespace. The default is `pgo`. | `evals.json:134` |
| 8.12 | `role=shard` emits `extra_mongo_shardsrv='shard'`, not `1` as the inventory docs suggest. `update [arg]` takes a program name from `download_sites`, not a URL. | `ansible_arguments`, `pkg/version_fetch` |
