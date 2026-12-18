# 03. MySQL family

Scope: `percona-server` (`ps`), `mysql`, `mydb`, `percona-xtradb-cluster` (`pxc`), `mariadb`, `percona-xtrabackup` (`pxb`), the `group-replication`, `mysql-router`, `nogtid`, `galera`, `rocksdb`, `clustercheck`, `kerberos-server` and `sql` options, `percona-proxysql`, `percona-orchestrator`, `sysbench`, `haproxy-galera`, `percona-haproxy`, and `ldap-master` as it applies to MySQL.

All paths are relative to the anydbver checkout (`../anydbver`, v0.1.58, commit `4ed34c7`). SQL facts come from a copy of `anydbver_version.db` shipped with that commit. End-state facts marked "observed" were read with `docker exec` from the running `devpxc-zelmar-node{0,1,2}` containers (Rocky 8.9, `pxc` 8.0.46 with `galera`, node0 with `clustercheck`).

## 1. How a keyword reaches the roles

1. `deployHost` turns each keyword on a node into `extra_*=value` pairs with `ExecuteQueries` (`cmd/anydbver/anydbver.go:769-828`). The query keeps rows where the option was given or `always_add=1`, filters by `version_filter LIKE` on the option value or the keyword version, and on a duplicate `arg` keeps the row with the highest `orderno` (`GROUP BY arg HAVING orderno = max(orderno)`, `anydbver.go:799-805`). So a flag with `orderno=2` (for example `group-replication` setting `extra_db_opts_file=mysql/gr.cnf`) **overrides an explicit `opts-file=`** on the same keyword.
2. All keywords of one node are concatenated on one inventory line (`anydbver.go:1333-1344`). Several keywords that emit the same variable (`extra_db_password`, `extra_db_user`, `extra_db_features`, `extra_master_ip`, `extra_replication_type`, `extra_cluster_name`) produce duplicate keys, and Ansible keeps the **last** one. Example: `node0 ps:8.0,password=foo sysbench,mysql=node0` deploys PS with `verysecretpassword1^`, because `sysbench` always adds its default password (`always_add=1`, see the table below). `pxc,clustercheck sysbench,oltprw` on one node loses one of the two `extra_db_features` values.
3. Node references are rewritten to IPs: a value that is exactly `nodeN` or `default` becomes the node IP (`anydbver.go:1409-1423`). Lists are rewritten only for `extra_mongos_shard|extra_mongos_cfg|extra_haproxy_pg|extra_haproxy_patroni|extra_pgbouncer|extra_patroni_standby` (`anydbver.go:1348`). **`extra_haproxy_galera` is not in that list**, so `haproxy-galera:node1,node2,node3` reaches the role as host names (section 9).
4. `master=` equal to the node's own name is dropped with a log line (`anydbver.go:1335-1338`). `handleDBPreReq` has an empty branch for `percona-xtradb-cluster` (`anydbver.go:1042-1043`, dead code).
5. `percona-proxysql` and `percona-orchestrator` versions given as a prefix (`percona-proxysql:2`) are resolved to the newest matching `general_version` row for the node OS in Go (`cmd/anydbver/versions.go:664-728`). `latest` is not resolved there: `resolveUnpinnedVersion` deletes `version=latest` and, with no `version_series` rows for these keywords, the `always_add` default applies (`anydbver.go:1087-1099`). So `percona-proxysql:latest` deploys `2.6.3-1.1`, `percona-orchestrator:latest` deploys `3.2.6-13` and `sysbench:latest` deploys `1.0.20-5`, not the newest rows.

### `ansible_arguments` rows (live DB)

`*` = `always_add`. Rows with `orderno=2` win over `orderno=1` for the same variable.

| Keyword | Option → variable = default |
|---|---|
| `percona-server` | `version`→`extra_percona_server_version`=`9.7`*, `user`→`extra_db_user`=`root`*, `password`→`extra_db_password`=`verysecretpassword1^`*, `opts-file`→`extra_db_opts_file`=`mysql/async-repl-gtid.cnf`*, `cluster`→`extra_cluster_name`=`cluster1`*, `group-replication`→`extra_replication_type`=`group` and (2) `extra_db_opts_file`=`mysql/gr.cnf`, `master`→`extra_master_ip` (NODE), `start-db`→`extra_start_db`=`1`*, `mysql-router`→`extra_mysql_router_version`=`percona-server`, `kerberos-server`→`extra_kerberos_samba_ip` (NODE), `rocksdb`→`extra_rocksdb_enabled`=`1`, `sql`→`extra_s3sql`, `nogtid`→(2) `extra_replication_type`=`nogtid` and (2) `extra_db_opts_file`=`mysql/async-repl-nogtid.cnf` |
| `mysql` | same as `percona-server` without `kerberos-server`, `rocksdb`, `nogtid`; `version` default `9.7`; `mysql-router` value `mysql-server` |
| `mydb` | `version` default `8.4`; `user`, `password`, `opts-file`, `cluster`, `group-replication` (both rows), `master`, `start-db`, `mysql-router`, `nogtid` (both rows); no `sql` |
| `percona-xtradb-cluster` | `version`=`8.4`*, `user`, `password`, `opts-file`=`mysql/pxc8-repl-gtid.cnf`* and, for versions `LIKE '5.7%'`, (2) `mysql/pxc5657.cnf`*, `cluster`, `master`, `start-db`, `sql`, `clustercheck`→`extra_db_features`=`clustercheck`, `galera`→(2) `extra_replication_type`=`galera` |
| `mariadb` | `version`=`12.3`*, `user`, `password`, `opts-file`=`mariadb/async-repl-gtid-row.cnf`*, `cluster`, `group-replication` (both rows, `mysql/gr.cnf`), `master`, `start-db`, `mysql-router`=`percona-server`, `nogtid` (both rows, `mysql/async-repl-nogtid.cnf`), `galera`→(2) `extra_replication_type`=`galera` and (2) `extra_db_opts_file`=`mariadb/galera.cnf` |
| `percona-xtrabackup` | `version`→`extra_percona_xtrabackup_version`=`8.4`* |
| `percona-proxysql` | `version`→`extra_percona_proxysql_version`=`2.6.3-1.1`*, `master`, `user`=`root`*, `password`* |
| `percona-orchestrator` | `version`→`extra_percona_orchestrator_version`=`3.2.6-13`*, `master`, `user`=`root`*, `password`* |
| `sysbench` | `version`→`extra_sysbench_version`=`1.0.20-5`*, `user`=`root`*, `password`=`verysecretpassword1^`*, `mysql`→`extra_sysbench_mysql` (NODE), `port`→`extra_sysbench_port`, `oltprw`→`extra_db_features`=`sysbench_oltp_read_write` |
| `haproxy-galera` | `version`→`extra_haproxy_galera` (NODE list, raw, not split on commas: `anydbver.go:988`)* |
| `percona-haproxy` | `version`→`extra_percona_haproxy_version`=`2.8`*, `repo`→`extra_percona_haproxy_repo` |
| `ldap-master` | `version`→`extra_ldap_server_ip` (NODE) |

`mysql-router` is an option, not a keyword. Its value is only tested for non-emptiness.

### Playbook wiring

- Variables: `playbook.yml:21-155`. The `lookup('env', …)` fallbacks never fire (the Ansible container gets no environment, see `02-deploy-engine.md`).
- `dist` (`playbook.yml:11-20`): `el7..el10`, `sles15/16`, else the Debian/Ubuntu codename.
- `soft` (`playbook.yml:195-220`): first match of `ps80`, `pxc84`, `pxc80`, `ps57`, `pxc57`, `pxc56`, `ps56`, …, `percona_proxysql`, `mariadb_server`, `mysql`, `mysql_router`, `percona_orchestrator`, … **There is no value for PS 8.4/9.7 or PXC 9.7**: `soft` is `''` for them (or `percona_proxysql`/`mariadb_server`/`mysql`/… if that keyword is also on the node). `soft` selects fallbacks in `common/vars/package_description.yaml` and is passed to `setup_mysql_replication.sh` (section 4.3).
- `is_percona_repo_required` (`playbook.yml:176-194`) installs `percona-release` from `https://repo.percona.com/yum/percona-release-latest.noarch.rpm` with GPG check off and patches `SUPPORTED_ARCHS` to add `aarch64` (EL, `playbook.yml:334-346`), or `percona-release_latest.generic_all.deb` plus `gnupg2 curl` and `apt update` (Debian/Ubuntu, `playbook.yml:349-364`). Triggered by `ps`, `pxb`, `pxc`, `sysbench`, `percona-orchestrator`, `percona-proxysql`, `percona-haproxy` (and non-MySQL keywords). **Not** by `mysql`, `mydb` or `mariadb`.
- SUSE with any software fails early (`playbook.yml:274-282`).
- Role order on a node (`playbook.yml:324-457`): docker, **mariadb**, Percona repo, pmm-client tasks, minio-client, nfs, **user_security** (LDAP/Kerberos), **haproxy**, pgbouncer, postgresql, barman, patroni, mongodb, clickhouse, **mysql**, kubernetes, tools_and_monitoring, **benchmarks** (sysbench). Nodes run in parallel (`strategy: free`, `playbook.yml:3`).
- The `mysql` role is included when any of `mysql`, `mydb`, `ps`, `pxc`, `pxb`, `mysql-router`, NDB, innodb_ruby, mydumper, connector-java, random-data-load, proxysql, `percona-proxysql`, .NET, `percona-orchestrator`, orchestrator is set (`playbook.yml:422-443`).

## 2. Install phase of the `mysql` role (`roles/mysql/tasks/main.yml`)

### 2.1 Version row selection

`package_info_sql` (`roles/mysql/vars/main.yml:11-20`) picks one row, in this precedence: `percona_server_version` → `percona_server_version` table; else `percona_xtradb_cluster_version`; else `mysql_server_version`; else `mydb_version`. Each query is `version LIKE '<v>%' AND os='<dist>' AND arch='<ansible_architecture>'` ordered by major, minor, patch, build (numeric casts) and `version DESC`, `LIMIT 1`. With `mysql-router` set, the PS, MySQL and MyDB queries return the constant `'mysqlrouter'` as `systemd_service` instead of the row's column.

Bugs:

- **The `mydb_version` query filters on `percona_server_version`**, not `mydb_version` (`roles/mysql/vars/main.yml:18`). With `mydb` alone that is `LIKE '%'`, so the requested MyDB version is ignored and the newest row for the OS wins. Harmless today (one row per OS: `8.4.3-3.1.1` el9, `8.4.3-3.1-1` bookworm), wrong as soon as a second row is added.
- The MyDB query does not select `mysql_router_packages`, and `mydb_version` has no such column.

`xtrabackup_package_info_sql` (`roles/mysql/vars/main.yml:22-25`) does the same on `percona_xtrabackup_version`. Lookups use the `theredgreek.sqlite.sqlite` lookup plugin against `playbook_dir/anydbver_version.db` (`vars/main.yml:28-34`).

### 2.2 Coverage per OS (live DB)

| Table | el7 | el8 | el9 | el10 | Debian/Ubuntu |
|---|---|---|---|---|---|
| `percona_server_version` | 5.5, 5.6, 5.7, 8.0 (x86_64) | 5.7 (x86_64), 8.0, 8.4, 9.7 (x86_64, aarch64 from 8.0.33) | same as el8 | 8.0, 8.4, 9.7 (both arches) | one row each: `8.0.37-29-1` for focal, jammy, noble, bookworm (x86_64) |
| `mysql_server_version` | 5.6, 5.7, 8.0 | 8.0, 8.1-8.3, 8.4, 9.0-9.7, 26.x (both arches) | same | none | none |
| `mydb_version` | none | none | `8.4.3-3.1.1` | none | bookworm `8.4.3-3.1-1` |
| `percona_xtradb_cluster_version` | 5.6, 5.7, 8.0 | 5.7, 8.0, 8.4, 9.7 | same | 8.4, 9.7 | none |
| `mariadb_version` | 10.1-10.9 | 10.10-13.1 | 10.11-13.1 | none | none |
| `percona_xtrabackup_version` | 2.2-8.3 | 2.4-8.4 | 2.4-8.4 | 8.0-8.4 | none |

Columns used: `repo_url`, `repo_file`, `repo_enable_str`, `systemd_service`, `cnf_file`, `packages` (`|`-separated, either NVRs from a repo or direct URLs), `debug_packages`, `rocksdb_packages`, `tests_packages`, `mysql_shell_packages`, `mysql_router_packages`, `garbd_packages` (PXC). Distinct values per series:

| Product/series | `repo_enable_str` | `systemd_service` | `cnf_file` |
|---|---|---|---|
| PS 5.5 el7 | `ps-55` | `mysql` | `/etc/my.cnf` |
| PS 5.6 el7 | `ps-56` | `mysqld` | `/etc/my.cnf` |
| PS 5.7 | `ps-57` | `mysqld` | `/etc/percona-server.conf.d/mysqld.cnf` |
| PS 8.0 EL | `ps-80` | `mysqld` | `/etc/my.cnf` |
| PS 8.4 / 9.7 | `ps-84-lts` / `ps-97-lts` | `mysqld` | `/etc/my.cnf` |
| PS 8.0 Debian/Ubuntu | `ps-80` | `mysql` | `/etc/mysql/my.cnf` |
| MySQL 8.0, 8.1-8.3 | empty | `mysqld` | `/etc/my.cnf` |
| MySQL 8.4 / 9.7 / 9.0-9.6, 26.x | `mysql-8.4-lts-community` / `mysql-9.7-lts-community` / `mysql-innovation-community` | `mysqld` | `/etc/my.cnf` |
| MyDB el9 / bookworm | empty | `mysqld` / `mysql` | `/etc/my.cnf` / `/etc/mysql/my.cnf` |
| PXC 5.6 el7 | `pxc-56` | `mysql` | `/etc/my.cnf` |
| PXC 5.7 | `pxc-57` | `mysqld` | `/etc/percona-xtradb-cluster.conf.d/zz_mysqld.cnf` |
| PXC 8.0 / 8.4 / 9.7 | `pxc-80` / `pxc-84-lts` / `pxc-97-lts` | `mysqld` | `/etc/my.cnf` |
| MariaDB (all) | empty | `mariadb` | `/etc/my.cnf.d/zz_mysqld.cnf` |

Repo RPMs for MySQL: `mysql80-community-release-el7-7.noarch.rpm` (el7), `mysql80-community-release-el8.rpm` / `-el9.rpm` (8.0 to 9.6 and 26.x), `mysql84-community-release-el{8,9}.rpm` (8.4), `mysql97-community-release-el{8,9}.rpm` (9.7). MyDB packages are direct URLs under `https://downloads.mydb.ru/…`. PS Debian packages are direct URLs under `https://downloads.percona.com/downloads/Percona-Server-8.0/…`.

Other gaps in the data:

- `mysql_router_packages` is empty for MySQL 9.7 and 26.x (el8, el9) and for PS 5.x. `mysql_shell_packages` is empty for PS 5.x and for all PS Debian rows (focal, jammy, noble, bookworm).
- MySQL debug rows put `mysql-community-test` in `debug_packages` for 8.4+ (data oddity, unreachable from the CLI anyway).
- PXC 8.0 el8 rows list `openssl` first in `packages`.

### 2.3 Repository setup, in task order

| Step | Condition | Action | Ref |
|---|---|---|---|
| EPEL | `percona-orchestrator` (or orchestrator/NDB) on CentOS/Rocky/RHEL | `package: epel-release` | `main.yml:10-17` |
| EPEL OL7 | OracleLinux el7, **any keyword that includes the role** | `yum_repository` `developer_EPEL` | `main.yml:18-24` |
| pdps-8.0 | `percona-orchestrator` | sed `SUPPORTED_ARCHS`, `percona-release enable pdps-8.0`, creates `/root/pdps-80.enabled` | `main.yml:25-33` |
| Percona product repo | `ps` or `pxc` | sed `SUPPORTED_ARCHS`, `percona-release enable "<repo_enable_str>"`; `creates: <repo_file>` | `main.yml:35-42` |
| pxb-24 | `pxc` 5.7 | `percona-release enable pxb-24` (no guard) | `main.yml:44-48` |
| MySQL repo RPM | `mysql`, `mysql-router` (or NDB), EL | `yum: name=<repo_url>`, GPG off | `main.yml:53-59` |
| dnf-plugins-core | `mysql` with non-empty `repo_enable_str`, EL | install | `main.yml:60-67` |
| Stream switch | same | disable every `mysql[0-9]+-community`, `mysql-X.Y[-lts]-community`, `mysql-innovation-community` section found in `/etc/yum.repos.d/mysql-community*.repo`, then enable `repo_enable_str` | `main.yml:68-82` |
| Innovation 8.1-8.3 | `mysql` 8.1/8.2/8.3, EL | `dnf config-manager --disable mysql80-community; --enable mysql-innovation-community` | `main.yml:83-88` |
| 5.7 / 5.6 | `mysql` 5.7/5.6, EL | `yum-config-manager` switch from `mysql80-community` | `main.yml:95-106` |
| apt repo | `mysql`/router on Debian/Ubuntu | `apt: deb=<repo_url>` (no Debian rows exist, unreachable) | `main.yml:107-110` |
| Module | `mysql`, router, `ps`, `pxc` on el8 | `dnf -y module disable mysql` | `main.yml:113-116` |
| ProxySQL | `percona-proxysql` | `percona-release enable proxysql` | `main.yml:126-129` |
| Local cache | env `LOCAL_REPO_CACHE` | never fires (no env in the Ansible container) | `main.yml:131-132`, `common/tasks/repo_cache.yaml:1-5` |
| pdps-8.0 | `ps` 8.0 or `pxc` 8.0 | `percona-release enable "pdps-8.0"`, `creates: /etc/yum.repos.d/percona-pdps-8.0-release.repo` | `main.yml:141-145` |

Notes:

- On Debian/Ubuntu the `creates:` guards of the two `percona-release enable` tasks point at files that never exist (`/etc/apt/sources.d/percona.list` is not a valid apt path; the pdps guard is a yum path), so they rerun on every playbook run. Harmless, but they never short-circuit.
- MySQL 8.0 rows have an empty `repo_enable_str`, so the stream switch is skipped and the package install depends on which stream the current `mysql80-community-release` RPM enables by default. Pinned NVRs fail if that default ever stops being the 8.0 stream.

### 2.4 Package install

Branch on what is on the node:

- **No `ps`, `pxc`, `mysql`, `mysql-router`** (so `percona-proxysql`, `percona-orchestrator`, `pxb` alone, and also `mydb`): `common/tasks/install_db_packages.yml` (`main.yml:134-136`). It installs `os[dist][soft].install_packages` from `common/vars/package_description.yaml` (`install_db_packages.yml:47-70` EL, `:1-27` Debian as `.deb` items).
- **Any of `ps`, `pxc`, `mysql`, `mysql-router`, `mydb`**: the version row (`main.yml:138-161`). EL: one `yum` call, GPG check off, with `packages` plus `mysql_shell_packages` when `replication_type == 'group'`, plus `rocksdb_packages` when `rocksdb`, plus `mysql_router_packages` when `mysql-router` (the last only if the key exists in the row, `main.yml:151`). Debian/Ubuntu: `apt: deb=<item>` with `update_cache: true` for each item of the same list **minus router packages** (`main.yml:154-161`). Debug, tests, development and NDB terms are unreachable from the CLI (no `ansible_arguments` row sets `extra_debug_packages`, `extra_tests_enabled`, `development`, NDB).

`mydb` is covered by both conditions: `install_db_packages.yml` is included but none of its tasks match, then the row install runs.

Package sources outside the version DB (`common/vars/package_description.yaml`):

| Keyword | el7 | el8 | el9 | Debian/Ubuntu | Ref |
|---|---|---|---|---|---|
| `percona-proxysql` | `which`, `proxysql2-<v>.el7.x86_64` | `which`, `proxysql2-<v>.el8.x86_64` | **missing** | **missing** | `:514-518`, `:595-599` |
| `percona-orchestrator` | `percona-orchestrator{,-cli,-client}-<v>.el7.x86_64`, `which` | same `.el8` | same `.el9` | focal entry exists but passes NVR strings to `apt: deb=` (fails) | `:526-531`, `:632-637`, `:678-683`, `:430-436` |
| `sysbench` | `Percona-Server-client-56`, `sysbench-<v>.el7.x86_64` | `sysbench-<v>.el8.x86_64` | **missing** | focal `sysbench=<v>.focal` only | `:541-544`, `:621-623`, `:387-389` |
| `mariadb_server` (systemd/cnf only) | yes | yes | yes | focal/xenial with hard-coded 10.5 URLs | `:479-481`, `:609-611`, `:666-668`, `:438-449` |

So `percona-proxysql` works on el7/el8 only, `percona-orchestrator` on el7/el8/el9, `sysbench` on el7/el8/focal, all x86_64 only (the arch is hard-coded in the NVR). On other OSes the role dies on an undefined `os[dist][soft]` key.

### 2.5 Percona XtraBackup

`main.yml:177-195`. On EL, when the row exists: sed `SUPPORTED_ARCHS`, `percona-release enable pxb-24|pxb-80|pxb-84-lts|pxb-8x-innovation release` (chosen by version prefix, no `creates:` guard), then `package:` with `with_items: packages` (a single NVR, for example `percona-xtrabackup-84-8.4.0-8.1.el9.x86_64`). **On Debian/Ubuntu, or when no row matches, nothing is installed and nothing fails** (`"packages" in xtrabackup_package_info` is false). `pxb` alone still pulls in `percona-release` through `is_percona_repo_required`.

### 2.6 Garbd and other install-time extras

`Install Garbd` / `Setup and start Garbd` (`main.yml:164-175`) need `garbd` in `db_features`: unreachable from the CLI. innodb_ruby, mysql_random_data_load, mydumper, connector-java, .NET (`main.yml:197-240`): unreachable (no `ansible_arguments` rows).

### 2.7 The install_only split

`main.yml:243-245` includes `setup.yaml` only when `install_only == ''`. Everything above is install. The cache-image builder runs the same inventory with `extra_install_only='1'` and `master` removed (`cmd/anydbver/cacheimage.go:107-127`, `:278`). Only `percona-server`, `percona-xtradb-cluster`, `mysql`, `mariadb` (and non-MySQL DB keywords) are cacheable; a node with `sysbench`, `percona-proxysql`, `percona-orchestrator`, `percona-xtrabackup`, `haproxy-galera` or `mydb` is never cached (`cacheimage.go:44-54`, `:112-114`).

## 3. Configure phase of the `mysql` role (`roles/mysql/tasks/setup.yaml`)

Tasks in order. "SVC" is `package_info.systemd_service` (or `mysqlrouter` with `mysql-router`), "CNF" is `package_info.cnf_file`.

### 3.1 Data directory and root password

`setup.yaml:2-13`. When `ps`, `pxc` or `mysql` (**not `mydb`**) and a password is set: `tools/create_mysql_db_with_password.sh "<password>" "<oldgrant|no>" "<SVC>"`, `creates: /root/.my.cnf`. `oldgrant` for 5.6 versions.

The script (`tools/create_mysql_db_with_password.sh:1-38`):

1. `systemctl stop SVC`, wait for no `mysqld` process, `rm -rf /var/lib/mysql/*`.
2. 5.7+: `mysqld --initialize-insecure --user=mysql` (via `eatmydata` if present). 5.6: `mysql_install_db --user=mysql`, `chown -R mysql:mysql /var/lib/mysql`.
3. Start a temporary server: `mysqld --pid-file=/var/lib/mysql/mysqld.pid --socket=/var/lib/mysql/mysqld.sock --user=mysql --loose-wsrep-provider=none --skip-networking --loose-mysql_native_password=ON --loose-log-error=/var/lib/mysql/default.err --loose-log-error-verbosity=3`, then `mysqladmin --connect-timeout=30 --wait=4 ping`.
4. 5.7+: `ALTER USER root@localhost IDENTIFIED BY '<p>'; CREATE USER root@'%' IDENTIFIED BY '<p>'; GRANT ALL PRIVILEGES ON *.* TO root@'%' WITH GRANT OPTION;`. 5.6: `SET PASSWORD … = PASSWORD('<p>'); GRANT ALL … TO root@'%' IDENTIFIED BY '<p>' WITH GRANT OPTION;`.
5. Write `/root/.my.cnf`: `[client]` and `password=<p>` (no user line). Shut down, wait.

Consequences for the end state:

- The data directory is initialized **before** the opts file is appended (3.2), so it is created with the package defaults. In 8.0+ the binary log is on by default, so `binlog.000001`/`binlog.index` (holding the anonymous `ALTER USER`/`CREATE USER`/`GRANT`) stay in `/var/lib/mysql` next to the later `mysqld-bin.*` files (observed on devpxc node0).
- `/var/lib/mysql/default.err` stays (observed).
- `auto.cnf` (server UUID), `ca.pem`, `server-*.pem`, `client-*.pem`, `private_key.pem`, `public_key.pem` are generated here, randomly per node.
- `root@localhost` and `root@'%'` use the server default plugin (`caching_sha2_password` on 8.0+, observed). The `user=` option does not rename root: it only feeds wsrep SST auth, router, GR, ProxySQL, Orchestrator and PMM.
- PS 5.5 (`ps-55` rows on el7) goes through `--initialize-insecure`, which 5.5 does not have. Likely broken; not verified.

### 3.2 Opts file

`setup.yaml:37-47`, `ps`/`pxc`/`mysql` only (**not `mydb`**). `tools/apply_mysql_conf.sh CNF /vagrant/configs/<opts-file> <cluster> <db_user> <db_password>`, `creates: /root/<basename>.applied`. The script (`tools/apply_mysql_conf.sh:8-18`) computes `SERVER_IP` from `tools/node_ip.sh` (IPv4 of the default-route interface) and `SERVER_ID` = the IP as a 32-bit integer, then **appends** the opts file to CNF with these rewrites: `server_id=` → IP integer, `report_host=` → IP, `wsrep_node_name=` → IP, `wsrep_cluster_name=` → `cluster`, `wsrep_sst_auth=` → `user:password`, `$PGDATA` → empty. It touches `/root/<basename>.applied` and writes CNF's path to `/root/mysql.conf.filename`.

Observed on PXC node0 (`/etc/my.cnf`): the package template, then an appended `[mysqld]` with `server_id=3232284674`, `report_host=192.168.192.2`, `wsrep_cluster_name=cluster1`. The template's own `server-id=1`, `wsrep_cluster_name=pxc-cluster` and `wsrep_node_name=pxc-cluster-node-1` stay above it; the later values win except `wsrep_node_name`, which `pxc8-repl-gtid.cnf` does not set, so **the first PXC node keeps `wsrep_node_name=pxc-cluster-node-1`** (observed) while joiners get their IP.

Config files (`configs/mysql/*.cnf`, `configs/mariadb/*.cnf`):

| File | Used by | Content |
|---|---|---|
| `mysql/async-repl-gtid.cnf` | default for `ps`, `mysql`, `mydb` | `bind-address=0.0.0.0`, `innodb_buffer_pool_size=512M`, `server_id`, `report_host`, `log-bin=mysqld-bin`, `enforce_gtid_consistency=ON`, `gtid_mode=ON`, `log-slave-updates`, `loose-mysql_native_password=ON` |
| `mysql/async-repl-nogtid.cnf` | `nogtid` | same without native password, `gtid_mode=0`, `enforce_gtid_consistency=0` |
| `mysql/gr.cnf` | `group-replication` | no bind-address; `binlog_checksum=NONE`, GTID on, `loose-` GR prerequisites (`transaction_write_set_extraction=XXHASH64`, TABLE repositories, WRITESET, LOGICAL_CLOCK, preserve order), `loose-mysql_native_password=ON` |
| `mysql/pxc8-repl-gtid.cnf` | default for `pxc` | `innodb_buffer_pool_size=512M`, `server_id`, `report_host`, `wsrep_cluster_name`, `log-bin=mysqld-bin`, GTID on, `log-slave-updates` |
| `mysql/pxc5657.cnf` | `pxc` 5.7 default | as above plus `wsrep_sst_method=xtrabackup-v2`, `wsrep_sst_auth=root:secret` (rewritten to `user:password`) |
| `mariadb/async-repl-gtid-row.cnf` | default for `mariadb` | `innodb_buffer_pool_size=512M`, `server_id`, `gtid_domain_id=51`, `gtid_strict_mode=1`, `log-bin=mysqld-bin`, `binlog_format=ROW`, `log-slave-updates` |
| `mariadb/galera.cnf` | `mariadb,galera` | plus `report_host`, `wsrep_node_name`, `wsrep_cluster_name`, `log-bin=mysql-bin`, `wsrep_on=ON`, `wsrep_provider=/usr/lib64/galera-4/libgalera_smm.so`, `wsrep_sst_method=rsync`, `wsrep_cluster_address="gcomm://"` |
| others (`async-repl-gtid-row`, `-utf8`, `audit`, `encryption`, `full-slow`, `perf-schema`, `mariadb/async-repl-gtid`, `mariadb/galera3`) | only through `opts-file=` | see files |

`opts-file=` takes any path under `/vagrant/configs`. PXC 5.6 gets `pxc8-repl-gtid.cnf` (the `5.7%` filter does not match 5.6), so no `wsrep_sst_auth`.

### 3.3 Router bootstrap

`setup.yaml:55-59`, when `mysql-router` and `master`:

```sh
until mysql -h M -u U -pP --connect-timeout=30 --wait -e "select 'ONLINE' from mysql_innodb_cluster_metadata.v2_this_instance;" | grep -q ONLINE; do sleep 5; done
until mysql -h M … -e "select * from performance_schema.replication_group_members;" | grep -q ONLINE; do sleep 5; done
mysqlrouter --bootstrap "U:<urlencoded P>@M:3306" --directory /etc/mysqlrouter --user mysqlrouter
```

No timeout. It waits for the metadata schema on the master and for at least one ONLINE member, not for every member. The bootstrap writes a self-contained directory (`/etc/mysqlrouter/mysqlrouter.conf`, `data/keyring`, `log/`, `run/`, `start.sh`, `stop.sh`) and creates a `mysql_router<id>_<random>` account on the cluster with a random password (nondeterministic).

On the router node, the `ps`/`mysql` server packages are installed too, the data directory is initialized (3.1, with `systemctl stop mysqlrouter`), the opts file is appended, and then SVC (`mysqlrouter`) is started (3.4): **`mysqld` is never started on the router node**. With `master=` set, 3.6 then runs async replication setup against the stopped local server; every local `mysql` call fails, the script still touches `/root/replication.configured` and exits 0 (`tools/setup_mysql_replication.sh:287-330`).

### 3.4 Start

`setup.yaml:91-96`: `systemctl start SVC` when SVC is known and `garbd` is not in `db_features`. It does **not** check `start_db`: `start-db=0` has no effect on `ps`/`pxc`/`mysql`/`mydb` (it only gates the unreachable audit task, `setup.yaml:195-198`). It does not `enable` the unit; whether the unit is enabled depends on the package preset (PXC 8.0 `mysqld`/`mysql` and `xinetd` were enabled, observed).

For the first PXC node this start bootstraps a new cluster because the package template has `wsrep_cluster_address=gcomm://` (observed on node0). A restart of node0 later bootstraps a separate cluster.

`mydb`: no data directory init, no opts file, no replication, only this start. On EL the `mysqld` unit initializes the data directory itself, leaving root with a **random temporary password** in the error log; on bookworm the `.deb` postinst decides. All `mydb` options except `version` (and `mysql-router`, `group-replication` through the package list) are therefore no-ops. `mydb,mysql-router` fails (no router packages, then `package_info['repo_url']` in `main.yml:57` and `systemctl start mysqlrouter`).

### 3.5 Group replication bootstrap

`setup.yaml:114-120`, when `replication_type == 'group'` and no `master`: module `roles/mysql/library/setup_group_replication` (`:1-66`). It waits for local `SELECT 1` (5 s, no timeout), runs `mysqlsh --js "U:<urlenc P>@<myip>" -e "dba.createCluster('<cluster>', {})"` (errors ignored), polls `dba.getCluster().status()` until it contains the cluster name (1 s, no timeout), **sleeps 10 s**, runs `cluster.rescan({interactive:false, addInstances:'auto'})` if the status says "Use cluster.rescan", and reports.

End state: single-primary InnoDB Cluster named `cluster` (default `cluster1`), primary is the node without `master`, metadata schema `mysql_innodb_cluster_metadata`, GR port 33061 (mysqlsh default), AdminAPI recovery accounts `mysql_innodb_cluster_<server_id>@'%'` with random passwords.

### 3.6 Async replication, GR join, PXC async (`tools/setup_mysql_replication.sh`)

`setup.yaml:123-130`: when `master` and (`ps`, or `pxc` without `galera`, or `mysql`) and not `garbd`: `setup_mysql_replication.sh "<gtid|nogtid|group>" M root "<P>" "<soft>" CNF SVC "<cluster>" "<channel>"`, `creates: /root/replication.configured<channel>`. The replication user is hard-coded `root` (the `user=` option is ignored), and `mysql --host M` authenticates as Unix user `root` with the password from the local `/root/.my.cnf`, so **source and replica must share the password**. `channel` (multi-source) is unreachable from the CLI. `SERVER_ID` at `:13` is computed and never used.

`has_replica_cmd` (`:89-93`) picks `REPLICA`/`SOURCE` syntax when the local client is 8.x but not 8.0 (8.4, 9.x, 26.x).

**`gtid` path, MySQL/PS** (`:241-330`):

1. Read the source's `Executed_Gtid_Set` (`SHOW MASTER STATUS` or `SHOW BINARY LOG STATUS`). **There is no wait for the source**: if it is not up yet the set is empty.
2. If empty, run `DROP VIEW IF EXISTS mysql.nonexisting_23498985` **on the source** to create one GTID, and read again. On a fresh source this is the normal path, so the source's `gtid_executed` starts with this statement.
3. `soft` matching `pxc*` (PXC 5.6/5.7/8.0/8.4): stop SVC, start `mysqld --user=mysql --wsrep-provider=none` in the background, `RESET SLAVE ALL; RESET MASTER; SET GLOBAL GTID_PURGED='<set>'` (or the REPLICA forms), shut down, `systemctl start SVC`, then `CHANGE MASTER TO … MASTER_AUTO_POSITION=1, MASTER_SSL=1; START SLAVE`.
4. Otherwise: if the source has non-system schemas, `mysqldump --host M --databases <them> | mysql`; then `RESET MASTER; SET GLOBAL GTID_PURGED='<set>'; STOP SLAVE; CHANGE MASTER TO … AUTO_POSITION=1, MASTER_SSL=1; START SLAVE`.
5. Touch `/root/replication.configured`.

PXC 9.7 has `soft == ''` (section 1), so **`pxc:9.7,master=…` without `galera` takes the non-PXC branch** with wsrep on. Likely broken; not verified.

**`nogtid` path** (`:331-333`, functions `:15-192`): writes `/tmp/leader.cnf` (source) and `/tmp/follower.cnf` (`127.0.0.1`), each with `host`, `user`, `password`. If both have `gtid_mode=ON` and the source's set is a subset: plain auto-position replication. Else if clone is allowed: install `mysql_clone.so` on both, `SET GLOBAL clone_valid_donor_list`, `CLONE INSTANCE FROM root@M:3306`, then position-based `CHANGE MASTER` from `performance_schema.clone_status` (no SSL). Else: print "Use backup" and do nothing. `/root/replication.configured` is **never touched** on this path, and `/tmp/*.cnf` with the root password stay until reboot (`/tmp` is a tmpfs).
Bug: `is_clone_allowed` (`:39-60`) requires identical `@@version` and rejects `MAJ < 8` or `MAJ == 8 && PATCH <= 17`. So **8.4.0 to 8.4.17 and 8.0.0 to 8.0.17 are treated as "no clone", and 5.7 gets no replication at all**. `ps:8.0,nogtid` works (8.0.18+); `ps:8.4,nogtid` and `ps:5.7,nogtid` end with an unconfigured replica and no error.

**`group` join** (`:395-433`): wait for `SELECT 1` on the source and locally (5 s, no timeout); poll `dba.getCluster().status()` on the source until it shows the cluster name (5 s, no timeout); take a lock by creating `/root/add-group-member` on the source over SSH with `set -o noclobber` (retry every 1 s, `ssh -i /vagrant/secret/id_rsa`); `c.addInstance('root:<P>@<myip>:3306', {recoveryMethod:'clone', label:'<myip>'})` (errors ignored); **sleep 10 s**; wait for local `SELECT 1`, then for `performance_schema.clone_status` STATE `Completed` (6 s, no timeout); rescan if requested; remove the lock. The lock file stays forever if the script dies in between, and every later joiner then spins forever. After clone the joiner's data (and root password) is the source's. `/root/replication.configured` is not touched.

### 3.7 PXC Galera join (`roles/mysql/library/galera_join`)

`setup.yaml:132-140`, when `master` and `pxc` and `galera`. The module (`:1-128`, log in `/var/log/galera_join.log`):

1. Wait up to **120 s** (1 s poll) for `SHOW STATUS LIKE 'wsrep_%'` on the donor (root via `/root/.my.cnf`) to contain `Primary` and `Synced`. Timeout fails the deploy. The donor's own install runs in parallel, and a donor busy with another joiner's SST is not `Synced`, so this timeout depends on timing.
2. If already joined (local status shows the donor IP, `Primary`, `Synced`): done.
3. Otherwise copy `ca.pem ca-key.pem client-cert.pem client-key.pem server-cert.pem server-key.pem` from the donor's `/var/lib/mysql` over SSH into `/vagrant/secret/<cluster>-ssl.tar.gz`. **`/vagrant/secret` is a bind mount of the host's config `secret/` directory** (`cmd/anydbver/anydbver.go:621`), so the archive lands on the host and is shared by every node and namespace. If SSH fails, a stale archive from an earlier cluster with the same name is extracted instead (observed: `~/.config/anydbver/secret/cluster1-ssl.tar.gz` exists on the host).
4. `systemctl stop SVC`, wait, `rm -rf /var/lib/mysql/grastate.dat`, extract the archive over `/`, append `[mysqld] wsrep_cluster_name=<cluster>`, `wsrep_node_name=<myip>`, `wsrep_cluster_address="gcomm://<donor>"` to CNF.
5. Loop up to 300 s, 5 s step: ping, and `systemctl start SVC` if no `mysqld` runs. SST (xtrabackup-v2 for 5.7, built-in clone-based SST for 8.x) replaces the data directory. Success requires the "joined" check.

There is no lock between joiners (unlike MariaDB and GR). End state on a joiner (observed): `wsrep_node_name=<ip>`, `wsrep_cluster_address=gcomm://<donor>`, `mysql.pxc.sst.user@localhost` left behind (random password), donor's certificates in `/var/lib/mysql`. The donor keeps `gcomm://`.

The Debian `create_grastate_dat.sh` task (`setup.yaml:49-53`) and the PXC 5.6 `/etc/mysql/my.cnf` override for stretch/bionic (`setup.yaml:15-35`) are unreachable: there are no Debian PXC rows.

### 3.8 LDAP (`ldap-master`)

`user_security` runs before the `mysql` role (`playbook.yml:382-385`). `ldap-master:nodeN` sets `extra_ldap_server_ip`; on EL `tools/setup_ldap_client.sh` installs `openssh-server openldap-clients nss-pam-ldapd authconfig`, runs `authconfig --enableldap --enableldapauth --ldapserver=ldap://<ip> --ldapbasedn="dc=percona,dc=local" --enablemkhomedir --update`, appends `tls_reqcert allow` to `/etc/nslcd.conf`, restarts `nslcd` and `sshd` (`roles/user_security/tasks/setup.yaml:19-23`; Debian variant `:25-29`). Details belong to `05-mongodb-and-others.md`.

MySQL side (`setup.yaml:142-154`, `ps` or `pxc` only, so `mysql`/`mariadb` ignore `ldap-master`): write `/etc/pam.d/mysqld` (`auth required pam_ldap.so`, `account required pam_ldap.so`), then `tools/setup_ldap_mysql.sh` (`:1-29`) with type `pam` (the `ldap_simple` branch with a hard-coded server `10.76.129.84` needs `db_features=ldap_simple`, unreachable): `INSTALL PLUGIN auth_pam SONAME 'auth_pam.so'; CREATE USER dba@'%' IDENTIFIED WITH auth_pam; GRANT ALL PRIVILEGES ON *.* TO dba@'%'`. The user name is hard-coded `dba` (`$1` is unused). Touches `/root/mysql-ldap.applied`. There is no wait for the LDAP node; `pam_ldap` is only consulted at login time.

### 3.9 `kerberos-server` on `percona-server`

The option sets `extra_kerberos_samba_ip`, which only the `mongodb` and `postgresql` roles read (`roles/mongodb/tasks/setup.yaml:92-94`, `roles/postgresql/tasks/setup.yaml:68-70`). **On `percona-server` it is a silent no-op**: nothing in `roles/mysql` reads it, and the playbook's "unhandled extra var" check passes because `playbook.yml:148` reads the variable. The brief's "kerberos-server (ps) → GSSAPI auth" row is not implemented in anydbver.

### 3.10 Clustercheck

`setup.yaml:174-193`, `pxc` with `clustercheck`: `mysql -e "create user if not exists clustercheckuser@localhost identified by 'clustercheckpassword!'"` (replicates through Galera), install `xinetd`, copy `roles/haproxy/files/mysqlchk` to `/etc/xinetd.d/mysqlchk` **only for versions starting with `8.`** (port 9200, `user=nobody`, `server=/usr/bin/clustercheck`, no args so the script defaults apply, `only_from=0.0.0.0/0`), restart and enable `xinetd`. PXC 5.7 relies on its package's own xinetd file. **PXC 9.7 gets no `mysqlchk` file**, so nothing answers on 9200.

### 3.11 RocksDB, audit, Vault, Samba, connector

- `rocksdb` (`ps` only): install `rocksdb_packages`, then `ps-admin --enable-rocksdb -uroot -u<db_user> -p<db_password>` (`setup.yaml:200-203`, note the doubled `-u`, no `creates:` guard).
- Audit (`setup.yaml:195-198`), Vault keyring (`:61-65`), Samba AD (`:156-159`), connector-java (`:161-172`), sample DBs (`:98-112`), NDB (`:75-89`): unreachable from the CLI.

### 3.12 ProxySQL configuration (`percona-proxysql`)

Install: `percona-release enable proxysql` then `proxysql2-<v>.<dist>.x86_64` and `which` (2.4). Start: SVC falls back to `os[dist][soft].systemd_service` = `proxysql` (`setup.yaml:96`). Then, with `master`:

- `replication_type` is `''` on a dedicated ProxySQL node (the keyword has no `galera`/`group` option), so **only `tools/setup_proxysql_repl.sh` is reachable** (`setup.yaml:205-208`). `setup_proxysql_pxc.sh` (`:215-218`) and `setup_proxysql_group.sh` (`:220-223`) run only if another keyword on the same node sets `extra_replication_type`; `setup_proxysql_galera.sh` and `setup_proxysql_cluster.sh` need `proxysql_version`/`proxysql_ip`, unreachable.
- `setup_proxysql_repl.sh M U P` (`:1-60`): `yum install -y mysql` if `/usr/bin/mysql` is missing (on el8 that is the AppStream `mysql` 8.0 client, because the module is only disabled for DB keywords); on the source: `GRANT REPLICATION CLIENT … TO repl@'%' IDENTIFIED BY` (5.7 form) then `CREATE USER repl@'%' IDENTIFIED WITH mysql_native_password BY '<P>'; GRANT REPLICATION CLIENT` (8.0 form; fails on 9.x where `mysql_native_password` is gone). Admin on `127.0.0.1:6032` as `admin/admin`: `mysql-monitor_username='repl'`, password `<P>`; `mysql_users` row (`U`, `P`, default hostgroup 1); `mysql_replication_hostgroups (1,2)`; source in hostgroup 1; every host in the source's `SHOW SLAVE HOSTS` set `read_only=1` **on that replica** and added to hostgroup 2; query rules `^SELECT .*`→2, `^SELECT .* FOR UPDATE`→1; `admin-admin_credentials="admin:admin;radmin:radmin"`, `admin-cluster_username/password=radmin`, check interval 200 ms, status frequency 100, save-to-disk on; everything `LOAD … TO RUNTIME` and `SAVE … TO DISK` (`/var/lib/proxysql/proxysql.db`).
- No wait for the source and no `set -e`: if the source is not ready, users and the `repl` account are missing. Replicas that have not connected yet are not in hostgroup 2. End state depends on timing.

### 3.13 Orchestrator (`percona-orchestrator`)

`setup.yaml:67-73`: `sed` `MySQLTopologyUser`/`MySQLTopologyPassword` in `/usr/local/orchestrator/orchestrator-sample-sqlite.conf.json` into `/usr/local/orchestrator/orchestrator.conf.json` (SQLite backend, HTTP on 3000 from the sample). Start `orchestrator` (`setup.yaml:91-96`). Then `until orchestrator-client -c discover -i <M>:3306; do sleep 5; done` (`setup.yaml:230-233`), **no timeout; without `master=` this is `-i :3306` and loops until the playbook timeout**. Discovery of replicas is left to Orchestrator itself (via `report_host`).

### 3.14 PMM, S3 SQL

- `pmm-admin add mysql --query-source=slowlog --username=U --password=P` for `ps`/`pxc` only (`setup.yaml:235-255`). `mysql` and `mydb` nodes are not added; MariaDB has its own task (section 5). Details in `05-mongodb-and-others.md`.
- `sql=<url>` (`ps`, `mysql`, `pxc`): `library/load_sql_from_s3` waits for local `SELECT 1` (5 s, no timeout), downloads with a SigV4 signed GET written in Python (TLS verification off, region `us-east-1`) and pipes into `mysql` (`setup.yaml:258-262`, `library/load_sql_from_s3:1-64`). `nodeN` in the URL is not rewritten (only `extra_minio_url`/`extra_pbm_s3_url` are, `anydbver.go:1385`). On a router node the wait never ends (no local server).

## 4. Summary per keyword and option

| Keyword / option | Install | Configure | End state highlights |
|---|---|---|---|
| `percona-server` | percona-release, `percona-release enable ps-XX`, `pdps-8.0` for 8.0, module disable el8, row packages | 3.1, 3.2, 3.4 | root@localhost and root@'%' with the password, `/root/.my.cnf`, CNF with appended opts, `mysqld` running, port 3306 (+33060 X) |
| `,master=` | | 3.6 gtid | replica of M with auto-position and SSL, source has the `DROP VIEW` GTID |
| `,nogtid` | | 3.6 nogtid | clone + position replication on 8.0.18+ and 9.x; nothing on 5.7 and 8.4.0-8.4.17 |
| `,group-replication` | + `mysql_shell_packages` | 3.5 or 3.6 group | InnoDB Cluster, clone recovery |
| `,mysql-router` | + `mysql_router_packages` | 3.3 | `mysqlrouter` running on 6446/6447 (and X ports), `mysqld` installed and stopped |
| `,rocksdb` | + `rocksdb_packages` | 3.11 | RocksDB enabled by `ps-admin` |
| `,kerberos-server=` | | none | no-op (3.9) |
| `,sql=` | | 3.14 | data loaded |
| `,start-db=0` | | none | ignored, server still started |
| `mysql` | Oracle repo RPM, stream switch, module disable el8 | same as PS | community server; `mysql:9.7,mysql-router` gets an empty router package list (behaviour of `yum` with `['']` unverified), then `systemctl start mysqlrouter` fails |
| `mydb` | direct URLs | 3.4 only | server started with package-default data dir and password |
| `percona-xtradb-cluster` | `pxc-XX`, `pdps-8.0` for 8.0, `pxb-24` for 5.7 | 3.1, 3.2, 3.4 | single-node bootstrapped cluster |
| `,galera,master=` | | 3.7 | joined, donor's SSL files |
| `,master=` (no `galera`) | | 3.6 gtid PXC branch | async replica between two clusters |
| `,clustercheck` | xinetd | 3.10 | 9200 answers on 8.x |
| `mariadb` | section 5 | section 5 | |
| `percona-xtrabackup` | 2.5 | none | package on EL, nothing on Debian/Ubuntu |
| `percona-proxysql` | 2.4 | 3.12 | 6032/6033, hostgroups 1/2 |
| `percona-orchestrator` | 2.4 + EPEL + pdps-8.0 | 3.13 | HTTP 3000, M discovered |
| `sysbench` | section 6 | section 6 | `/usr/local/bin/run_sysbench.sh` only with `oltprw` |
| `haproxy-galera`, `percona-haproxy` | section 7 | section 7 | 3306 and stats 8404 |

## 5. MariaDB (`roles/mariadb`)

Row: `select * from mariadb_version where version like '<v>%' and os=… and arch=…` with the same ordering (`roles/mariadb/vars/main.yml:13`). EL only (el7, el8, el9).

Install (`roles/mariadb/tasks/main.yml`):

1. EL: write `/etc/yum.repos.d/MariaDB.repo` with `baseurl=https://archive.mariadb.org/mariadb-<ver without -build>/yum/<centos|rhel><major>-<amd64|arch>`, `gpgkey=https://yum.mariadb.org/RPM-GPG-KEY-MariaDB`, `gpgcheck=1`, `module_hotfixes=1` (`:10-24`).
2. el7: `epel-release` (`:26-30`).
3. EL: `yum` each URL of `packages` (`MariaDB-common`, `-shared`, `-client`, `-server` from `archive.mariadb.org`), GPG off (`:32-38`). Dependencies such as `galera-4` come from the repo above.
4. Debian/Ubuntu (`:40-79`): `gnupg2`, `perl`, the MariaDB signing key, a hard-coded `deb … mirrors.ukfast.co.uk/sites/mariadb/repo/10.5/ubuntu focal main` line, and `.deb` URLs from `package_description.yaml` (focal/xenial only, MariaDB 10.5 paths). No version rows exist for Debian/Ubuntu, so this branch fails before it (no `package_info`) or installs a fixed 10.5 on focal.
5. PMM client and `pmm-admin config` inside the MariaDB role, before the split, using `os[dist].pmm_client` (el7, el8, focal only) (`:81-102`). Also covered by the generic pmm-client tasks later.

The variables `mariadb_rpms`, `mariadb_archived_rpm`, `mariadb_galera_rpm` and friends (`vars/main.yml:20-52`) are dead code: nothing reads them.

Configure: `roles/mariadb/tasks/setup.yaml` is included only when `install_only == ''` (`main.yml:103-105`), so a cache image holds packages only. Order (`setup.yaml:1-40`): apply opts (`apply_mysql_conf.sh` into `/etc/my.cnf.d/zz_mysqld.cnf`, `:1-11`), create data dir (`create_mysql_db_with_password.sh … oldgrant mariadb`, so `mysql_install_db`, `SET PASSWORD`, `GRANT … IDENTIFIED BY`, `:13-21`), start `mariadb` only if `start_db == '1'` (`:23-27`), replication if `master` (`:29-33`, `creates: /root/replication.configured`), `pmm-admin add mysql` (`:35-40`). Unlike the `mysql` role, MariaDB applies the opts file **before** initializing the data directory, and it honours `start-db`.

Replication (`tools/setup_mysql_replication.sh:194-239`, `soft=mariadb_server`):

- `gtid` (default): read the source's `gtid_current_pos` without waiting; if it equals the local one, `STOP SLAVE; RESET SLAVE ALL; SET GLOBAL gtid_slave_pos='<pos>'; CHANGE MASTER TO … MASTER_USE_GTID=slave_pos; START SLAVE`; else also `RESET MASTER` first. If the local node is a Galera member it restarts mysqld with `--wsrep-provider=none` around this. Touches `/root/replication.configured`.
- `galera` (`:336-373`): stop `mariadb`, `rm -rf /var/lib/mysql/*`, take the `/root/add-galera-member` lock on the source over SSH (noclobber, 1 s retry, no timeout), wait for the source to answer and be `Synced` (5 s, no timeout), copy the source's `*.pem` (MariaDB does not create them: `tar` fails silently), append `wsrep_cluster_name`, `wsrep_node_name=<myip>`, `wsrep_cluster_address="gcomm://<M>"` to CNF, run `mysqld --user=mysql` in the background for the rsync SST, ping (5 s), shut down, `systemctl start mariadb`, ping (4 s), release the lock.
- `nogtid`: the MariaDB branch handles only `gtid`, so nothing is configured, and `async-repl-nogtid.cnf` contains `gtid_mode=0`, which MariaDB rejects at start. **`mariadb,nogtid` fails to start.**
- `group-replication`: `gr.cnf` has non-`loose` `gtid_mode=ON`; MariaDB fails to start. **`mariadb,group-replication` is broken.**
- `mysql-router`: includes the `mysql` role with an empty `package_info`, which fails at `main.yml:57`. **`mariadb,mysql-router` is broken.**

Galera first node: `galera.cnf` has `wsrep_cluster_address="gcomm://"`, so `systemctl start mariadb` bootstraps a new cluster. `ldap-master`, `sql=` and `clustercheck` do not apply to MariaDB.

## 6. Sysbench (`roles/benchmarks/tasks/main.yml`)

1. `percona-release enable sysbench`, creates `/root/sysbench.enabled` (`:3-10`).
2. Install `os[dist].sysbench.install_packages` (`:12-25`): el7 `Percona-Server-client-56` plus `sysbench-<v>.el7.x86_64`, el8 `sysbench-<v>.el8.x86_64`, focal `sysbench=<v>.focal`. **el9, el10, jammy, noble, bookworm: undefined key, the deploy fails.**
3. Only with `oltprw` (`db_features` contains `sysbench_oltp_read_write`) and a password: `tools/setup_sysbench.sh mysql <target ip> <P> <port>`, `creates: /usr/local/bin/run_sysbench.sh` (`:27-37`). **Without `oltprw`, `mysql=` and `port=` do nothing and no script is written** (test 20).

`setup_sysbench.sh` MySQL branch (`:36-67`): `until mysql -u root -p<P> -h <ip> --port=<port|3306> -e 'select 1'; do sleep 1; done` (no timeout; **on el8 the node has no `mysql` client unless a DB keyword is also on it, so this loops until the playbook timeout**), `create database sbtest`, `sysbench --db-driver=mysql --table-size=100000 --tables=$CONCURRENCY --threads=$CONCURRENCY --mysql-host=<ip> --mysql-user=root --mysql-password=<P> [--mysql-port=<port>] --mysql-db=sbtest --report-interval=2 /usr/share/sysbench/oltp_read_write.lua prepare`, then write `/usr/local/bin/run_sysbench.sh` (mode `+x`) with the same arguments plus `--time=60` and `run`. `CONCURRENCY` is `grep -c ^processor /proc/cpuinfo`, the **host's** CPU count, so the table count and the script content depend on the host. The user is hard-coded `root` (`user=` is ignored). `sysbench_oltp_ro.sh` is not referenced.

## 7. HAProxy for Galera (`roles/haproxy`)

Included when `haproxy-galera` (or `-pg`/`-patroni`) is set (`playbook.yml:387-390`).

- `percona-haproxy` absent: `package: haproxy` from the OS repos (`roles/haproxy/tasks/main.yml:10-14`), for example 1.8 on el8.
- `percona-haproxy:<v>[,repo=<r>]`: `percona-release enable <r>|pdpxc-97-lts (3.x)|pdpxc-84-lts (with haproxy-galera)|ppg-17 release` (plus `apt-get update` on Debian), then `percona-haproxy-<v>*` (EL) or `percona-haproxy=*<v>*` (Debian), or `percona-haproxy` for `latest` (`:16-39`). **`percona-haproxy` on a node without a `haproxy-*` keyword installs only `percona-release`** (the role is not included).
- Template `roles/haproxy/templates/haproxy.galera.cfg.j2` to `/etc/haproxy/haproxy.cfg`: `maxconn 4096`, TCP defaults (retries 3, redispatch, timeouts 5s/30m/30m/5s), stats frontend `*:8404` `/stats`, `listen mysql-cluster` on `*:3306`, `balance roundrobin`, `option httpchk`, `http-check expect status 200`, `default-server inter 3s fall 3 rise 2 on-marked-down shutdown-sessions`, and `server db<i> <host>:3306 check port 9200` for each comma item of `extra_haproxy_galera` (`roles/haproxy/vars/main.yml:3`).
- `systemctl restart` and `enable haproxy`, log `haproxy -v` (`:41-59`). `roles/haproxy/files/ulimit.conf` is unused.

The hosts stay as `node1`, `node2` (section 1). They resolve because Docker's embedded DNS includes the container hostname in the network's DNS names (`docker inspect` shows `DNSNames: [devpxc-zelmar-node0, <id>, node0]` on Docker 29.0.1). This is a Docker behaviour, not something anydbver sets up; dbLaunch must keep `--hostname nodeN` on a user-defined network or write the same names. HAProxy does not wait for backends; health comes from clustercheck on 9200 (section 3.10), so PXC nodes without `clustercheck`, PXC 9.7 and MariaDB nodes stay DOWN.

## 8. OS support matrix (MySQL family)

| Keyword | el7 | el8 | el9 | el10 | focal | jammy/noble/bookworm | aarch64 |
|---|---|---|---|---|---|---|---|
| `percona-server` | 5.5-8.0 | 5.7-9.7 | 5.7-9.7 | 8.0-9.7 | 8.0.37 only | 8.0.37 only | el8/9/10 from 8.0.33 |
| `mysql` | 5.6-8.0 | 8.0-26.x | 8.0-26.x | no | no | no | el8/9 |
| `mydb` | no | no | 8.4.3 | no | no | bookworm 8.4.3 | no |
| `percona-xtradb-cluster` | 5.6-8.0 | 5.7-9.7 | 5.7-9.7 | 8.4, 9.7 | no | no | el8/9/10 (8.0.46+) |
| `mariadb` | 10.1-10.9 | 10.10-13.1 | 10.11-13.1 | no | broken (fixed 10.5) | no | el7/8/9 |
| `percona-xtrabackup` | yes | yes | yes | yes | silently nothing | silently nothing | some |
| `percona-proxysql` | yes | yes | fails | fails | fails | fails | no |
| `percona-orchestrator` | yes | yes | yes | fails | fails | fails | no |
| `sysbench` | yes | yes | fails | fails | yes | fails | no |
| GR (`group-replication`) | PS 8.0, MySQL 8.0 | yes | yes | yes | no shell package | no shell package | |
| SUSE | everything fails early (`playbook.yml:274-282`) |

## 9. Bugs, dead code and surprises (summary)

1. `mydb` row query uses `percona_server_version` (`roles/mysql/vars/main.yml:18`).
2. `mydb` gets no password, no opts file, no replication (`setup.yaml:3-10`, `:38`, `:126` omit it); most `mydb` options are no-ops.
3. `kerberos-server` on `percona-server` is a no-op (3.9).
4. `start-db` is ignored by the `mysql` role (`setup.yaml:91-96`).
5. `nogtid` clone check rejects 8.4.0-8.4.17, 8.0.0-8.0.17 and 5.x (`setup_mysql_replication.sh:51-57`); nogtid never marks itself configured.
6. `soft` has no value for PS 8.4/9.7 and PXC 9.7 (`playbook.yml:195-220`); PXC 9.7 async replication takes the non-PXC branch.
7. Async GTID replication and ProxySQL setup never wait for the source; outcome depends on timing (`setup_mysql_replication.sh:241-254`, `setup_proxysql_repl.sh:7-41`).
8. `galera_join` waits only 120 s for the donor and has no joiner lock (`galera_join:21-41`).
9. PXC SSL archive is written to the host-shared `/vagrant/secret` and may be reused from another cluster (`galera_join:58-80`, `anydbver.go:621`).
10. First PXC node keeps `wsrep_node_name=pxc-cluster-node-1` and `gcomm://` (observed).
11. The MariaDB Galera join is not idempotent: `galera` never touches `/root/replication.configured`, so a rerun (`--keep`) wipes and re-joins the node (`setup_mysql_replication.sh:336-373`, `roles/mariadb/tasks/setup.yaml:29-33`).
12. `mariadb` with `nogtid`, `group-replication` or `mysql-router` cannot work (section 5).
13. `percona-orchestrator` without `master` loops forever (`setup.yaml:233`).
14. `sysbench,oltprw` without a MySQL client on the node loops forever; without `oltprw` it only installs the package (section 6).
15. `percona-proxysql` galera/group scripts unreachable from a dedicated ProxySQL node; `repl` monitor user cannot be created on 9.x.
16. `clustercheck` on PXC 9.7 writes no xinetd service (`setup.yaml:185`).
17. `mysql-router` on a DB node leaves `mysqld` stopped and still runs (failing) async replication setup that reports success.
18. `percona-xtrabackup` on Debian/Ubuntu installs nothing without an error.
19. `latest` for `percona-proxysql`, `percona-orchestrator` and `sysbench` means the DB default, not the newest row.
20. Last-wins collisions of shared `extra_*` variables across keywords on one node (section 1).
21. Unreachable branches: garbd, audit, Vault, Samba AD, NDB, sample DBs, connector-java/.NET, mydumper, innodb_ruby, random-data-load, non-Percona ProxySQL and Orchestrator, ProxySQL cluster, multi-source `channel`, debug/tests/development packages, `ldap_simple`, `pmm_perfschema`, Debian PXC tasks, MariaDB `mariadb_*_rpm` vars.

Values that are random or depend on timing: server UUID (`auto.cnf`), SSL and RSA key files (per node, except PXC joiners which copy the donor's), AdminAPI and router account passwords, `mysql.pxc.sst.user` password, Galera UUIDs, `server_id`/`report_host`/`wsrep_node_name` (from the container IP, so from container creation order), sysbench table count (host CPUs), ProxySQL hostgroup 2 membership, whether the source had GTIDs when the replica read them.

## 10. Speed notes

Slow steps today:

- Repository setup: `percona-release` RPM/deb downloaded on every node, several `percona-release enable` calls, Oracle repo RPM, `dnf config-manager`, `dnf module disable` (each one refreshes metadata).
- Package installs: the largest cost. MariaDB, MyDB and Debian PS install from direct URLs, fetched per node. MySQL Shell for GR comes from `cdn.mysql.com` URLs.
- Data directory initialization (`--initialize-insecure` plus a temporary server, then a second start), a few seconds to tens of seconds.
- Fixed sleeps: GR bootstrap 10 s, GR join 10 s per joiner, all polling loops at 5 s (router, GR, replication readiness, orchestrator, S3 SQL), galera_join 1 s and 5 s.
- Serialized joins: GR joiners take an SSH lock on the primary and clone one at a time; MariaDB Galera joiners take a lock; PXC joiners serialize through the donor's `Synced` state.
- SST/clone: full copy per joiner.
- `sysbench prepare`: 100,000 rows per table times the host CPU count.

What can move into an image (build time, cacheable by OS, version and package set):

- Repo files and enabled streams, `percona-release` with the `aarch64` patch, EPEL, `dnf module disable mysql`, every package (server, shell, router, rocksdb, xtrabackup, proxysql, orchestrator, sysbench, haproxy, xinetd, OS `mysql` client for ProxySQL), `/vagrant/tools` and `/vagrant/configs`.
- The package-default config files before anydbver's append.

What must stay at configure time:

- Anything with the node IP: `server_id`, `report_host`, `wsrep_node_name`, `wsrep_cluster_address`, ProxySQL/HAProxy/Orchestrator/router targets.
- Data directory initialization, unless the image removes `auto.cnf` and the generated certificates and keys afterwards; otherwise every node shares one server UUID and one CA, which breaks GR and async replication. The password (from the CLI) is also configure time.
- All cross-node steps in section "Cross-node integrations".

A faster engine can replace fixed sleeps with event polling (for example `performance_schema.clone_status`, `replication_group_members`) and drop the SSH-based locks by coordinating joins from the host, as long as the final state is the same.

## Contract items

1. Node with `ps`/`pxc`/`mysql` (5.7+): `root@localhost` and `root@'%'` exist with the deploy password and `ALL PRIVILEGES … WITH GRANT OPTION` on `root@'%'`; `/root/.my.cnf` is exactly `[client]\npassword=<p>\n` (`tools/create_mysql_db_with_password.sh:30-35`).
2. CNF (row `cnf_file`) ends with the opts file content, `server_id` = node IPv4 as integer, `report_host` = node IP, `wsrep_cluster_name` = `cluster` option (`tools/apply_mysql_conf.sh:8-16`).
3. `/root/<opts basename>.applied` and `/root/mysql.conf.filename` (containing CNF path) exist (`apply_mysql_conf.sh:17-18`).
4. `/var/lib/mysql/default.err` exists; on 8.0+ `binlog.000001` and `binlog.index` exist next to `mysqld-bin.*` (`create_mysql_db_with_password.sh:26-27`, observed).
5. The DB unit from the row (`mysqld`, `mysql`, `mariadb`) is active after deploy, even with `start-db=0`, for `ps`/`pxc`/`mysql`/`mydb` (`roles/mysql/tasks/setup.yaml:91-96`).
6. Replica with `master=` (gtid): `Replica_IO_Running`/`SQL_Running` yes, `Auto_Position=1`, `SSL_Allowed=Yes`, `Source_User=root`; `/root/replication.configured` exists (`setup_mysql_replication.sh:241-330`).
7. Fresh async source: `gtid_executed` contains a transaction for `DROP VIEW IF EXISTS mysql.nonexisting_23498985` (`setup_mysql_replication.sh:247-254`).
8. `nogtid` replica on 8.0.18+/9.x: position-based replication after clone, no `/root/replication.configured`, `/tmp/leader.cnf` and `/tmp/follower.cnf` present; on 5.7 and 8.4.0-8.4.17 no replication (`setup_mysql_replication.sh:39-60`, `:166-192`).
9. GR: `dba.getCluster('<cluster>').status()` lists every node ONLINE, single primary on the node without `master`, member labels = IPs (`setup_group_replication:41`, `setup_mysql_replication.sh:417-418`).
10. GR node has the shell package from `mysql_shell_packages`; a node without `group-replication` does not (`roles/mysql/tasks/main.yml:151`).
11. Router node: `mysqlrouter` active, `/etc/mysqlrouter/mysqlrouter.conf` produced by `--bootstrap … --directory /etc/mysqlrouter --user mysqlrouter`, ports 6446/6447 open, `mysqld` installed but inactive, `/root/.my.cnf` present (`setup.yaml:55-59`, `:91-96`).
12. PXC first node: `wsrep_cluster_address=gcomm://`, `wsrep_node_name` from the package template (observed `pxc-cluster-node-1` on 8.0); joiner: appended `[mysqld]` block with `wsrep_cluster_name`, `wsrep_node_name=<ip>`, `wsrep_cluster_address="gcomm://<donor ip>"`, `/var/log/galera_join.log`, donor's `ca.pem`/`server-cert.pem` (same fingerprint as donor) (`galera_join:58-87`).
13. `wsrep_cluster_size` equals the number of `galera` members plus the first node (observed 3).
14. Host side: `<config>/secret/<cluster>-ssl.tar.gz` exists after a PXC Galera join (`galera_join:59-71`).
15. `clustercheck` on PXC 8.x: `clustercheckuser@localhost` exists, `xinetd` enabled and active, `/etc/xinetd.d/mysqlchk` byte-identical to `roles/haproxy/files/mysqlchk`, `curl :9200` returns 200 on a Synced node (`setup.yaml:174-193`).
16. `ldap-master` on `ps`/`pxc`: `/etc/pam.d/mysqld` with the two `pam_ldap.so` lines, plugin `auth_pam` active, user `dba@'%'` `IDENTIFIED WITH auth_pam` with ALL, `/root/mysql-ldap.applied` (`setup.yaml:142-154`, `tools/setup_ldap_mysql.sh:21-29`).
17. `kerberos-server=` on `ps` changes nothing on the node (`roles/mysql` has no reference).
18. MariaDB: `/etc/yum.repos.d/MariaDB.repo` with the archive baseurl and `module_hotfixes=1`; CNF `/etc/my.cnf.d/zz_mysqld.cnf`; `root@'%'` via `GRANT … IDENTIFIED BY`; replica uses `Using_Gtid=Slave_Pos` (`roles/mariadb/tasks/main.yml:10-24`, `setup_mysql_replication.sh:194-239`).
19. MariaDB Galera joiner: `wsrep_cluster_address="gcomm://<M>"`, `wsrep_node_name=<ip>` appended; no `/root/add-galera-member` left on the source (`setup_mysql_replication.sh:336-373`).
20. `pxb`: on EL the single package of the row is installed and `pxb-XX` repo enabled; on Debian/Ubuntu nothing (`roles/mysql/tasks/main.yml:177-195`).
21. ProxySQL node: `proxysql` active; admin `admin:admin` and `radmin:radmin` on 6032; `mysql_users` has `<user>` default hostgroup 1; `mysql_replication_hostgroups` row (1,2); source in hostgroup 1; replicas known at setup time in hostgroup 2 and `read_only=1` on them; two query rules; `repl@'%'` on the source with `REPLICATION CLIENT` (`tools/setup_proxysql_repl.sh`).
22. Orchestrator node: `/usr/local/orchestrator/orchestrator.conf.json` = sample with topology user/password replaced; `orchestrator` active on 3000; `orchestrator-client -c clusters` shows the source (`setup.yaml:67-73`, `:230-233`).
23. `sysbench,oltprw`: schema `sbtest` on the target with `<nCPU>` tables of 100,000 rows; `/usr/local/bin/run_sysbench.sh` executable with the exact template; without `oltprw` the file does not exist (`roles/benchmarks/tasks/main.yml:27-37`, `tools/setup_sysbench.sh:36-67`).
24. `haproxy-galera`: `/etc/haproxy/haproxy.cfg` rendered from `haproxy.galera.cfg.j2` with `server dbN <name as typed>:3306 check port 9200`, `haproxy` enabled and active, stats on 8404 (`roles/haproxy/tasks/main.yml:41-50`).
25. `percona-haproxy` with a `haproxy-*` keyword: `percona-haproxy` package from the chosen repo instead of the OS `haproxy` (`roles/haproxy/tasks/main.yml:16-39`).
26. Every node with these keywords has `/vagrant/tools`, `/vagrant/configs`, `/vagrant/secret` (bind mount), `/vagrant/Docker/tools` (`common/tasks/copy_files.yaml:1-6`, `anydbver.go:621`).
27. el8 nodes with `ps`/`pxc`/`mysql`/`mysql-router`: the `mysql` dnf module is disabled (`roles/mysql/tasks/main.yml:113-116`).
28. `percona-release` installed (EL: with `aarch64` in `SUPPORTED_ARCHS`) on nodes with `ps`, `pxc`, `pxb`, `sysbench`, `percona-proxysql`, `percona-orchestrator`, `percona-haproxy`; not on `mysql`/`mydb`/`mariadb`-only nodes (`playbook.yml:176-194`, `:334-364`).

## Cross-node integrations

| From (keyword, option) | To | What is wired | How it waits |
|---|---|---|---|
| `ps`/`mysql` `master=` | async source | GTID auto-position replication over SSL as root, dump of user schemas first | none (reads source once) |
| `ps`/`mysql` `nogtid,master=` | async source | clone then position replication | `SELECT 1` loops, 5 s, no timeout |
| `pxc` `master=` (no `galera`) | PXC node of another cluster | async GTID replication, local restart without wsrep | none |
| `pxc` `galera,master=` | donor PXC node | SST join, donor certificates over SSH | donor Primary+Synced, 1 s, 120 s timeout; local start 300 s |
| `ps`/`mysql` `group-replication` (no master) | itself | `dba.createCluster` | local `SELECT 1` 5 s; status 1 s; fixed 10 s |
| `ps`/`mysql` `group-replication,master=` | GR primary | `addInstance` with clone | source and local `SELECT 1` 5 s, cluster visible 5 s, SSH lock 1 s, fixed 10 s, clone Completed 6 s; no timeouts |
| `ps`/`mysql` `mysql-router,master=` | GR primary | `mysqlrouter --bootstrap` | metadata ONLINE 5 s, GR member ONLINE 5 s, no timeout |
| `mariadb` `master=` | MariaDB source | `MASTER_USE_GTID=slave_pos` replication | none |
| `mariadb` `galera,master=` | MariaDB Galera node | rsync SST join | SSH lock 1 s, source ready 5 s, Synced 5 s, no timeouts |
| `percona-proxysql` `master=` | async source and its replicas | `repl` user, replication hostgroups, `read_only=1` on replicas | none |
| `percona-orchestrator` `master=` | source | `orchestrator-client -c discover` | 5 s retry, no timeout |
| `sysbench` `mysql=`,`port=`,`oltprw` | MySQL node or router port | `sbtest` prepare and run script | `select 1`, 1 s, no timeout |
| `haproxy-galera:<nodes>` | PXC nodes with `clustercheck` | backends on 3306, checks on 9200 | none (HAProxy health checks) |
| `percona-haproxy` | same node's `haproxy-*` | package swap | none |
| `ldap-master:<node>` (with `ps`/`pxc`) | `ldap` node | nslcd/pam_ldap client, `auth_pam` user `dba` | none |
| `kerberos-server=` on `ps` | `kerberos` node | nothing (no-op) | none |
| `pmm-client` `server=` (with `ps`/`pxc`/`mariadb`) | PMM server | `pmm-admin add mysql` (not for `mysql`, `mydb`) | see `05-mongodb-and-others.md` |
| `sql=` on `ps`/`mysql`/`pxc` | S3/MinIO URL | SQL load | local `SELECT 1`, 5 s, no timeout |

## Open questions

1. Bugs that change the end state (sections 9.1 to 9.17): must dbLaunch reproduce them (for example a `ps:8.4,nogtid` replica left unconfigured, `kerberos-server` no-op, `mydb` with a random root password), or may it fix them? Rule 1 says identical; several of these are plain failures or hangs that no user can rely on.
2. Timing-dependent outcomes (ProxySQL hostgroup 2, async replication when the source is late, the 120 s donor timeout): should the contract fix the "everything was ready" outcome, which is what a user gets in the common case?
3. anydbver cache images are built from the same inventory with `install_only=1`; the `mysql` and `mariadb` roles keep all configure steps after the split, so cached and uncached deploys should end identical. Should the harness compare against both?
4. `/vagrant/secret/<cluster>-ssl.tar.gz` on the host: is this file part of the shared host-state contract, given that a stale copy can be picked up by later clusters?
5. `haproxy-galera` host names rely on Docker adding the container hostname to `DNSNames`. Which Docker versions must dbLaunch support, and should it write IPs (as for `haproxy-pg`) if the names do not resolve?
6. `mysql:9.7,mysql-router` gets an empty router package list: does `yum`/`dnf` through Ansible fail on `['']` or skip it? Needs a live run (not allowed in this phase).
7. Does Percona's `proxysql2` RPM pull in a `mysql` client, or does `setup_proxysql_repl.sh` install AppStream `mysql` on el8? Needs a live ProxySQL node to confirm the package list.
8. PS 5.5 on el7 (`ps-55` rows) through `--initialize-insecure`: does it deploy at all today?
9. Unreachable code (garbd, audit, Vault, NDB, `ldap_simple`, non-Percona ProxySQL/Orchestrator): confirm it is out of scope, since no CLI input reaches it.
