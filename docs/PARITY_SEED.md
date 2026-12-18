# Parity seed inventory

Generated from `anydbver_version.db` (anydbver DB version 0.1.58, the `general_version` row with `program='anydbver'`) and the anydbver source at commit `4ed34c7` (v0.1.58). The DB shipped in the checkout, `anydbver_version.sql` loaded into an empty DB, and the installed `~/.config/anydbver/anydbver_version.db` have the same schema and the same rows.

**This is a starting point, not the truth.** Every row is read from the version database, which is the runtime input of anydbver, but what a row does is decided by the Go code and the roles. Where this file and the code disagree, the code wins: fix this file. The detailed analysis is in `docs/analysis/07-version-db-tests.md`.

## Keyword aliases (`keyword_aliases`)

Resolved by `ResolveAlias` (`cmd/anydbver/anydbver.go:927`, `SELECT keyword ... WHERE alias = ? ORDER BY 1 LIMIT 1`). Unknown tokens pass through unchanged.

| Alias | Keyword |
|---|---|
| `clickhouse-server` | `clickhouse` |
| `cnpg` | `cloudnative-pg-operator` |
| `coroot` | `coroot-server` |
| `coroot-agent` | `coroot-client` |
| `crunchy` | `crunchy-postgres-operator` |
| `k8s-cnpg` | `cloudnative-pg-operator` |
| `k8s-crunchy` | `crunchy-postgres-operator` |
| `k8s-mongo` | `percona-server-mongodb-operator` |
| `k8s-mysql` | `percona-server-mysql-operator` |
| `k8s-pg` | `percona-postgresql-operator` |
| `k8s-ps` | `percona-server-mysql-operator` |
| `k8s-psmdb` | `percona-server-mongodb-operator` |
| `k8s-pxc` | `percona-xtradb-cluster-operator` |
| `mongodb-community` | `mongodb` |
| `mongot` | `percona-search-mongodb` |
| `nfs` | `nfs-server` |
| `pbm` | `percona-backup-mongodb` |
| `percona-postgres` | `percona-postgresql` |
| `percona-server-mysql` | `percona-server` |
| `pg` | `postgresql` |
| `pmm` | `pmm-server` |
| `pmm-ha` | `k8s-pmm-ha` |
| `postgres` | `postgresql` |
| `ppg` | `percona-postgresql` |
| `ps` | `percona-server` |
| `psmdb` | `percona-server-mongodb` |
| `pxb` | `percona-xtrabackup` |
| `pxc` | `percona-xtradb-cluster` |

Option aliases (`subcmd_aliases`): `primary` → `master`. They apply to every keyword, to the option name only.

## Node keywords (`ansible_arguments`): installed on an OS container

Each keyword becomes `extra_*` inventory variables through `ExecuteQueries` (`cmd/anydbver/anydbver.go:769`). The `version` default is used only when the keyword has no `version_series` row: an unpinned keyword with series rows gets the series picked by `resolveUnpinnedForOS` and `defaultSeries` (see below).

`*` = always_add (emitted with its default even when the option is absent). `[filter]` = version_filter other than `%`, a LIKE pattern matched against the option value or the keyword version. `(o2)` = orderno 2: when two rows produce the same param, the higher orderno wins (`GROUP BY arg HAVING orderno = max(orderno)`, `cmd/anydbver/anydbver.go:804`). A value given by the user always replaces the default, also for flag rows (`role=cfg` emits `extra_mongo_configsrv='cfg'`); a flag given without a value emits the default.

| Keyword | Options → param = default |
|---|---|
| `barman` | `version` → `extra_barman_version` = `1`*<br>`method` → `extra_barman_method` = `rsync`*<br>`source` → `extra_barman_backup_source`<br>`password` → `extra_db_password` = `verysecretpassword1^`*<br>`user` → `extra_db_user` = `postgres`* |
| `clickhouse` | `version` → `extra_clickhouse_version` = `26.8`*<br>`master` → `extra_master_ip`<br>`cluster` → `extra_cluster_name` = `cluster1`*<br>`shard` → `extra_clickhouse_shard` = `1`*<br>`user` → `extra_db_user`<br>`password` → `extra_db_password` = `verysecretpassword1^`* |
| `haproxy-galera` | `version` → `extra_haproxy_galera`* |
| `haproxy-patroni` | `version` → `extra_haproxy_patroni`* |
| `haproxy-pg` | `version` → `extra_haproxy_pg`* |
| `kerberos` | `version` → `extra_kerberos_samba` = `1`*<br>`password` → `extra_db_password` = `MyPassword2026`* |
| `ldap` | `version` → `extra_ldap_server` = `1`*<br>`password` → `extra_db_password` = `secret`*<br>`user` → `extra_db_user` = `dba`* |
| `ldap-master` | `version` → `extra_ldap_server_ip` |
| `mariadb` | `version` → `extra_mariadb_version` = `12.3`*<br>`user` → `extra_db_user` = `root`*<br>`password` → `extra_db_password` = `verysecretpassword1^`*<br>`opts-file` → `extra_db_opts_file` = `mariadb/async-repl-gtid-row.cnf`*<br>`cluster` → `extra_cluster_name` = `cluster1`*<br>`group-replication` → `extra_replication_type` = `group`<br>`master` → `extra_master_ip`<br>`start-db` → `extra_start_db` = `1`*<br>`mysql-router` → `extra_mysql_router_version` = `percona-server`<br>`group-replication` → `extra_db_opts_file` = `mysql/gr.cnf` (o2)<br>`nogtid` → `extra_replication_type` = `nogtid` (o2)<br>`nogtid` → `extra_db_opts_file` = `mysql/async-repl-nogtid.cnf` (o2)<br>`galera` → `extra_replication_type` = `galera` (o2)<br>`galera` → `extra_db_opts_file` = `mariadb/galera.cnf` (o2) |
| `minio` | `version` → `extra_minio_version` = `latest`*<br>`access-key` → `extra_minio_access_key` = `UIdgE4sXPBTcBB4eEawU`*<br>`secret-key` → `extra_minio_secret_key` = `7UdlDzBF769dbIOMVILV`*<br>`bucket` → `extra_minio_bucket` = `backup`* |
| `mongodb` | `cluster` → `extra_cluster_name` = `cluster1`*<br>`version` → `extra_mongo_org_version` = `9.0`*<br>`opts-file` → `extra_db_opts_file` = `mongo/enable_wt.conf`*<br>`master` → `extra_master_ip`<br>`start-db` → `extra_start_db` = `1`*<br>`role` [shard] → `extra_mongo_shardsrv` = `1`<br>`role` [cfg] → `extra_mongo_configsrv` = `1`<br>`replica-set` → `extra_mongo_replicaset`<br>`user` → `extra_db_user` = `dba`*<br>`password` → `extra_db_password` = `secret`* |
| `mongos-cfg` | `version` → `extra_mongos_cfg`* |
| `mongos-shard` | `version` → `extra_mongos_shard`* |
| `mydb` | `version` → `extra_mydb_version` = `8.4`*<br>`user` → `extra_db_user` = `root`*<br>`password` → `extra_db_password` = `verysecretpassword1^`*<br>`opts-file` → `extra_db_opts_file` = `mysql/async-repl-gtid.cnf`*<br>`cluster` → `extra_cluster_name` = `cluster1`*<br>`group-replication` → `extra_replication_type` = `group`<br>`master` → `extra_master_ip`<br>`start-db` → `extra_start_db` = `1`*<br>`mysql-router` → `extra_mysql_router_version` = `percona-server`<br>`group-replication` → `extra_db_opts_file` = `mysql/gr.cnf` (o2)<br>`nogtid` → `extra_replication_type` = `nogtid` (o2)<br>`nogtid` → `extra_db_opts_file` = `mysql/async-repl-nogtid.cnf` (o2) |
| `mysql` | `version` → `extra_mysql_version` = `9.7`*<br>`user` → `extra_db_user` = `root`*<br>`password` → `extra_db_password` = `verysecretpassword1^`*<br>`opts-file` → `extra_db_opts_file` = `mysql/async-repl-gtid.cnf`*<br>`cluster` → `extra_cluster_name` = `cluster1`*<br>`group-replication` → `extra_replication_type` = `group`<br>`master` → `extra_master_ip`<br>`start-db` → `extra_start_db` = `1`*<br>`mysql-router` → `extra_mysql_router_version` = `mysql-server`<br>`sql` → `extra_s3sql`<br>`group-replication` → `extra_db_opts_file` = `mysql/gr.cnf` (o2) |
| `nfs-client` | `version` → `extra_nfs_client` = `1`*<br>`server` → `extra_nfs_client_server`<br>`mount` → `extra_nfs_client_mount` = `/mnt/nfs`* |
| `nfs-server` | `version` → `extra_nfs_server` = `1`* |
| `patroni` | `version` → `extra_patroni_version` = `3.3.0`*<br>`master` → `extra_etcd_ip`<br>`version` → `extra_percona_patroni_version` = `3.3.0`*<br>`cluster` → `extra_cluster_name` = `cluster1`*<br>`standby` → `extra_patroni_standby` = `node0` |
| `percona-backup-mongodb` | `version` → `extra_pbm_version` = `2`*<br>`s3` → `extra_pbm_s3_url` |
| `percona-haproxy` | `version` → `extra_percona_haproxy_version` = `2.8`*<br>`repo` → `extra_percona_haproxy_repo` |
| `percona-orchestrator` | `version` → `extra_percona_orchestrator_version` = `3.2.6-13`*<br>`master` → `extra_master_ip`<br>`user` → `extra_db_user` = `root`*<br>`password` → `extra_db_password` = `verysecretpassword1^`* |
| `percona-postgresql` | `version` → `extra_percona_postgresql_version` = `18`*<br>`user` → `extra_db_user` = `postgres`*<br>`master` → `extra_master_ip`<br>`cluster` → `extra_cluster_name` = `cluster1`*<br>`wal` → `extra_replication_type`<br>`logical-db` → `extra_pg_logical_db`<br>`start-db` → `extra_start_db` = `1`*<br>`password` → `extra_db_password` = `verysecretpassword1^`*<br>`clustercheck` → `extra_db_features` = `clustercheck`<br>`kerberos-server` → `extra_kerberos_samba_ip`<br>`sql` → `extra_s3sql`<br>`tde` → `extra_pg_tde` = `file`<br>`tde-wal` → `extra_pg_tde_wal` = `1` |
| `percona-proxysql` | `version` → `extra_percona_proxysql_version` = `2.6.3-1.1`*<br>`master` → `extra_master_ip`<br>`user` → `extra_db_user` = `root`*<br>`password` → `extra_db_password` = `verysecretpassword1^`* |
| `percona-search-mongodb` | `version` → `extra_mongot_version` = `1.79`* |
| `percona-server` | `version` → `extra_percona_server_version` = `9.7`*<br>`user` → `extra_db_user` = `root`*<br>`password` → `extra_db_password` = `verysecretpassword1^`*<br>`opts-file` → `extra_db_opts_file` = `mysql/async-repl-gtid.cnf`*<br>`cluster` → `extra_cluster_name` = `cluster1`*<br>`group-replication` → `extra_replication_type` = `group`<br>`master` → `extra_master_ip`<br>`start-db` → `extra_start_db` = `1`*<br>`mysql-router` → `extra_mysql_router_version` = `percona-server`<br>`kerberos-server` → `extra_kerberos_samba_ip`<br>`rocksdb` → `extra_rocksdb_enabled` = `1`<br>`sql` → `extra_s3sql`<br>`group-replication` → `extra_db_opts_file` = `mysql/gr.cnf` (o2)<br>`nogtid` → `extra_replication_type` = `nogtid` (o2)<br>`nogtid` → `extra_db_opts_file` = `mysql/async-repl-nogtid.cnf` (o2) |
| `percona-server-mongodb` | `cluster` → `extra_cluster_name` = `cluster1`*<br>`version` → `extra_psmdb_version` = `8.0`*<br>`opts-file` → `extra_db_opts_file` = `mongo/enable_wt.conf`*<br>`master` → `extra_master_ip`<br>`start-db` → `extra_start_db` = `1`*<br>`role` [shard] → `extra_mongo_shardsrv` = `1`<br>`role` [cfg] → `extra_mongo_configsrv` = `1`<br>`replica-set` → `extra_mongo_replicaset`<br>`user` → `extra_db_user` = `dba`*<br>`password` → `extra_db_password` = `secret`*<br>`kerberos-server` → `extra_kerberos_samba_ip` |
| `percona-xtrabackup` | `version` → `extra_percona_xtrabackup_version` = `8.4`* |
| `percona-xtradb-cluster` | `version` → `extra_percona_xtradb_cluster_version` = `8.4`*<br>`user` → `extra_db_user` = `root`*<br>`password` → `extra_db_password` = `verysecretpassword1^`*<br>`opts-file` → `extra_db_opts_file` = `mysql/pxc8-repl-gtid.cnf`*<br>`cluster` → `extra_cluster_name` = `cluster1`*<br>`master` → `extra_master_ip`<br>`start-db` → `extra_start_db` = `1`*<br>`sql` → `extra_s3sql`<br>`clustercheck` → `extra_db_features` = `clustercheck`<br>`galera` → `extra_replication_type` = `galera` (o2)<br>`opts-file` [5.7%] → `extra_db_opts_file` = `mysql/pxc5657.cnf`* (o2) |
| `pgbackrest` | `version` → `extra_pgbackrest_version` = `1`*<br>`s3` → `extra_minio_url`<br>`repo` → `extra_pgbackrest_repo` |
| `pgbouncer` | `version` → `extra_pgbouncer`*<br>`password` → `extra_db_password` = `verysecretpassword1^`* |
| `pmm-client` | `version` → `extra_pmm_client_version` = `3`*<br>`server` → `extra_pmm_url` |
| `postgresql` | `version` → `extra_postgresql_version` = `18`*<br>`user` → `extra_db_user` = `postgres`*<br>`master` → `extra_master_ip`<br>`cluster` → `extra_cluster_name` = `cluster1`*<br>`wal` → `extra_replication_type`<br>`logical-db` → `extra_pg_logical_db`<br>`password` → `extra_db_password` = `verysecretpassword1^`*<br>`start-db` → `extra_start_db` = `1`*<br>`clustercheck` → `extra_db_features` = `clustercheck`<br>`kerberos-server` → `extra_kerberos_samba_ip`<br>`sql` → `extra_s3sql` |
| `repmgr` | `version` → `extra_repmgr_version` = `1`* |
| `sysbench` | `version` → `extra_sysbench_version` = `1.0.20-5`*<br>`user` → `extra_db_user` = `root`*<br>`password` → `extra_db_password` = `verysecretpassword1^`*<br>`mysql` → `extra_sysbench_mysql`<br>`port` → `extra_sysbench_port`<br>`oltprw` → `extra_db_features` = `sysbench_oltp_read_write` |
| `valkey` | `version` → `extra_valkey_version` = `latest`*<br>`password` → `extra_db_password` = `verysecretpassword1^`*<br>`master` → `extra_master_ip`<br>`sentinel` → `extra_sentinel` = `1`<br>`cluster` → `extra_cluster_name` = `cluster1` |

## Kubernetes keywords (`k8s_arguments`): passed to `run_k8s_operator.py`

Same query as above, against `k8s_arguments`. A row with an empty `subcmd` matches the empty option that `ParseDeploymentKeyword` stores for a keyword written without options.

`*` = always_add (emitted with its default even when the option is absent). `[filter]` = version_filter other than `%`, a LIKE pattern matched against the option value or the keyword version. `(o2)` = orderno 2: when two rows produce the same param, the higher orderno wins (`GROUP BY arg HAVING orderno = max(orderno)`, `cmd/anydbver/anydbver.go:804`). A value given by the user always replaces the default, also for flag rows (`role=cfg` emits `extra_mongo_configsrv='cfg'`); a flag given without a value emits the default.

| Keyword | Options → param = default |
|---|---|
| `cert-manager` | `version` → `--cert-manager` = `1.21.2`* |
| `cloudnative-pg-operator` | `(none)` → `--operator` = `cloudnative-pg-operator`*<br>`version` → `--version` = `1.30.1`*<br>`cluster-name` → `--cluster-name` = `cluster1`*<br>`namespace` → `--namespace` = `cnpg`*<br>`replicas` → `--db-replicas` = `3`*<br>`storage` → `--storage-size` = `1Gi`*<br>`db-version` → `--db-version`<br>`memory` → `--memory`<br>`sql` → `--sql` |
| `crunchy-postgres-operator` | `(none)` → `--operator` = `crunchy-postgres-operator`*<br>`version` → `--version` = `6.0.2`*<br>`cluster-name` → `--cluster-name` = `cluster1`*<br>`namespace` → `--namespace` = `crunchy`*<br>`replicas` → `--db-replicas` = `3`*<br>`storage` → `--storage-size` = `1Gi`*<br>`db-version` → `--db-version`<br>`memory` → `--memory`<br>`sql` → `--sql`<br>`expose` → `--expose`<br>`bucket` → `--bucket`<br>`s3` → `--backup-url`<br>`region` → `--s3-region` = `us-east-1` |
| `k3d` | `ingress` → `--ingress-port` = `443`<br>`ingress-type` → `--ingress` |
| `k8s-minio` | `version` → `--minio` = `latest,helm=minio`*<br>`certs` → `--minio-certs` = `self-signed`* |
| `k8s-pmm` | `version` → `--pmm` = `2.42.0,helm=percona-helm-charts:1.3.14,certs=self-signed,namespace=monitoring`*<br>`cpus` → `--pmm-cpus` |
| `k8s-pmm-ha` | `version` → `--pmm-ha` = `1.4.1`*<br>`deps` → `--pmm-ha-deps` = `1.0.0`*<br>`namespace` → `--namespace` = `pmm`*<br>`size` → `--pmm-ha-size` = `small`*<br>`replicas` → `--pmm-ha-replicas` = `3`*<br>`password` → `--pmm-ha-password` = `admin`*<br>`values` → `--helm-values` |
| `percona-postgresql-operator` | `(none)` → `--operator` = `percona-postgresql-operator`*<br>`version` → `--version` = `3.1.0`*<br>`cluster-name` → `--cluster-name` = `cluster1`*<br>`namespace` → `--namespace` = `pgo`*<br>`helm` → `--helm`<br>`standby` → `--standby`<br>`replicas` → `--db-replicas` = `3`*<br>`db-version` [2.%] → `--db-version` = `17`*<br>`db-version` [3.%] → `--db-version`<br>`s3` → `--backup-url`<br>`bucket` → `--bucket`<br>`region` → `--s3-region` = `us-east-1`<br>`expose` → `--expose` |
| `percona-server-mongodb-operator` | `(none)` → `--operator` = `percona-server-mongodb-operator`*<br>`version` → `--version` = `1.23.1`*<br>`cluster-name` → `--cluster-name` = `cluster1`*<br>`namespace` → `--namespace` = `psmdb`*<br>`helm` → `--helm`<br>`replicas` → `--db-replicas` = `3`*<br>`shards` → `--db-shards` = `1`*<br>`s3` → `--backup-url`<br>`bucket` → `--bucket`<br>`region` → `--s3-region` = `us-east-1`<br>`expose` → `--expose`<br>`db-version` → `--db-version` |
| `percona-server-mysql-operator` | `(none)` → `--operator` = `percona-server-mysql-operator`*<br>`version` → `--version` = `1.2.0`*<br>`cluster-name` → `--cluster-name` = `cluster1`*<br>`namespace` → `--namespace` = `default`*<br>`helm` → `--helm`<br>`replicas` → `--db-replicas` |
| `percona-xtradb-cluster-operator` | `(none)` → `--operator` = `percona-xtradb-cluster-operator`*<br>`version` → `--version` = `1.20.0`*<br>`cluster-name` → `--cluster-name` = `cluster1`*<br>`namespace` → `--namespace` = `pxc`*<br>`helm` → `--helm`<br>`proxysql` → `--proxysql`<br>`s3` → `--backup-url`<br>`bucket` → `--bucket`<br>`region` → `--s3-region` = `us-east-1`<br>`expose` → `--expose`<br>`db-version` → `--db-version`<br>`replicas` → `--db-replicas` |

## Keywords and options with no table row (handled in Go)

- `os:<osver>` sets the node OS (default `el8`). `canonicalDeployOS` (`cmd/anydbver/versions.go:569`) maps `el7`, `el8`, `el9`, `el10`, `focal`, `jammy`, `noble`, `bookworm`, `20.04`/`22.04`/`24.04` (with `ubuntu-` and `ubuntu` prefixes) and `debian-12` to a version table OS; any other value (SLES) skips the per-OS version checks.
- `provider:kubectl` forces the kubectl provider. `os` and `provider` are the only tokens `knownDeployKeywords` accepts without a DB row (`cmd/anydbver/anydbver.go:1919`).
- Options accepted for every keyword (`goDeployOptions[""]`, `cmd/anydbver/anydbver.go:2155`): `version`, `expose`.
- `k3d` options read in Go: `nodes`, `storage-path`, `host-alias`, `ingress-type`, `ingress`, `registry-cache`, `cpus` (`ingress` and `ingress-type` also have `k8s_arguments` rows).
- `coroot-client` options read in Go: `server`, `user`, `password`, `port`.
- `pmm-server` (alias `pmm`) and `coroot-server` (alias `coroot`) have only alias rows. `ParseDeploymentKeyword` adds `docker-image` to them (`cmd/anydbver/anydbver.go:1027`).
- `docker-image[=image[:tag]]` switches the node to the docker-image provider (`pkg/unmodified_docker`). Option validation and version validation skip any keyword that carries `docker-image` (`cmd/anydbver/anydbver.go:2213`, `cmd/anydbver/anydbver.go:2007`), so docker-image options such as `port=`, `admin-port=`, `mysql=` and `cpus=` are never checked.
- `cpus=` is honoured on docker-image nodes and on `k3d`, and `k8s-pmm` has its own `cpus` row. On any other keyword it is an unknown option (exit 8).
- A keyword whose canonical name ends in `-operator` creates a k3d cluster on its node when none is there yet (`cmd/anydbver/anydbver.go:2339`).
- Keywords whose "version" is a raw node list and is not split on commas: `mongos-shard`, `mongos-cfg`, `haproxy-pg`, `haproxy-patroni`, `haproxy-galera`, `pgbouncer` (`cmd/anydbver/anydbver.go:988`).
- Validation skips every argument that starts with `node`. `default` is not a node token: a bare `default` argument fails as an unknown keyword (exit 6). As an option value, `default` means node0.
- Legacy tokens from the Python/LXD anydbver (`install`, `cache:`, `hostname:`, standalone `replica-set:`, `master:`, `shardsrv`, `configsrv`) are unknown keywords and fail with exit 6.

## Default version series (`version_series`)

An unpinned keyword (no version, or `latest`) is resolved in two steps. `resolveUnpinnedForOS` (`cmd/anydbver/versions.go:739`) pins the newest `lts` series, else the newest `ga` series, and when the node OS has no build of that series it pins the newest lts (else ga) series the OS has. It only does this for keywords whose `version_sources` table has an OS column. `defaultSeries` (`cmd/anydbver/anydbver.go:1058`) then fills in the newest lts, else ga, series with no OS check. `preview` and `eol` series are never picked, and a keyword with no series row falls back to the `version` default of its argument row.

| Keyword | Series:status | Unpinned default |
|---|---|---|
| `clickhouse` | 25.3:eol, 25.8:eol, 26.3:lts, 26.4:eol, 26.5:eol, 26.6:eol, 26.7:eol, 26.8:lts, 26.9:ga, 26.10:ga, 26.11:ga | 26.8 (lts) |
| `mariadb` | 10.6:lts, 10.11:lts, 11.4:lts, 11.8:lts, 12.3:lts, 13.0:ga, 13.1:preview | 12.3 (lts) |
| `mongodb` | 7.0:lts, 8.0:lts, 8.2:ga, 8.3:ga, 9.0:lts | 9.0 (lts) |
| `mysql` | 8.0:eol, 8.4:lts, 9.7:lts, 26.7:ga | 9.7 (lts) |
| `percona-backup-mongodb` | 2:ga | 2 (ga) |
| `percona-postgresql` | 13:eol, 14:ga, 15:ga, 16:ga, 17:ga, 18:ga, 19:ga | 19 (ga) |
| `percona-search-mongodb` | 1.70:ga, 1.79:ga | 1.79 (ga) |
| `percona-server` | 8.0:eol, 8.4:lts, 9.7:lts | 9.7 (lts) |
| `percona-server-mongodb` | 7.0:lts, 8.0:lts, 8.3:preview | 8.0 (lts) |
| `percona-xtradb-cluster` | 8.0:eol, 8.4:lts, 9.7:preview | 8.4 (lts) |
| `pmm-client` | 2:eol, 3:ga | 3 (ga) |
| `postgresql` | 13:eol, 14:ga, 15:ga, 16:ga, 17:ga, 18:ga, 19:ga | 19 (ga) |

What an unpinned keyword deploys per node OS (bold: pinned to another series because the default has no build there):

| Keyword | x86_64 | aarch64 |
|---|---|---|
| `clickhouse` | el8 26.8, el9 26.8, el10 26.8, bookworm 26.8, jammy 26.8, noble 26.8 | el8 26.8, el9 26.8, el10 26.8, bookworm 26.8, jammy 26.8, noble 26.8 |
| `mariadb` | el7 **10.11**, el8 12.3, el9 12.3 | el7 **10.6**, el8 12.3, el9 12.3 |
| `mongodb` | el8 9.0, el9 9.0, el10 9.0 | el8 9.0, el9 9.0, el10 9.0 |
| `mysql` | el7 9.7 (no build: the role fails), el8 9.7, el9 9.7 | el8 9.7, el9 9.7 |
| `percona-backup-mongodb` | el7 2, el8 2, el9 2, el10 2 | el8 2, el9 2, el10 2 |
| `percona-postgresql` | el7 **16**, el8 19, el9 19, el10 19 | el8 19, el9 19, el10 19 |
| `percona-search-mongodb` | any OS: default series, no per-OS pin (`general_version`) | same |
| `percona-server` | el7 9.7 (no build: the role fails), el8 9.7, el9 9.7, el10 9.7, bookworm 9.7 (no build: the role fails), focal 9.7 (no build: the role fails), jammy 9.7 (no build: the role fails), noble 9.7 (no build: the role fails) | el8 9.7, el9 9.7, el10 9.7 |
| `percona-server-mongodb` | el7 8.0 (no build: the role fails), el8 8.0, el9 8.0, el10 8.0 | el8 8.0, el9 8.0, el10 8.0 |
| `percona-xtradb-cluster` | el7 8.4 (no build: the role fails), el8 8.4, el9 8.4, el10 8.4 | el8 8.4, el9 8.4, el10 8.4 |
| `pmm-client` | any OS: default series, no per-OS pin (`general_version`) | same |
| `postgresql` | el7 **15**, el8 **18**, el9 19, el10 19, bookworm 19, jammy 19, noble 19 | el8 **18**, el9 19, el10 19, bookworm 19 |

Keywords with a `version_sources` row but no series (`percona-xtrabackup`, `mydb`, and the general_version tools) use the `version` default of their argument row when unpinned.

## Version sources (`version_sources`)

Read by `anydbver versions` and by version validation (`cmd/anydbver/versions.go:51`). The keyword column is the short name; validation also indexes it by its alias target.

| Keyword | Display name | Table | Program filter | strip_build | Valid deploy keyword |
|---|---|---|---|---|---|
| `pg` | PostgreSQL | `postgresql_version` |  | 1 | yes |
| `ppg` | Percona Distribution for PostgreSQL | `percona_postgresql_version` |  | 1 | yes |
| `ps` | Percona Server for MySQL | `percona_server_version` |  | 1 | yes |
| `mysql` | MySQL Server | `mysql_server_version` |  | 1 | yes |
| `mariadb` | MariaDB | `mariadb_version` |  | 1 | yes |
| `pxc` | Percona XtraDB Cluster | `percona_xtradb_cluster_version` |  | 1 | yes |
| `mydb` | MyDB | `mydb_version` |  | 1 | yes |
| `psmdb` | Percona Server for MongoDB | `percona_server_mongodb_version` |  | 1 | yes |
| `mongodb` | MongoDB Community | `mongodb_version` |  | 1 | yes |
| `clickhouse` | ClickHouse | `clickhouse_version` |  | 0 | yes |
| `pxb` | Percona XtraBackup | `percona_xtrabackup_version` |  | 1 | yes |
| `pbm` | Percona Backup for MongoDB | `percona_backup_mongodb_version` |  | 1 | yes |
| `mongot` | Percona Search for MongoDB | `general_version` | `percona-search-mongodb` | 0 | yes |
| `pmm` | PMM Server | `docker_hub` | `percona/pmm-server` | 1 | yes |
| `pmm-client` | PMM Client | `general_version` | `pmm-client` | 0 | yes |
| `proxysql` | Percona ProxySQL | `general_version` | `percona-proxysql` | 0 | **no** (`versions` prints a `deploy with proxysql:...` tip that fails with exit 6) |
| `orchestrator` | Percona Orchestrator | `general_version` | `percona-orchestrator` | 0 | **no** (`versions` prints a `deploy with orchestrator:...` tip that fails with exit 6) |
| `sysbench` | Sysbench | `general_version` | `sysbench` | 0 | yes |
| `k8s-pg` | Percona Operator for PostgreSQL | `k8s_operators_version` | `percona/percona-postgresql-operator` | 0 | yes |
| `k8s-psmdb` | Percona Operator for MongoDB | `k8s_operators_version` | `percona/percona-server-mongodb-operator` | 0 | yes |
| `k8s-ps` | Percona Operator for MySQL (PS) | `k8s_operators_version` | `percona/percona-server-mysql-operator` | 0 | yes |
| `k8s-pxc` | Percona Operator for XtraDB Cluster | `k8s_operators_version` | `percona/percona-xtradb-cluster-operator` | 0 | yes |
| `k8s-cnpg` | CloudNativePG Operator | `k8s_operators_version` | `cloudnative-pg/cloudnative-pg` | 0 | yes |
| `k8s-crunchy` | Crunchy Postgres for Kubernetes (PGO) | `k8s_operators_version` | `CrunchyData/postgres-operator` | 0 | yes |

## OS and architecture per product (row counts)

Roles select a row with `os = <dist>` and `arch = <ansible_architecture>` (barman omits the arch filter). The `os` column values are the only OS names a package install can succeed on.

| Table | Rows | OS: x86_64 / aarch64 rows |
|---|---|---|
| `percona_server_version` | 337 | el7 145/0, el8 69/29, el9 37/29, el10 12/12, bookworm 1/0, focal 1/0, jammy 1/0, noble 1/0 |
| `percona_xtradb_cluster_version` | 237 | el7 99/0, el8 70/8, el9 38/8, el10 7/7 |
| `mysql_server_version` | 308 | el7 106/0, el8 62/56, el9 40/44 |
| `mariadb_version` | 508 | el7 164/106, el8 106/106, el9 13/13 |
| `mydb_version` | 2 | el9 1/0, bookworm 1/0 |
| `percona_server_mongodb_version` | 571 | el7 188/0, el8 180/59, el9 69/59, el10 8/8 |
| `mongodb_version` | 665 | el8 172/172, el9 133/132, el10 28/28 |
| `postgresql_version` | 1632 | el7 156/0, el8 219/112, el9 108/108, el10 33/38, bookworm 339/58, jammy 268/0, noble 193/0 |
| `percona_postgresql_version` | 608 | el7 79/0, el8 154/75, el9 107/85, el10 54/54 |
| `percona_xtrabackup_version` | 154 | el7 62/0, el8 54/3, el9 24/3, el10 5/3 |
| `percona_backup_mongodb_version` | 137 | el7 28/0, el8 42/18, el9 25/18, el10 3/3 |
| `clickhouse_version` | 4506 | el8 376/376, el9 376/376, el10 376/376, bookworm 375/375, jammy 375/375, noble 375/375 |
| `general_version` `percona-orchestrator` | 38 | el8 22/0, el9 16/0 |
| `general_version` `percona-proxysql` | 102 | el7 47/0, el8 38/0, el9 17/0 |
| `general_version` `percona-search-mongodb` | 16 | el8 4/4, el9 4/4 |
| `general_version` `pmm-client` | 275 | el7 82/0, el8 88/18, el9 43/18, el10 13/13 |
| `general_version` `sysbench` | 30 | el7 23/0, el8 7/0 |
| `k8s_operators_version` `CrunchyData/postgres-operator` | 9 | no OS or arch; newest 6.0.3 |
| `k8s_operators_version` `cloudnative-pg/cloudnative-pg` | 28 | no OS or arch; newest 1.31.0 |
| `k8s_operators_version` `percona/percona-postgresql-operator` | 28 | no OS or arch; newest 3.1.1 |
| `k8s_operators_version` `percona/percona-server-mongodb-operator` | 37 | no OS or arch; newest 1.24.0 |
| `k8s_operators_version` `percona/percona-server-mysql-operator` | 16 | no OS or arch; newest 1.3.0 |
| `k8s_operators_version` `percona/percona-xtradb-cluster-operator` | 29 | no OS or arch; newest 1.20.0 |

## Help examples (`help_examples`)

Printed by `anydbver deploy help` together with every `tests.cmd` that names a keyword or alias followed by a space or a colon (`cmd/anydbver/anydbver.go:2562`).

| Keyword | Deploy command |
|---|---|
| `haproxy-patroni` | `anydbver deploy ppg:16 patroni:cluster=cluster1 pgbackrest node1 ppg:16,master=node0 patroni:master=node0,cluster=cluster1 pgbackrest node2 ppg:16,master=node0 patroni:master=node0,cluster=cluster1 pgbackrest node3 haproxy-patroni:node0,node1,node2 node4 pgbouncer:node3` |
| `mongodb` | `anydbver deploy mongodb:8.0` |
| `mongodb` | `anydbver deploy mongodb:9.0,replica-set=rs0 node1 mongodb:9.0,replica-set=rs0,master=node0 node2 mongodb:9.0,replica-set=rs0,master=node0` |
| `nfs-client` | `anydbver deploy nfs node1 pg nfs-client:server=node0` |
| `nfs-server` | `anydbver deploy nfs node1 pg nfs-client:server=node0` |
| `nfs-server` | `anydbver deploy nfs node1 pg patroni pgbackrest:repo=/mnt/nfs/pgbackrest nfs-client:server=node0 node2 pg:master=node1 patroni:master=node1 pgbackrest:repo=/mnt/nfs/pgbackrest nfs-client:server=node0 node3 pg:master=node1 patroni:master=node1 pgbackrest:repo=/mnt/nfs/pgbackrest nfs-client:server=node0` |
| `percona-orchestrator` | `anydbver deploy ps:5.7 node1 ps:5.7,master=node0 node2 ps:5.7,master=node1 node3 percona-orchestrator:latest,master=node0` |
| `percona-postgresql` | `anydbver deploy node0 ppg:latest pgbackrest` |
| `percona-postgresql` | `anydbver deploy ppg:18,tde=vault,tde-wal` |
| `percona-server` | `anydbver deploy ps:5.7.35 node1 ps:5.7.35,master=node0` |
| `percona-server` | `anydbver deploy ps:8.0,nogtid node1 ps:8.0,nogtid,master=node0` |
| `percona-server` | `anydbver deploy ps:8.0,rocksdb,sql=http://UIdgE4sXPBTcBB4eEawU:7UdlDzBF769dbIOMVILV@172.17.0.1:9000/sampledb/world.sql percona-xtrabackup:8.0` |
| `percona-server` | `anydbver deploy ps:latest,expose=3306` |
| `pgbackrest` | `anydbver deploy minio:docker-image node1 pg pgbackrest:s3=node0` |
| `pgbackrest` | `anydbver deploy minio:docker-image,admin-port=9091:9090 node1 pg pgbackrest:s3=node0` |
| `pgbackrest` | `anydbver deploy node0 ppg:latest pgbackrest` |
| `pmm-server` | `anydbver deploy pmm:docker-image=perconalab/pmm-server:dev-latest,port=12443 node1 mysql:latest,docker-image node2 pmm-client:docker-image=perconalab/pmm-client:dev-latest,server=node0,mysql=node1` |
| `sysbench` | `anydbver deploy node0 ps:8.0,group-replication node1 ps:8.0,group-replication,master=node0 node2 ps:8.0,mysql-router,master=node0 node3 ps:8.0 sysbench:latest,mysql=node2,port=6446,oltprw` |

## Built-in tests (`tests` / `test_cases`)

`anydbver test <name|all|list>` reads them (`cmd/anydbver/anydbver.go:203`). Both queries rewrite `./anydbver` to `anydbver` and `default` to `node0`, and the case query also rewrites `anydbver ssh` to `anydbver exec`, so the old `./anydbver ssh` cases still run through `exec`. "Nodes" counts the nodes per kind: an OS name is a full OS node (el8 when no `os:` is given). Check column: what the case really verifies; "none" means the test has no `test_cases` row.

| ID | Name | Deploy command | Nodes | Check |
|---|---|---|---|---|
| 1 | single pg12 el7 | `./anydbver deploy os:el7 pg:12.17` | el7 | psql `select version()` matches 12.17 |
| 2 | single pg12 el8 | `./anydbver deploy os:el8 pg:12.17` | el8 | psql `select version()` matches 12.17 |
| 3 | single ppg13 el7 | `./anydbver deploy os:el7 ppg:13.5` | el7 | psql `select version()` matches 13.5 |
| 4 | single pg14 el8 | `./anydbver deploy os:el8 pg:14` | el8 | psql `select version()` matches 14 |
| 5 | k8s-ps 0.7.0 | `./anydbver deploy k3d k8s-ps:0.7.0` | k3d | host kubectl waits for pod `cluster1-mysql-0` ready |
| 6 | latest psmdb sharded cluster | `./anydbver deploy node0 psmdb:latest,replica-set=rs0,role=shard pbm node1 psmdb:latest,replica-set=rs0,role=shard,master=node0 pbm node2 psmdb:latest,replica-set=rs0,role=shard,master=node0 pbm node3 psmdb:latest,replica-set=rs1,role=shard pbm node4 psmdb:latest,replica-set=rs1,role=shard,master=node3 pbm node5 psmdb:latest,replica-set=rs1,role=shard,master=node3 pbm node6 psmdb:latest,replica-set=cfg0,role=cfg pbm node7 psmdb:latest,replica-set=cfg0,role=cfg,master=node6 pbm node8 psmdb:latest,replica-set=cfg0,role=cfg,master=node6 pbm node9 psmdb:latest mongos-cfg:cfg0/node6,node7,node8 mongos-shard:rs0/node0,node1,node2,rs1/node3,node4,node5` | el8 x10 | `sh.status()` on node9 lists rs1 |
| 7 | psmdb:4.2 sharded cluster | `./anydbver deploy psmdb:4.2,replica-set=rs0,role=shard node1 psmdb:4.2,replica-set=rs0,role=shard,master=node0 node2 psmdb:4.2,replica-set=rs0,role=shard,master=node0 node3 psmdb:4.2,replica-set=rs1,role=shard node4 psmdb:4.2,replica-set=rs1,role=shard,master=node3 node5 psmdb:4.2,replica-set=rs1,role=shard,master=node3 node6 psmdb:4.2,replica-set=cfg0,role=cfg node7 psmdb:4.2,replica-set=cfg0,role=cfg,master=node6 node8 psmdb:4.2,replica-set=cfg0,role=cfg,master=node6 node9 psmdb:4.2 mongos-cfg:cfg0/node6,node7,node8 mongos-shard:rs0/node0,node1,node2,rs1/node3,node4,node5` | el8 x10 | legacy `mongo` shell `sh.status()` on node9 lists rs1 |
| 8 | psmdb:5.0 ldap | `./anydbver deploy ldap node1 ldap-master:default psmdb:5.0` | el8 x2 | **none** |
| 9 | pg operator 2.3.1 | `./anydbver deploy k3d cert-manager:1.7.2 k8s-pg:2.3.1` | k3d | weak: any Running pod in `pgo` |
| 10 | latest Percona Server InnoDB Cluster | `./anydbver deploy node0 ps:8.0,group-replication node1 ps:8.0,group-replication,master=node0 node2 ps:8.0,mysql-router,master=node0` | el8 x3 | GR members ONLINE through the router port 6446 on node2 |
| 11 | latest Percona distribution of Orchestrator | `./anydbver deploy ps:5.7 node1 ps:5.7,master=node0 node2 ps:5.7,master=node1 node3 percona-orchestrator:latest,master=node0` | el8 x4 | `orchestrator-client` topology contains `ok` |
| 12 | latest PXC | `./anydbver deploy pxc node1 pxc:latest,master=node0,galera node2 pxc:latest,master=node0,galera` | el8 x3 | `wsrep_cluster_size` is 3 on node1 |
| 13 | latest percona postgresql | `./anydbver deploy node0 ppg:latest,wal=logical node1 ppg:latest,primary=node0,wal=logical` | el8 x2 | `wal_level` logical in the EL data dir and a `walreceiver` row on node0 |
| 14 | latest postgresql | `./anydbver deploy node0 pg:latest,wal=logical node1 pg:latest,primary=node0,wal=logical` | el8 x2 | `wal_level` logical in the EL data dir and a `walreceiver` row on node0 |
| 15 | latest pbm | `./anydbver deploy node0 psmdb pbm` | el8 | `pbm version` prints Version |
| 16 | pxc op with minio | `./anydbver deploy k8s-minio k8s-pxc:1.13.0` | k3d | weak: any Running pod in `pxc` |
| 17 | pg13 operator | `./anydbver deploy k8s-pg:2.2.0,db-version=13` | k3d | weak: any Running pod in `pgo` |
| 18 | pgbackrest with latest ppg | `./anydbver deploy ppg pgbackrest` | el8 | **no-op**: the case only echoes a string, nothing runs on a node, it always passes |
| 19 | proxysql ps57 | `./anydbver deploy ps:5.7 node1 ps:5.7,master=node0 node2 percona-proxysql:latest,master=node0` | el8 x3 | `proxysql --version` on node2 |
| 20 | sysbench ps57 | `./anydbver deploy ps:5.7 node1 sysbench:latest,mysql=node0` | el8 x2 | `sysbench --version` on node1 |
| 21 | repmgr pg16 | `./anydbver deploy pg:16 repmgr node1 pg:16,master=node0 repmgr node2 pg:16,master=node0 repmgr` | el8 x3 | `repmgr cluster show` has 3 running rows |
| 22 | valkey | `./anydbver deploy valkey:unstable,docker-image node1 valkey:unstable,docker-image,master=node0 node2 valkey:unstable,docker-image,master=node0` | docker-image x3 | key written on node0 is read on node1 after 10 s |
| 23 | patroni | `./anydbver deploy pg patroni node1 pg:master=node0 patroni:master=node0 node2 pg:master=node0 patroni:master=node0` | el8 x3 | `patronictl list` shows running |
| 24 | mongo kubernetes 1.14.0 | `anydbver deploy k3d:v1.25.16-k3s4 cert-manager:1.14.2 k8s-mongo:1.14.0,cluster-name=db1` | k3d | **none** |
| 25 | pg operator 2.4.0 helm | `anydbver deploy k3d:v1.25.16-k3s4 cert-manager:1.14.2 k8s-pg:2.4.0,cluster-name=db1,helm` | k3d | **none** |
| 26 | ps group pmm | `anydbver deploy pmm:2.42.0,docker-image,port=12443 node1 ps:latest,group-replication pmm-client:2.42.0-6,server=node0 node2 ps:latest,group-replication,master=node1 pmm-client:2.42.0-6,server=node0 node3 ps:latest,group-replication,master=node1 pmm-client:2.42.0-6,server=node0` | docker-image, el8 x3 | 3 GR members ONLINE |
| 27 | mysql 5.7 async | `anydbver deploy mysql:5.7.35 os:el7 node1 mysql:5.7.35,master=node0 os:el7` | el7 x2 | `Slave_SQL_Running: Yes` on node1 |
| 28 | pxc 5.7 async replica | `anydbver deploy pxc:5.7 node1 pxc:5.7,master=node0 node2 pxc:5.7,master=node1,galera node3 pxc:5.7,master=node1,galera` | el8 x4 | two cases: node0 has a replica on 3306, `wsrep_cluster_size` is 3 |
| 29 | ps 5.7.35 | `anydbver deploy ps:5.7.35 node1 ps:5.7.35,master=node0` | el8 x2 | node0 `show slave hosts` lists port 3306 |
| 30 | latest ps no gtid | `anydbver deploy ps:8.0,nogtid node1 ps:8.0,nogtid,master=node0` | el8 x2 | `gtid_mode` OFF on node1 |
| 31 | ppg pgbackrest | `anydbver deploy ppg:latest pgbackrest` | el8 | pgBackRest backup, then `info` shows status ok |
| 32 | ps innodb cluster sysbench | `anydbver deploy node0 ps:8.0,group-replication node1 ps:8.0,group-replication,master=node0 node2 ps:8.0,mysql-router,master=node0 node3 ps:8.0 sysbench:latest,mysql=node2,port=6446,oltprw` | el8 x4 | `run_sysbench.sh` on node3 prints transactions |
| 33 | pmm server and client docker-image | `anydbver deploy pmm:docker-image=perconalab/pmm-server:dev-latest,port=12443 node1 mysql:latest,docker-image node2 pmm-client:docker-image=perconalab/pmm-client:dev-latest,server=node0,mysql=node1` | docker-image x3 | `pmm-admin list` on node2 shows mysql |
| 34 | pgbackrest minio pgdg | `anydbver deploy minio:docker-image node1 pg pgbackrest:s3=node0` | docker-image, el8 | pgBackRest backup to MinIO, `info` shows status ok |
| 35 | two kubernetes clusters | `anydbver deploy node0 k3d k8s-pg:2.4.1 node1 k3d k8s-pg:2.4.1` | k3d x2 | **none** |
| 36 | latest mariadb | `anydbver deploy mariadb` | el8 | **none** |
| 37 | mariadb galera cluster | `anydbver deploy mariadb:latest,galera node1 mariadb:latest,master=node0,galera node2 mariadb:latest,master=node0,galera` | el8 x3 | **none** |
| 38 | k8s pg standby | `anydbver deploy k3d k8s-minio:latest,certs=self-signed cert-manager k8s-pg:2.4.1 k8s-pg:2.4.1,namespace=pgo1,standby` | k3d | **none** |
| 39 | k8s psmdb multiple single node replicasets with ingress | `anydbver deploy k3d:latest,ingress=443,ingress-type=nginxinc,nodes=3,host-alias="172.17.0.1:r1.percona.local\|r2.percona.local\|r3.percona.local" cert-manager k8s-psmdb:1.16.2,replicas=1,shards=0,namespace=db1 k8s-psmdb:1.16.2,replicas=1,shards=0,namespace=db2 k8s-psmdb:1.16.2,replicas=1,shards=0,namespace=db3` | k3d | **none** |
| 40 | sysbench percona server for mysql | `anydbver deploy ps node1 ps sysbench:latest,mysql=node0,oltprw` | el8 x2 | **fragile**: sysbench run against a hard-coded `172.18.0.3` |
| 41 | psmdb replica set with pbm s3 | `anydbver deploy minio:docker-image node1 psmdb:latest,replica-set=rs0 pbm:latest,s3=node0/backup node2 psmdb:latest,replica-set=rs0,master=node1 pbm:latest,s3=node0/backup node3 psmdb:latest,replica-set=rs0,master=node1 pbm:latest,s3=node0/backup` | docker-image, el8 x3 | `pbm status` shows S3 storage |
| 42 | pg with haproxy and http check | `anydbver deploy haproxy-pg:node1,node2,node3 node1 pg:clustercheck node2 pg:master=node1,clustercheck node3 pg:master=node1,clustercheck` | el8 x4 | **none** |
| 43 | barman rsync | `anydbver deploy pg node1 barman:source=node0` | el8 x2 | only the exit code of `barman backup node0` after 60 s |
| 44 | barman streaming-only | `anydbver deploy pg node1 barman:source=node0,method=streaming-only pg` | el8 x2 | only the exit code of `barman backup node0` after 60 s |
| 45 | patroni standby | `anydbver deploy ppg:16 patroni:cluster=cluster11 node1 ppg:16,master=node0 patroni:master=node0,cluster=cluster11 node2 ppg:16,master=node0 patroni:master=node0,cluster=cluster11 node3 ppg:16 patroni:standby=node0,cluster=cluster12 node4 ppg:16,master=node3 patroni:master=node3,cluster=cluster12` | el8 x5 | **no-op**: escaped quotes make the pipe run on the host, node3 gets empty input, it always passes |
| 46 | PMM3 | `anydbver deploy pmm:3.3.1,docker-image,port=12443 node1 ps:latest pmm-client:3.3.1-7,server=node0:8443` | docker-image, el8 | **none** |
| 47 | pg with pgbouncer | `anydbver deploy pgbouncer:node1,node2,node3 node1 pg node2 pg:master=node1 node3 pg:master=node1` | el8 x4 | **none** |
| 48 | patroni pgbackrest haproxy pgbouncer | `anydbver deploy ppg:16 patroni:cluster=cluster1 pgbackrest node1 ppg:16,master=node0 patroni:master=node0,cluster=cluster1 pgbackrest node2 ppg:16,master=node0 patroni:master=node0,cluster=cluster1 pgbackrest node3 haproxy-patroni:node0,node1,node2 node4 pgbouncer:node3` | el8 x5 | `patronictl list`, `pgbackrest info`, HAProxy stats page and a query through pgbouncer |
| 49 | pmm ha tech preview | `anydbver deploy k3d k8s-pmm-ha:1.4.1,size=small` | k3d | **none** |
| 50 | cloudnative-pg operator | `anydbver deploy k3d k8s-cnpg:1.30.0` | k3d | **none** |
| 51 | cloudnative-pg single instance pg17 | `anydbver deploy k3d k8s-cnpg:1.30.0,replicas=1,db-version=17` | k3d | **none** |
| 52 | crunchy postgres operator | `anydbver deploy k3d k8s-crunchy:5.8.8` | k3d | **none** |
| 53 | crunchy postgres single instance pg17 | `anydbver deploy k3d k8s-crunchy:5.8.8,replicas=1,db-version=17` | k3d | **none** |
| 54 | crunchy postgres pgbackrest backups to minio | `anydbver deploy k3d k8s-minio:latest,certs=self-signed cert-manager k8s-crunchy:5.8.8,replicas=1` | k3d | **none** |
| 55 | crunchy postgres exposed with a load balancer | `anydbver deploy k3d k8s-crunchy:5.8.8,replicas=1,expose` | k3d | **none** |
| 56 | clickhouse standalone | `anydbver deploy clickhouse:26.8 os:el9` | el9 | version starts with 26.8 |
| 57 | clickhouse 3 replicas with keeper | `anydbver deploy clickhouse:26.8 node1 clickhouse:26.8,master=node0 node2 clickhouse:26.8,master=node0` | el8 x3 | ReplicatedMergeTree row inserted on node0 is counted on node2 |
| 58 | clickhouse docker image replicas | `anydbver deploy clickhouse:26.8,docker-image node1 clickhouse:26.8,docker-image,master=node0` | docker-image x2 | `system.clusters` has 2 rows for cluster1 |
| 59 | psmdb 8.3 replica set with mongot vector search | `anydbver deploy node0 os:el9 psmdb:8.3,replica-set=rs0 mongot node1 os:el9 psmdb:8.3,replica-set=rs0,master=node0 mongot` | el9 x2 | mongot `/health` on node1 is SERVING |

## How this file was generated

`tools/phase0/gen_parity_seed.py` (kept next to `extract_corpus.py`, `validate_corpus.py` and `effective_defaults.py`) reads a copy of the version DB with these queries and prints this file:

- Aliases: `select keyword, alias from keyword_aliases order by alias`; `select keyword, alias from subcmd_aliases`.
- Arguments: `select cmd, subcmd, version_filter, arg, arg_default, orderno, always_add from ansible_arguments` (and `k8s_arguments`) `order by cmd, orderno, rowid`.
- Series: `select series, status from version_series where keyword = ?`. Per-OS defaults replay `resolveUnpinnedForOS` over `select version, os, arch from <version_sources.source_table>` (with `where program = ?` for `general_version`).
- Sources: `select keyword, display_name, source_table, program, strip_build, orderno from version_sources order by orderno`.
- OS coverage: `select os, arch, count(*) from <table> group by os, arch` for each package table and each `general_version` program.
- Help examples: `select cmd, deploy from help_examples order by cmd, deploy`.
- Tests: `select test_id, test_name, cmd from tests order by 1` and `select test_id, cmd from test_cases order by 1, 2`. The check column is a hand-kept assessment (`TEST_NOTES` in the script).
- DB version: `select version from general_version where program='anydbver' order by version desc limit 1`.

