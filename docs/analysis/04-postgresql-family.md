# 04. PostgreSQL family

Scope: `postgresql` (`pg`, `postgres`), `percona-postgresql` (`ppg`, `percona-postgres`) with all their options (`master`/`primary`, `wal`, `logical-db`, `clustercheck`, `kerberos-server`, `sql`, `tde`, `tde-wal`, `user`, `password`, `cluster`, `start-db`), `patroni` (with etcd and standby clusters), `repmgr`, `pgbackrest` (`s3=`, `repo=`), `barman` (`rsync`, `streaming-only`), `pgbouncer`, `haproxy-pg`, `haproxy-patroni`, and the PostgreSQL side of `percona-haproxy`, `pmm-client`, `ldap-master` and `nfs-client`.

Reference: anydbver v0.1.58, commit `4ed34c7`, checked out at `../anydbver`. All paths below are relative to that checkout. No PostgreSQL container was running on the analysis host, so the end state below is read from the code. The few facts confirmed on live containers are marked "(live)".

## 1. How the keywords reach the roles

### 1.1 Parsing and inventory variables

- `pgbouncer`, `haproxy-pg` and `haproxy-patroni` take the whole text after `:` as the `version` argument, without splitting on commas (`cmd/anydbver/anydbver.go:988`). So `pgbouncer:node1,node2` gives `extra_pgbouncer='node1,node2'`.
- Every other keyword is split on commas, the first item is the version if `IsDeploymentVersion` says so, and `master` is aliased from `primary` (`subcmd_aliases`, row `master|primary`).
- A node whose `master=` names itself loses the option with the message `A master can't lead itself` (`cmd/anydbver/anydbver.go:1336-1340`). This applies to every keyword, patroni included.
- Unpinned versions (`pg`, `ppg`, `pg:latest`) are replaced by the newest `lts`, else `ga`, series in `version_series` (`cmd/anydbver/anydbver.go:1058-1098`). In the current DB both `postgresql` and `percona-postgresql` resolve to **19**, not to the `ansible_arguments` default `18`. See 6.1 for the consequence on el8.
- `ExecuteQueries` turns the args into `extra_*='value'` pairs; `always_add` rows always appear with their default (`cmd/anydbver/anydbver.go:769-829`).
- After that, node references are rewritten in this order (`cmd/anydbver/anydbver.go:1347-1423`):
  1. `extra_haproxy_pg`, `extra_haproxy_patroni`, `extra_pgbouncer`, `extra_patroni_standby`: every `nodeN` inside the value becomes that node's IP, looping until no `nodeN` is left (`:1348-1366`).
  2. `extra_minio_url='nodeN[/bucket]'` becomes `https://UIdgE4sXPBTcBB4eEawU:7UdlDzBF769dbIOMVILV@<ns>-<user>-nodeN:9000[/bucket]`. Container name, not IP (`:1388-1404`, constants in `pkg/common/profile.go:24-25`).
  3. Any other value that is exactly `'nodeN'` or `'default'` becomes the IP (`:1408-1423`): `extra_master_ip`, `extra_etcd_ip`, `extra_barman_backup_source`, `extra_kerberos_samba_ip`, `extra_ldap_server_ip`.
- Decimal values such as `'16.4'` are double quoted so Ansible keeps them as strings (`cmd/anydbver/anydbver.go:1649-1658`). Plain integers (`'16'`) are not; the playbook forces `postgresql_version` to a string with `| string` (`playbook.yml:154`), but `percona_postgresql_version` has no such filter (`playbook.yml:43`).
- Duplicate keys on one host line: several keywords set the same variable with `always_add` defaults (`extra_db_password`, `extra_db_user`, `extra_cluster_name`). Ansible INI keeps the last one, so the keyword written last on the node wins. Example: `ppg:16,cluster=a patroni` ends with `cluster_name=cluster1`, because `patroni` appends its own default after `ppg`.

### 1.2 `ansible_arguments` rows (verified with sqlite on a copy of the DB)

| Keyword | Option | Variable | Default | always_add | Read by |
|---|---|---|---|---|---|
| postgresql / percona-postgresql | version | `extra_postgresql_version` / `extra_percona_postgresql_version` | 18 | yes | postgresql role, barman vars |
| both | user | `extra_db_user` | postgres | yes | `pgsqlchk`, LDAP user, barman (no user is created from it in the normal path) |
| both | password | `extra_db_password` | `verysecretpassword1^` | yes | every PG step |
| both | master | `extra_master_ip` | | no | postgresql role, patroni role (first-node test) |
| both | cluster | `extra_cluster_name` | cluster1 | yes | patroni only |
| both | wal | `extra_replication_type` | | no | postgresql role |
| both | logical-db | `extra_pg_logical_db` | | no | replication script (`sbtest` if empty) |
| both | start-db | `extra_start_db` | 1 | yes | patroni role only (`Start etcd`); PostgreSQL itself always starts |
| both | clustercheck | `extra_db_features` | clustercheck | no | postgresql role |
| both | kerberos-server | `extra_kerberos_samba_ip` | | no | postgresql role, Samba script |
| both | sql | `extra_s3sql` | | no | `load_sql_from_s3` module |
| percona-postgresql only | tde | `extra_pg_tde` | file | no | postgresql role |
| percona-postgresql only | tde-wal | `extra_pg_tde_wal` | 1 | no | postgresql role |
| patroni | version | `extra_patroni_version` and `extra_percona_patroni_version` | 3.3.0 | yes | only as an on/off switch; the version is never used |
| patroni | master | `extra_etcd_ip` | | no | patroni role |
| patroni | cluster | `extra_cluster_name` | cluster1 | yes | patroni role |
| patroni | standby | `extra_patroni_standby` | node0 | no | `setup_patroni.sh` |
| repmgr | version | `extra_repmgr_version` | 1 | yes | switch only |
| pgbackrest | version | `extra_pgbackrest_version` | 1 | yes | switch only |
| pgbackrest | s3 | `extra_minio_url` | | no | postgresql role, `minio-client.yaml` |
| pgbackrest | repo | `extra_pgbackrest_repo` | | no | postgresql role (a filesystem path, not a repo host) |
| barman | version | `extra_barman_version` | 1 | yes | switch |
| barman | method | `extra_barman_method` | rsync | yes | `setup_barman.sh` |
| barman | source | `extra_barman_backup_source` | | no | `setup_barman.sh` |
| barman | password, user | `extra_db_password`, `extra_db_user` | defaults | yes | `setup_barman.sh` |
| pgbouncer | version (node list) | `extra_pgbouncer` | | yes | pgbouncer role |
| pgbouncer | password | `extra_db_password` | default | yes | `userlist.txt` |
| haproxy-pg / haproxy-patroni | version (node list) | `extra_haproxy_pg` / `extra_haproxy_patroni` | | yes | haproxy role |

Other variables that change PostgreSQL behaviour and come from other keywords on the same node: `extra_pmm_url` and `extra_pmm_client_version` (`pmm-client`), `extra_ldap_server_ip` (`ldap-master:nodeN`), `extra_nfs_client` and `extra_nfs_client_mount` (`nfs-client`), `extra_percona_haproxy_version` and `extra_percona_haproxy_repo` (`percona-haproxy`).

Variables read by the PG roles but with no `ansible_arguments` row, so unreachable from the CLI: `extra_kerberos_client` (`setup_pg_kerberos.sh`), `extra_samba_ip/pass/sid`, `extra_odyssey_version`, `extra_walg_version`, `extra_pgpool_version`, `extra_backend_ip`, `extra_pg_stat_monitor`, `extra_db_opts_file` for PG, `extra_percona_postgresql_version2`, `extra_postgresql_version2`, `extra_python3_pg_version`, and the `development` value of `extra_db_features`. Everything they drive is dead code (section 6.4).

### 1.3 Role inclusion in `playbook.yml`

All hosts run one play with `strategy: free` (`playbook.yml:1-4`), so nodes progress independently and coordinate only through the polling loops listed in section 5. Order inside a node:

1. Common steps (`playbook.yml:254-327`): fail on unhandled `extra_*` (`:254-273`), fail on SUSE when any software is requested (`:274-282`), el7 vault repo fix (`:287-290`), dnf seed (`:291-300`), `sudo` (`:301-304`), copy `/vagrant/tools`, `/vagrant/configs`, `/vagrant/secret`, `/vagrant/Docker/tools` and install `iproute`/`iproute2` (`common/tasks/copy_files.yaml:1-7`), `ca-certificates` latest on EL (`:312-317`), `alias ll` in `/root/.bash_profile` (`:318-323`).
2. Percona repo: `percona-release-latest.noarch.rpm` on EL with aarch64 patched into `SUPPORTED_ARCHS` (`playbook.yml:334-346`), or `percona-release_latest.generic_all.deb` plus `gnupg2`, `curl` on Debian/Ubuntu (`:349-364`), when `is_percona_repo_required`. For this family that is `percona-postgresql`, `patroni` (any provider of PostgreSQL), `percona-haproxy` and `pmm-client` (`playbook.yml:176-194`).
3. `pmm-client` tasks (`:366-368`), MinIO client tasks when `extra_minio_url` is set, so for every `pgbackrest:s3=` node (`:370-372`), NFS client (`:378-380`), `user_security` for LDAP/Kerberos (`:382-385`).
4. `haproxy` role when any `haproxy-*` (`:387-390`).
5. `pgbouncer` role (`:392-395`).
6. `postgresql` role when `pg`, `ppg` (or the unreachable odyssey, wal-g, pgpool) (`:397-400`). `pgbackrest`, `repmgr`, `pg_tde`, clustercheck and the PMM PostgreSQL step all live inside this role.
7. `barman` role (`:402-405`).
8. `patroni` role (`:407-410`).

Consequence: `pgbackrest` or `repmgr` on a node without `pg`/`ppg` installs and configures nothing, silently (`roles/postgresql/tasks/main.yml:164-168, 222-226` are inside the role).

## 2. postgresql and percona-postgresql

### 2.1 Version row selection

`roles/postgresql/vars/main.yml:40`:

```sql
select * from {percona_|''}postgresql_version
where version like '<version>%' and os='<dist>' and arch='<ansible_architecture>'
ORDER BY CAST(SUBSTR(version,1,INSTR(version,'.')-1) as integer) DESC,
         CAST(SUBSTR(version,INSTR(version,'.')+1, INSTR(SUBSTR(version,INSTR(version,'.')+1),'.')-1 ) AS INTEGER) DESC,
         CAST( SUBSTR(version, INSTR(version,'.')+1+ INSTR(SUBSTR(version,INSTR(version,'.')+1),'.')  ) AS INTEGER) DESC,
         CAST(SUBSTR(version, INSTR(version,'-')+1) AS INTEGER) DESC,
         version DESC LIMIT 1
```

- Table `percona_postgresql_version` when `ppg` is on the node, else `postgresql_version` (`:40`). The lookup runs only when one of them is set (`:41-44`).
- `dist` comes from `playbook.yml:11-20` (`el7`, `el8`, `el9`, `el10`, `sles15`, `sles16`, or the Debian/Ubuntu codename).
- `version like '16%'` is a plain prefix match: `pg:1` matches 10 to 19.
- Results of this query on the current DB (x86_64):

| Request | el8 | el9 | el10 | jammy | noble | bookworm |
|---|---|---|---|---|---|---|
| pg:16 | 16.16-2 | 16.16-1 | 16.16-1 | 16.16-1.pgdg22.04+1 | 16.16-1.pgdg24.04+1 | 16.16-1.pgdg12+1 |
| pg:18 | 18.7-2 | 18.7-1 | 18.7-1 | 18.7-1.pgdg22.04+5 | 18.7-1.pgdg24.04+5 | 18.7-1.pgdg12+5 |
| pg:19 (unpinned default) | **no row** | 19.0-1 | 19.0-1 | 19.0-2... | 19.0-2... | 19.0-2... |
| ppg:17 | 17.12.1-10.2 | 17.12.1-10.3 | 17.12.1-10.2 | no table rows | no table rows | no table rows |

- `percona_postgresql_version` has rows only for el7, el8, el9, el10. `postgresql_version` has el7, el8, el9, el10, jammy, noble, bookworm.
- The barman role runs the same query without the `arch` filter (`roles/barman/vars/main.yml:3`), so on a mixed-arch DB it can pick an aarch64 row on an x86_64 node. It only uses `repo_url` from it.

Row columns used: `packages` (pipe-separated), `repo_url` (PGDG repo RPM, EL), `repo_file`, `repo_enable_str` (`ppg-NN` for Percona, a `deb ...` line for Debian/Ubuntu), `systemd_service` (`postgresql-NN` on EL, `postgresql` on Debian/Ubuntu). `debug_packages` is never read.

Package lists per row type:

- PGDG EL: `postgresqlNN-server-<ver>PGDG.rhelX[.Y]|postgresqlNN-contrib-<ver>PGDG.rhelX[.Y]`. The client and libs come in as dependencies at the same version-release.
- Percona EL: `percona-postgresqlNN-libs|percona-postgresqlNN|percona-postgresqlNN-server|percona-postgresqlNN-contrib`, each pinned with `.elX.x86_64`.
- PGDG Debian/Ubuntu: `postgresql-NN=<debver>` only. `postgresql-client-NN`, `postgresql-common`, `libpq5` and friends are **not pinned** and come at whatever version the repo serves at deploy time.

### 2.2 Install (everything before `install_only`, `roles/postgresql/tasks/main.yml:1-226`)

EL (el7, el8, el9, el10):

1. `epel-release` (`main.yml:10-15`).
2. `ppg`: `percona-release enable <repo_enable_str>` (for example `ppg-18`), skipped if `repo_file` exists (`main.yml:26-30`). The Percona release package came from `playbook.yml:337-341`.
3. `pg`: install the PGDG repo RPM from `repo_url` with GPG off (`main.yml:35-40`), then rewrite `/etc/yum.repos.d/pgdg-redhat-all.repo`: `gpgcheck` and `repo_gpgcheck` set to `0` (`main.yml:45-50`), `$releasever_major.$releasever_minor` replaced by `$releasever` (`main.yml:56-61`). For 9.5 and 9.6 a `[pgdg95]` / `[pgdg96]` block is appended (`main.yml:63-87`).
4. el8 only, `pg` or `ppg`: `dnf -qy module disable postgresql` and marker `/root/dist-postgresql.disabled` (`main.yml:89-93`).
5. Install `packages`, with every `PGDG.rhelX.Y` suffix rewritten to the glob `PGDG.rhelX*` so any RHEL minor rebuild matches (`main.yml:132-136`). So the installed release suffix (`rhel9.8` or a later `rhel9.9`) depends on what PGDG serves that day.
6. `tde` (ppg only): pre-check fails unless ppg, major 17 or later, RedHat family, no `master=`, and value `file` or `vault` (`main.yml:138-149`); then install `percona-pg_tde<maj>` (`main.yml:151-155`).
7. `repmgr` with `pg` (not `ppg`): package `repmgr_<maj>` from PGDG (`main.yml:164-168`).
8. `pmm-client` with ppg 11, 12 or 13: `percona-pg-stat-monitor<maj>` (`main.yml:170-174`).
9. `pgbackrest`: package `percona-pgbackrest` with ppg, `pgbackrest` (PGDG/EPEL) with pg (`main.yml:222-226`). Not versioned.

Debian/Ubuntu (jammy, noble, bookworm; `pg` only):

1. `gpg` (`main.yml:95-97`), `apt_key` from `https://www.postgresql.org/media/keys/ACCC4CF8.asc` (`main.yml:99-103`).
2. `/etc/apt/sources.list.d/pgdg.list` with `deb https://apt-archive.postgresql.org/pub/repos/apt <dist>-pgdg-archive main`, always (`main.yml:105-110`).
3. `/etc/apt/sources.list.d/<basename of repo_file>` (`pgdg-main.list` or `pgdg-archive.list`) with `repo_enable_str` (`main.yml:111-121`). The DB rows name `/etc/apt/sources.d/`, the role uses only the basename.
4. `apt update` (`main.yml:123-126`), then install `packages` (`main.yml:132-136`). The Debian package creates and starts cluster `<maj>/main` itself.

`ppg` on Debian/Ubuntu cannot work: there are no rows, so `package_info['repo_enable_str']` fails at `main.yml:26-30`, and the `pkg` fallback only defines `focal` with Percona 13 era URLs (`vars/main.yml:5, 28-35`).

Paths: `pg_conf_dir` and `pg_data_dir` are `/var/lib/pgsql/<maj>/data` on EL, `/etc/postgresql/<maj>/main` and `/var/lib/postgresql/<maj>/main` on Debian/Ubuntu (`vars/main.yml:37-38`). `maj` is `9.5`, `9.6` or the leading integer (`vars/main.yml:3`).

`pg_systemd_svc` is the row's `systemd_service` (`vars/main.yml:47`): `postgresql-<maj>` on EL, `postgresql` (the wrapper unit) on Debian/Ubuntu.

The `install_only` split is `main.yml:228-230`. Cache images (`cmd/anydbver/cacheimage.go:45-55`) are built only when every keyword on the node is in the list `percona-postgresql`, `postgresql`, `patroni` (plus the MySQL and MongoDB servers). A node with `pgbackrest`, `repmgr`, `pgbouncer` and so on always installs from scratch.

### 2.3 Configure (`roles/postgresql/tasks/setup.yaml`)

The block at `setup.yaml:4-98` runs only when `/root/<basename db_opts_file>.applied` does not exist. For PostgreSQL `db_opts_file` is always empty, so the path tested is `/root/.applied` and the block always runs (`setup.yaml:2-5`).

1. Drop-in `/etc/systemd/system/<pg_systemd_svc>.service.d/override.conf` with `[Service]\nKillMode=process`, `daemon-reload` (`setup.yaml:7-19`).
2. `systemctl stop <systemd_service>` (`setup.yaml:20-22`).
3. Initialise, only without patroni and with a password (always true), guarded by `creates: /root/.pgpass` (`setup.yaml:24-43`). One shell line joined with `;`, so a failing command does not fail the task:
   - `/tmp/root-pw.txt` holds the password (`/tmp` is a tmpfs in anydbver containers, so the file is lost on restart).
   - Appends `export PGUSER=postgres PGHOSTADDR=<ip> PGHOST=<ip>` to `/root/.bash_profile`; the IP is expanded at deploy time.
   - EL: `PGSETUP_INITDB_OPTIONS="--pwfile=/tmp/root-pw.txt [-A md5]" /usr/pgsql-<maj>/bin/postgresql-<maj>-setup initdb`. `-A md5` is added only when `pmm-client` is on the node. Without it the PGDG setup script's default applies (local `peer`, host `ident`, and the role comments out the `ident` host lines in the next steps).
   - Debian/Ubuntu: the same command does not exist and fails silently; the cluster made by the package is kept.
   - `pg_hba.conf`: the line `local all all peer` gets a second line `local all repmgr md5` after it (only matches without `-A md5`); appended: `host all all 0.0.0.0/0 md5` (or `ldap ldapurl="ldap://<ldap ip>:389/dc=percona,dc=local?uid?sub"` with `ldap-master`), `host replication all 0.0.0.0/0 md5`, `host replication all 127.0.0.1/32 md5`, `host replication all ::1/128 md5`, `host all all 127.0.0.1/32 md5`, `host all all ::1/128 md5`; then every line matching `^host.*ident` is commented out.
   - `postgresql.conf`: appends `listen_addresses = '*'`.
   - `/root/.pgpass` (0600): `<node ip>:5432:*:postgres:<pw>` and `127.0.0.1:5432:*:postgres:<pw>`.
4. `wal=logical`: appends `wal_level = logical` to `postgresql.conf`, marker `/root/wal_level_logical.applied` (`setup.yaml:53-59`).
5. `kerberos-server=nodeN`: `setup_pg_kerberos_samba.sh <samba ip> <pw> <maj>` (`setup.yaml:67-71`), see 2.6.
6. Primary or `wal=logical`, no patroni: `systemctl enable --now <systemd_service>` (`setup.yaml:73-76`). Debian/Ubuntu: `ALTER USER postgres WITH PASSWORD '<pw>'` via `sudo -u postgres psql` (`setup.yaml:78-81`).
7. Replica (`master=`), no patroni: `setup_postgresql_replication.sh <wal or streaming_physical_slots> <master ip> postgres <pw> postgres <pg_data_dir> postgresql-<maj> <logical-db>` (`setup.yaml:83-98`), see 2.4.
8. Outside the block: `systemctl enable --now <systemd_service>` again, no patroni (`setup.yaml:100-103`).
9. `tde`: `pg_tde.yaml` (`setup.yaml:105-107`), see 2.5.
10. `ldap-master` on the node: `sudo -u postgres createuser <db_user>; sudo -u postgres psql -c 'grant all on database postgres to <db_user>'` (`setup.yaml:109-114`). With the default user `postgres` the `createuser` fails and only the grant runs.
11. `pmm-client`: `setup_pmm.sh <soft> postgres <pw> pmm_user <pw> <pg_systemd_svc> <yes|no>` (`setup.yaml:134-138`). On a primary it creates `pmm_user` with `pg_monitor`, sets `shared_preload_libraries` by `ALTER SYSTEM` (`pg_stat_statements`, or `pg_stat_monitor, pg_stat_statements` for ppg 11 to 13), restarts, creates database `pmm_user` and extension `pg_stat_statements` in `postgres` and `pmm_user` (`tools/setup_pmm.sh:10-27`), then `pmm-admin add postgresql ... postgres-$(hostname -f) <ip>:5432` (`tools/setup_pmm.sh:29-34`). On a replica only `pmm-admin add` runs. Marker `/root/pmm-postgresql.applied`.
12. `clustercheck`: see 2.7.
13. `pgbackrest`: see 4.
14. `sql=<url>`: the `load_sql_from_s3` module pipes a SigV4 signed GET into `psql -U postgres -h 127.0.0.1` (`setup.yaml:302-306`, `library/load_sql_from_s3:14-60`). It does not wait for PostgreSQL (only the MySQL client has a wait, `:47-49`). The value is not rewritten unless it is exactly `nodeN`, so it must be a full URL.
15. `repmgr`: see 3.

### 2.4 Replication (`tools/setup_postgresql_replication.sh`)

- Waits for `psql -c "SELECT 1"` against the primary as `postgres` with the password, every 1 s, **no timeout** (`:13-15`).
- `SERVER_ID` is the node IPv4 as a 32-bit integer (`:11`).
- Streaming (default type `streaming_physical_slots`):
  1. On the primary, create physical slot `slot_<SERVER_ID>` if missing (`:20-29`).
  2. `systemctl stop <unit>`; `rm -rf <PGDATA>/*` (`:30-31`).
  3. `pg_basebackup -S slot_<id> -D <PGDATA> -Fp -P -Xs -Rv` in the background (no slot for 9.x) while a concurrent `CHECKPOINT` is sent to the primary to avoid waiting for a spread checkpoint (`:32-43`).
  4. `chown -R postgres:postgres`; for 9.x append `primary_slot_name` to `recovery.conf` (`:44-49`). On 12+ `-R` writes `standby.signal` and `primary_conninfo` (and `primary_slot_name`) into `postgresql.auto.conf`.
  5. Marker `/root/replication.configured`; the role starts the unit afterwards.
- Logical (`wal=logical` on the replica):
  1. On the primary: role `sbtest` with the password, database `<logical-db or sbtest>`, `GRANT ALL`, publication `<db>_publication FOR ALL TABLES` (`:56-63`).
  2. `pg_dump -s` of that DB to `/root/<db>.schema.sql` (`:64`).
  3. Same role and DB on the local node, schema loaded, then `CREATE SUBSCRIPTION <db>_<SERVER_ID>_subscription CONNECTION 'host=<master> port=5432 password=<pw> user=postgres dbname=<db>' PUBLICATION <db>_publication` (`:66-74`).
  4. The replica is a full read-write primary of its own (it was started at step 6 of 2.3).
- Any other `wal=` value does nothing and leaves no marker.

### 2.5 Transparent Data Encryption (`roles/postgresql/tasks/pg_tde.yaml`)

`tde` or `tde=vault` on `ppg` 17+ on EL, primary only, no patroni.

- `tde=vault` (`:10-129`): install `unzip`; download `https://releases.hashicorp.com/vault/2.2.2/vault_2.2.2_linux_<amd64|arm64>.zip` into `/usr/local/bin` (`vars/main.yml:50`); `/etc/vault.d` and `/var/lib/vault` 0700; `/etc/vault.d/vault.hcl` (listener `127.0.0.1:8200`, TLS off, file storage, `disable_mlock`); `/usr/local/bin/vault-unseal.sh`; `/etc/systemd/system/vault.service` (`Before=<pg unit>`, `ExecStartPost` unseal, `Restart=on-failure`); drop-in `<pg unit>.service.d/vault.conf` with `Wants=`/`After=vault.service`; start and enable vault; `vault operator init -key-shares=1 -key-threshold=1` to `/etc/vault.d/init.json` (0600); KV v2 mount `tde`; policy `tde-policy`; periodic token (768h) in `/var/lib/pgsql/vault-token` owned by postgres, 0600.
- Both: `ALTER SYSTEM SET shared_preload_libraries` adding `pg_tde` to the current value, restart (`:131-140`). Then `CREATE EXTENSION pg_tde` in `postgres` and `template1`, key provider `anydbver-file` (`/var/lib/pgsql/keyring.per`) or `anydbver-vault`, principal key `anydbver-key` created and set as default; marker `/root/pg_tde.configured` (`:142-160`).
- `tde-wal`: `ALTER SYSTEM SET pg_tde.wal_encrypt = on`, restart, marker `/root/pg_tde_wal.configured` (`:162-171`). `tde-wal` without `tde` does nothing.

### 2.6 Kerberos (`kerberos-server=nodeN`, Samba AD)

`kerberos-server` sets `extra_kerberos_samba_ip`, so it pairs with the Samba based `kerberos` keyword (row `kerberos|version|extra_kerberos_samba`), not with MIT Kerberos. `tools/setup_pg_kerberos_samba.sh`:

- Installs `krb5-workstation` (EL) or `krb5-user` (Debian) at configure time (`:11-15`).
- Waits up to 60 x 5 s for `/root/kerberos-samba.configured` on the Samba node over root SSH with `/vagrant/secret/id_rsa`, and carries on anyway after 300 s (`:17-23`).
- Copies `/etc/krb5.conf` from the Samba node and appends `    <hostname> = EXAMPLE.NET` (`:26-27`).
- On the Samba node: user `postgressvc_<hostname>` with password `SvcPassword2026`, SPN `postgres/<hostname>`, keytab exported and copied to `/etc/postgres.keytab` (postgres, 0600) (`:30-38`).
- Inserts `host all all 0.0.0.0/0 gss include_realm=0 krb_realm=EXAMPLE.NET` as line 1 of `/var/lib/pgsql/<maj>/data/pg_hba.conf`, appends `krb_server_keyfile = '/etc/postgres.keytab'`, `systemctl restart postgresql-<maj>`, creates role `dbauser01` (`:41-51`). EL paths are hard-coded, so Debian/Ubuntu nodes get a broken setup.
- Runs before the replica's base backup, so on a replica the GSS changes are wiped by `rm -rf $PGDATA/*`.

### 2.7 clustercheck (`roles/postgresql/tasks/setup.yaml:146-177`)

- `/usr/local/bin/pgsqlchk` (0755) from `roles/postgresql/templates/pgsqlchk.j2`. It runs `psql -U <db_user> -h <node ip> -t -c "select pg_is_in_recovery()"` with `PGPASSWORD` in clear text and prints an HTTP 200 (primary), 206 (standby) or 503 response (`pgsqlchk.j2:16-51`).
- `xinetd` installed at configure time; `/etc/xinetd.d/pgchk` (port 9200, user `nobody`) from `roles/haproxy/files/pgchk`; drop-in `/etc/systemd/system/xinetd.service.d/ulimit.conf` with `LimitNOFILE=1024`; xinetd restarted and enabled.

## 3. repmgr (`roles/postgresql/tasks/setup.yaml:308-395`)

Only with `pg` on EL (PGDG). With `ppg`, every repmgr task is skipped (`main.yml:165`, `setup.yaml:309, 355`) and nothing tells the user.

Primary (`setup.yaml:308-351`):

1. Wait for local `pg_isready`, every 1 s, no timeout.
2. Append to `/etc/repmgr/<maj>/repmgr.conf`: `node_id=10+N` (N from the hostname `nodeN`, `default` treated as 0), `node_name=<hostname>`, `conninfo='host=<hostname> user=repmgr dbname=repmgr connect_timeout=2'`, `data_directory`, `failover=automatic`, `promote_command`, `follow_command`, `service_*_command` with `sudo systemctl ... postgresql-<maj>`, `service_promote_command` with `pg_ctl promote`.
3. Append four `postgres ALL = NOPASSWD: /usr/bin/systemctl start|restart|reload|stop postgresql-<maj>` lines to `/etc/sudoers`.
4. `/var/lib/pgsql/.pgpass` `*:*:*:*:<pw>` (postgres, 0600).
5. Superuser `repmgr` with password, database `repmgr`.
6. Append `hot_standby = on` and `shared_preload_libraries = 'repmgr'` to `postgresql.conf`, restart, wait, `repmgr primary register` in a retry loop (1 s, no timeout).
7. `systemctl enable repmgr-<maj>`, `start`.

Replica (`setup.yaml:354-395`): by then the replica is already a streaming standby from 2.4.

1. Same `.pgpass`, `repmgr.conf` (`node_id= ...` with a space) and sudoers lines.
2. Wait for local `pg_isready -U repmgr -d repmgr`, then for the primary, 1 s, no timeout.
3. Stop PostgreSQL, `repmgr -h <master> -U repmgr -d repmgr standby clone --force --fast-checkpoint`, start, `repmgr standby register -F` in a retry loop.
4. `systemctl enable repmgr-<maj>`; start it up to 10 times with 3 s sleeps.

`conninfo` uses the bare hostname `nodeN`. This resolves across containers because Docker's embedded DNS lists the `--hostname` among the container's `DNSNames` (live, Docker 29.0.1: `"DNSNames":["cs0066108-zelmar-node2","28bf0a43a507","node2"]`; `getent hosts node1` from node0 answers through DNS, `/etc/hosts` has only the local entry). The containers are created with `--hostname <node>` on the namespace network (`cmd/anydbver/anydbver.go:618-628`).

## 4. pgBackRest (`roles/postgresql/tasks/setup.yaml:215-300`)

- Repo path: `repo=` if given, else `<nfs mount>/pgbackrest` with `nfs-client`, else `/var/lib/pgbackrest` (`:218-224`). `repo=` is a filesystem path, not a repo host: the brief's "repo host" wording is wrong.
- Without `s3=`: `/etc/pgbackrest.conf` (root:postgres, 0660) with `[global] repo1-path=<path>`, `repo1-retention-full=2`, `[db] pg1-path=/var/lib/pgsql/<maj>/data`, `pg1-port=5432`, plus comment lines with example commands (`:225-243`). A custom or NFS path is created with mode 0777 (`:244-253`).
- With `s3=nodeN[/bucket]`: `/etc/pgbackrest.conf` with `repo1-path = /pgbackrest/repo1`, `repo1-type=s3`, endpoint and `repo1-storage-host` = MinIO container name, `repo1-storage-port=9000`, bucket **always** `backup` (the `/bucket` part of `s3=` is ignored), `repo1-s3-verify-tls=n`, key and secret from the URL userinfo, region `us-east-1`, `repo1-s3-uri-style=path`, `repo1-retention-full=2` (`:254-282`). The bucket is created by the MinIO docker-image setup (`pkg/unmodified_docker/minio.go:18-74`, default `ANYDBVER_MINIO_BUCKET`).
- `pg1-path` is the EL path on every OS.
- Without patroni: append a `blockinfile` block to `postgresql.conf` with `archive_mode = 'on'`, `archive_command = 'pgbackrest --stanza=db archive-push %p'`, `archive_timeout = '60'`; restart and enable the unit; then `sudo -u postgres pgbackrest stanza-create --stanza=db --log-level-console=info` (`:283-300`). The stanza is `db` (the agent skill docs say `main`, which is wrong).
- With patroni: no archive block, no restart here; the patroni role creates the stanza on the node with no `master=` after Patroni reports `running` (section 5.4).
- `s3=` also triggers `roles/tools_and_monitoring/tasks/minio-client.yaml:1-10` on the node: extract `/vagrant/secret/minio-certs.tar.gz` (absent in the shipped `secret/`, so it fails silently), copy a CA, `update-ca-trust`, download `mc` for linux-amd64 into `/usr/local/bin/mc`, and append `export MC_HOST_minio=https://<fixed keys>@minio.percona.local:9443` to `/root/.bashrc`. This alias points at a host that does not exist in docker deploys.

## 5. Patroni and etcd

### 5.1 Install (`roles/patroni/tasks/main.yml:1-19`)

- el8: install `https://repo.percona.com/ppg-16.2/yum/release/8/RPMS/x86_64/etcd-3.5.12-1.el8.x86_64.rpm`, GPG off (`main.yml:4-9`). x86_64 only.
- `package: etcd` on every OS (`main.yml:11-14`); on el9/el10 it comes from whichever enabled repo has it (Percona `ppg-NN` with ppg, otherwise PGDG or EPEL; not confirmed live).
- `tools/install_patroni.sh` (`main.yml:16-19`): `yum install -y epel-release findutils`; if `yum info percona-patroni` succeeds, `yum install -y percona-patroni python3-python-etcd etcd`, else `yum install -y patroni-etcd` (`install_patroni.sh:4-11`). The version option (3.3.0) is never used, so the Patroni version is whatever the repo serves at deploy time. The `creates:` value is a literal string with no Jinja braces, so it never exists and the script always runs.
- `yum` only: Patroni on Debian/Ubuntu fails.
- The postgresql role on a patroni node installs PostgreSQL, creates the `KillMode=process` drop-in, stops the unit, and skips initdb, replication and every start (`setup.yaml:25, 74, 79, 84, 101, 106, 135`).

### 5.2 etcd (`tools/setup_etcd.sh`, called from `roles/patroni/tasks/setup.yaml:1-12`)

- The first node is the one without `extra_master_ip` (the `master=` of `pg`/`ppg`, not of `patroni`). Its member name is `<cluster>-0`; it writes `/etc/etcd/etcd.conf` (env style) and `/etc/etcd/etcd.conf.yaml`, state `new`, token = DB password, data dir `/var/lib/etcd/postgres.etcd`, peer `http://<ip>:2380`, client `http://<ip>:2379,http://localhost:2379` (`setup_etcd.sh:7-30`).
- Joining nodes (`throttle: 1`, so one at a time across hosts): stop etcd, wipe `/var/lib/etcd/*`; wait while `member list` on the first node shows `unstarted` (2 s), then until at least one started member (3 s); both loops have no timeout (`setup_etcd.sh:31-38`). Member name `<cluster><$RANDOM>-<last id + 1>` (`:40-41`), where "last" is the last line of `member list -w fields`, ordered by member ID, not by name. Busy loop without sleep to build `INITIAL_CLUSTER` (`:42-47`). Writes both config files with state `existing`, then `member add` retried every 5 s (`:48-70`).
- `systemctl start etcd` with up to 5 tries, 5 s apart, then `sleep 3` (`:73-84`). The marker in `creates:` (`/etc/etcd/etcd.conf.bak`) is never written.
- `systemctl start etcd` again when `start_db == '1'` (`setup.yaml:14-17`). etcd is started, never enabled.

### 5.3 Patroni config (`tools/setup_patroni.sh`)

- Reads `ETCD_NAME` from `/etc/etcd/etcd.conf`; the config is `/etc/patroni/<ETCD_NAME>.yml` (`:8-10`). So the file name and the Patroni member name are `cluster1-0` on the first node and random (`cluster1<RANDOM>-1`) on the others.
- `PG_BIN=$(ls -d /usr/pgsql-*/bin|tail -n 1)`, `PG_DATA=$(ls -d /var/lib/pgsql/*/data|tail -n 1)` (`:12-13`): EL paths.
- `localectl set-locale LANG=en_US.UTF-8` (`:19`), `/etc/patroni` (postgres), `/home/postgres/archived` (`:21-24`).
- Archive commands: pgBackRest if `/usr/bin/pgbackrest` or `/usr/sbin/pgbackrest` exists, else `cp` into `/home/postgres/archived` (`:27-33`).
- `/tmp/pgpass0` `*:*:*:*:<pw>` (postgres, 0600) (`:35-39`); PATH line appended to `/etc/profile.d/sh.local` (`:43`).
- `/usr/local/bin/setup_cluster.sh`, Patroni's `post_init`: waits for local `psql`, then `CREATE USER replicator WITH REPLICATION ENCRYPTED PASSWORD '<pw>'` (`:45-53`).
- `standby=nodeN`: `standby_cluster: {host: <ip>, port: 5432}` under `bootstrap.dcs`; before writing the config, wait up to 120 x 5 s for `psql -U replicator -h <ip> -d postgres`, then carry on even if it never answered (`:58-76`).
- YAML (`:78-158`): `scope: <cluster>`, `name: <ETCD_NAME>`, REST `0.0.0.0:8008` advertised on `<ip>:8008`, `etcd3.host: <ip>:2379` (the local member), DCS `ttl: 30`, `loop_wait: 10`, `retry_timeout: 10`, `maximum_lag_on_failover: 1048576`, `use_pg_rewind`, `use_slots`, parameters `wal_level: replica`, `hot_standby`, `max_wal_senders: 10`, `max_replication_slots: 10`, `wal_log_hints`, `archive_mode: on`, `archive_timeout: 600s`, `archive_command`, `recovery_conf.restore_command`; initdb `encoding: UTF8`, `data-checksums`; `pg_hba` lines for `replicator` (local net md5, `0.0.0.0/0` md5, `127.0.0.1/32` trust) and `all all` (local net, `0.0.0.0/0`, md5); `post_init`; `users.admin` (createrole, createdb; ignored by Patroni 4.x, which dropped `bootstrap.users`); `postgresql.listen 0.0.0.0:5432`, `data_dir`, `bin_dir`, `pgpass: /tmp/pgpass0`, superuser `postgres` and replication `replicator` with the DB password, `unix_socket_directories: '/var/run/postgresql'`; watchdog off; tags all false. Owned by postgres, 0600.
- `export PATRONICTL_CONFIG_FILE=/etc/patroni/<name>.yml` appended to `/etc/profile` (`:163`).
- `/etc/systemd/system/patroni.service` (User postgres, `ExecStart=<patroni path> <cfg>`, `KillMode=process`, `TimeoutSec=30`, `Restart=no`), `daemon-reload`, `systemctl start patroni` (not enabled), marker `/root/patroni.configured` (`:167-219`).

### 5.4 After Patroni starts (`roles/patroni/tasks/setup.yaml:24-50`)

- With `pgbackrest` on the node without `master=`: poll `curl localhost:8008/health` for `state == running` plus `psql SELECT 1`, 120 x 2 s, fail after 240 s; then `stanza-create --stanza=db`, marker `/root/pgbackrest-stanza.created`.
- With `pmm-client`: `tools/setup_pmm_patroni.sh <pw>`: wait 180 x 2 s for `running`; on the leader or standby leader create `pmm_user` (pg_monitor), database `pmm_user`, extension `pg_stat_statements`; on replicas wait up to 60 x 2 s for the role to replicate; then `pmm-admin add postgresql --cluster=<cluster> --custom-labels=role=<role> postgres-$(hostname) <ip>:5432` (`setup_pmm_patroni.sh:13-83`).

### 5.5 Who becomes leader

Replicas start Patroni without waiting for node0's Patroni; each Patroni talks to its own etcd member. The first Patroni to take the `initialize` key in etcd bootstraps the cluster. node0 usually wins because the others wait for node0's etcd first, but nothing guarantees it. If another node wins, the pgBackRest `stanza-create` on node0 (5.4) runs against a replica.

## 6. Barman (`roles/barman/tasks/main.yml`, `tools/setup_barman.sh`)

Install (`main.yml:1-66`): `epel-release` (EL), PGDG repo only if `pg` is also on the barman node (`:22-27`), el8 module disable when pg/ppg on the node, Debian apt steps, then `barman`, `barman-cli`, `cronie`. With barman alone on the node, barman comes from EPEL. `cronie` does not exist on Debian/Ubuntu, so barman is EL only in practice. No version pinning.

Configure (`main.yml:68-72`), only with `source=`: `setup_barman.sh <method> <source ip> <db_user> <db_password>`, marker `/root/barman_configured`. There is no `install_only` split in this role.

- Reads the PG node's hostname over root SSH with `/vagrant/secret/id_rsa`; exits 1 if empty (`setup_barman.sh:6-17`). The barman "server" name is that hostname (`node0`).
- Config `/etc/barman.d/<hostname>.conf` (or `/etc/barman/conf.d/`), copied from the package's template (`:8-12`). Starts and enables `crond` (`:102-103`). The package's cron job runs `barman cron` every minute.
- `streaming-only` (`:105-120`): install `postgresql-server` if no `/usr/pgsql-*/bin` (EL AppStream build); copy `streaming-server.conf-template`; sed `conninfo` to `host=<ip> user=<user> dbname=postgres password=<pw>`; the second sed rewrites `streaming_conninfo = host=pg user=streaming_barman` into a second `conninfo = ...` line, so `streaming_conninfo` is lost; section renamed from `[streaming-server]`; append `path_prefix` and `create_slot = auto`; `barman receive-wal --create-slot <hostname>` with no wait for PostgreSQL; `sleep 60`; `CHECKPOINT; SELECT pg_switch_wal()` on the PG node.
- `rsync` (`:121-136`): copy `ssh-server.conf-template`; `ssh_command = ssh postgres@<ip>`, `conninfo = host=<hostname> user=<user> dbname=postgres password=<pw>`, section renamed from `[ssh]`; then:
  1. `wait_pg_ready`: over SSH, add `*:*:*:<user>:<escaped pw>` to the postgres home `.pgpass` and loop on `sudo -u postgres psql -w -c "SELECT 1"` every 1 s, no timeout (`:22-43`).
  2. barman key pair (`~barman/.ssh/id_rsa`) appended to `~postgres/.ssh/authorized_keys` on the PG node (`:45-61`).
  3. postgres key pair generated on the PG node, appended to `~barman/.ssh/authorized_keys`, and one SSH from the PG node back to `barman@<barman ip>` to record the host key (`:63-73`).
  4. `dnf install -y barman-cli` **on the PG node** (`:75-79`).
  5. `ALTER SYSTEM SET archive_command = 'barman-wal-archive -U barman <barman ip> <hostname> %p'`, `archive_mode = on`, restart `postgresql-*.service` on the PG node (`:81-89, 134`).
  6. `CHECKPOINT; SELECT pg_switch_wal()` (`:91-96, 135`).
- No `barman check`, `barman backup` or `switch-wal --force --archive` is run. Test 43/44 run `sleep 60; barman backup node0`.

## 7. pgbouncer (`roles/pgbouncer`)

- EL: install `https://download.postgresql.org/pub/repos/yum/reporpms/EL-<major>-x86_64/pgdg-redhat-repo-latest.noarch.rpm` (x86_64 hard-coded), fix `$releasever` paths (`tasks/main.yml:3-16`). Unlike the postgresql role, GPG checks are left on.
- Install `pgbouncer` and `postgresql` (`:18-23`). On EL, `postgresql` is the AppStream client (PGDG has no package of that name), so its version depends on the OS default stream.
- `/etc/pgbouncer/pgbouncer.ini` (`templates/pgbouncer.ini.j2:1-14`): `[databases] * = host=<first node in the list> port=5432`; listen `0.0.0.0:6432`, `auth_type = md5`, `auth_file = /etc/pgbouncer/userlist.txt`, `pool_mode = transaction`, `max_client_conn = 100`, `default_pool_size = 20`, `logfile = /var/log/pgbouncer/pgbouncer.log`, `pidfile = /var/run/pgbouncer/pgbouncer.pid`, `admin_users = postgres`. Only the first node of `pgbouncer:a,b,c` is used (`vars/main.yml:3-4`).
- `/etc/pgbouncer/userlist.txt`: `"postgres" "<password in clear>"`.
- `systemctl restart` and enable `pgbouncer`. No wait for the backend.

## 8. HAProxy for PostgreSQL (`roles/haproxy`)

- OS `haproxy` package (1.8 on el8, 2.4 on el9), or with `percona-haproxy:<ver>[,repo=]`: patch `SUPPORTED_ARCHS`, `percona-release enable <repo> release` with repo `ppg-17` for PostgreSQL when 2.x and no `repo=`, `pdpxc-97-lts` for 3.x, then `percona-haproxy-<ver>*` (EL) or `percona-haproxy=*<ver>*` (apt) (`tasks/main.yml:10-39`).
- Template by priority galera, then patroni, then pg (`tasks/main.yml:41-44`); node list from `vars/main.yml:3`. Restart and enable; print `haproxy -v` (`:46-59`).
- `haproxy-pg` (`templates/haproxy.postgres.cfg.j2:1-40`): `maxconn 100`, tcp mode, stats on `*:8404/stats`; `listen pgReadWrite` on `*:5432` with `option httpchk`, `expect status 200`; `listen pgReadOnly` on `*:5433` expecting 206; servers `pgN <ip>:5432 check port 9200`, `inter 3s fall 3`. Needs `clustercheck` on every backend.
- `haproxy-patroni` (`templates/haproxy.patroni.cfg.j2:1-43`): same globals and stats; frontend/backend `pgReadWrite` on 5432 with `GET /primary`, `pgReadOnly` on 5433 with `GET /replica`, `check port 8008`, `inter 3s fall 3 rise 2 on-marked-down shutdown-sessions`, `maxconn 100` per server.

## 9. OS support matrix

| Keyword | el7 | el8 | el9 | el10 | jammy / noble / bookworm | sles15/16 |
|---|---|---|---|---|---|---|
| postgresql primary | yes (PG up to the el7 rows) | yes (no PG 19, so unpinned `pg` fails) | yes | yes | yes | fails early (`playbook.yml:274-282`) |
| postgresql streaming replica | yes | yes | yes | yes | likely broken: the script stops `postgresql-<maj>`, a unit that does not exist there, then wipes the data dir of a running server (`setup.yaml:96`) | no |
| percona-postgresql | yes (up to 16) | yes | yes | yes | no rows, role fails | no |
| tde / tde=vault | no (<17) | ppg 17+ | ppg 17+ | ppg 17+ | refused by the pre-check | no |
| patroni | untested | yes (etcd RPM x86_64 only) | yes | yes | no (`yum` in `install_patroni.sh`) | no |
| repmgr | pg only | pg only | pg only | pg only | no (package `repmgr_<maj>` is a PGDG EL name) | no |
| pgbackrest | yes | yes | yes | see 10.1 (fails on `pg` without patroni) | fails (see 10.1) | no |
| barman | yes | yes | yes | yes | no (`cronie`, `dnf`) | no |
| clustercheck | yes | yes | xinetd availability not verified | not verified | yes (xinetd in archive) | no |
| pgbouncer | yes | yes | yes | yes | yes (OS packages, see 10.1 for log paths) | no |
| haproxy-pg / haproxy-patroni | yes | yes | yes | yes | yes | no |

aarch64: the PGDG repo RPM for pgbouncer, the el8 etcd RPM and `mc` are x86_64 URLs; the version tables have aarch64 rows for el8, el9, el10 and bookworm.

## 10. Bugs, dead code and surprises

### 10.1 Bugs that change the end state or fail the deploy

1. **Unpinned `pg` on the default OS fails.** `pg` resolves to series 19 (`cmd/anydbver/anydbver.go:1087-1098`), the default OS is el8 (`pkg/common/images.go:78`), and `postgresql_version` has no el8 row for 19. `validateDeployVersions` skips unpinned versions (`cmd/anydbver/anydbver.go:2001-2003`), so the failure happens inside the role (empty `package_info`). This affects tests 18 (`ppg` is fine), 23, 34, 43, 44, 47 as written. Needs a live check.
2. **pgbackrest `Create stanza` on non-el7/el8/el9 `pg` nodes**: the `when` evaluates `os[dist][soft].systemd_service` (`setup.yaml:298`) and `common/vars/package_description.yaml` has no `el10`, `jammy`, `noble` or `bookworm` key (it has `stretch`, `buster`, `xenial`, `bionic`, `focal`, `el7`, `el8`, `el9`). With `ppg`, `db_systemd_service` is `postgresql-` (non-empty) and short-circuits, so ppg is not affected.
3. `pg1-path` and the Kerberos and Patroni scripts hard-code `/var/lib/pgsql/<maj>/data` and `postgresql-<maj>`, so they are wrong on Debian/Ubuntu.
4. pgbackrest on a non-Patroni replica (`pg:master=node0 pgbackrest`) runs `stanza-create` on a standby, which pgBackRest refuses. Likely a deploy failure; not covered by any test.
5. pgbackrest with Patroni creates the stanza only on the node without `master=`, and every other member archives into its own local `/var/lib/pgbackrest` that has no stanza (unless `repo=` points at a shared NFS path). Archiving on replicas works only after a failover to node0's repo.
6. repmgr replicas get two full copies: `pg_basebackup` with slot `slot_<id>` (2.4), then `repmgr standby clone --force`. The clone does not use the slot, so each repmgr replica leaves an **inactive physical slot on the primary that retains WAL forever**.
7. `repmgr` + `pmm-client`: `setup_pmm.sh` sets `shared_preload_libraries` with `ALTER SYSTEM` before the repmgr step appends `shared_preload_libraries = 'repmgr'` to `postgresql.conf`; `postgresql.auto.conf` wins, so `repmgr` is not preloaded.
8. `tde` + `pmm-client`: `-A md5` makes local connections need a password and the postgres OS user has no `.pgpass`, so `sudo -u postgres psql` in `pg_tde.yaml` fails. Same for the LDAP `createuser` step.
9. Barman `streaming-only`: the second sed replaces the `streaming_conninfo` key with a duplicate `conninfo` line (`setup_barman.sh:113`). The section rename expects `[streaming-server]` and `[ssh]`; the upstream templates may use `[streaming]` (to verify on a live node: `cat /etc/barman.d/streaming-server.conf-template`). If the name does not match, the server is still named after the template and `barman backup node0` cannot find it. Also `receive-wal --create-slot` runs before PostgreSQL is known to be up.
10. Debian/Ubuntu pgbouncer: the template sets `/var/log/pgbouncer` and `/var/run/pgbouncer`, which the Debian package does not create. To verify.
11. `cluster=` on `pg`/`ppg` is overridden by `patroni`'s default `cluster1` unless `patroni:cluster=` is also given (1.1).
12. `start-db=0` does not stop PostgreSQL from starting; it only skips the second `systemctl start etcd`.
13. `wal=logical` together with `patroni` appends to `postgresql.conf` inside the empty data directory before Patroni's initdb, which then refuses a non-empty directory.
14. A Kerberos setup on a replica is wiped by the base backup (2.6).

### 10.2 Timing and randomness

- etcd member names (and so Patroni member names and `/etc/patroni/<name>.yml` file names) contain `$RANDOM` on every node except the first (`setup_etcd.sh:41`).
- Patroni leader election is a race (5.5).
- `SERVER_ID`, slot names and subscription names depend on the container IP, which depends on the Docker network allocation.
- Barman streaming relies on a fixed `sleep 60`.
- `setup_pg_kerberos_samba.sh` and the Patroni standby wait continue silently after their timeouts (300 s and 600 s), leaving a half-configured node.

### 10.3 Dead code in this family

- Odyssey, WAL-G, pgpool, pg_stat_monitor via `development`, Samba AD client, `setup_pg_kerberos.sh` (`kerberos_client`), the `pkg` dictionary except its `focal` entry, `percona_postgresql_version2`, `postgresql_version2`, SCL (`centos-release-scl` when `development`) (`roles/postgresql/tasks/main.yml:17-23, 176-220`, `setup.yaml:61-65, 116-132, 140-144, 179-212`).
- Not referenced anywhere: `tools/install_postgresql_source.sh`, `tools/setup_pg_tpch.sh`, `tools/sysbench_pg_oltp_ro.sh`. `tools/setup_pg_hba.sh` and `tools/setup_postgresql_replication_docker.sh` belong to the docker-image provider (`pkg/unmodified_docker/postgresql.go`).
- `extra_patroni_version` is ignored on purpose (`playbook.yml:260-261`); the Patroni version default 3.3.0 is never used.
- `debug_packages` in both PG tables is never read.

## 11. Speed notes

Slow steps and where they could move:

| Step | Today | Could be in a prebuilt image | Must stay at configure time |
|---|---|---|---|
| PGDG / Percona repo setup, EPEL, module disable | per deploy | yes | |
| PostgreSQL packages, `percona-pg_tde`, `repmgr_<maj>`, `pgbackrest`, etcd, Patroni, barman, pgbouncer, haproxy | per deploy unless a cache image exists (pgbackrest, repmgr, barman, pgbouncer, haproxy nodes never have one) | yes | |
| `xinetd` (clustercheck), `unzip` and the Vault zip (tde=vault), `krb5-workstation`, `mc` download, `barman-cli` on the PG node, `postgresql-server` on a streaming-only barman node | configure time, network downloads | yes, if the planner knows the node's keywords and the nodes that reference it (barman `source=`) | |
| initdb | EL: on every node, replicas included, then wiped by the base backup | primary initdb could be baked only if passwords and auth method are fixed; they depend on `password=` and `pmm-client` | yes in general |
| Replica base backup | `pg_basebackup`, then a second copy for repmgr | | yes; skip the redundant initdb and, for repmgr, the double copy only if the end state stays identical (it does not: the orphan slot is part of it) |
| Fixed sleeps | etcd `sleep 3` and 5 s start retries, barman `sleep 60`, polling at 1 to 5 s | | replace with event waits that reach the same state |
| Patroni | replicas wait for etcd join one at a time (`throttle: 1`) | | partly parallel, but member names must stay unique |

What the engine must do at configure time: anything that needs the node IP, other nodes' IPs or hostnames, passwords, the PMM server, MinIO, Samba, or a running PostgreSQL.

## Contract items

1. Version row: the query at `roles/postgresql/vars/main.yml:40` selects the package row; the installed server and contrib packages match its `packages` column, with the PGDG `rhelX.Y` suffix allowed to float (`roles/postgresql/tasks/main.yml:132-136`).
2. EL PGDG nodes have `/etc/yum.repos.d/pgdg-redhat-all.repo` with `gpgcheck = 0`, `repo_gpgcheck = 0` and `$releasever` paths (`main.yml:35-61`); el8 has the `postgresql` dnf module disabled and `/root/dist-postgresql.disabled` (`main.yml:89-93`).
3. ppg nodes have `percona-release` with `ppg-<maj>` enabled and `/etc/yum.repos.d/percona-ppg-<maj>-release.repo` (`main.yml:26-30`, `playbook.yml:334-346`).
4. Debian/Ubuntu pg nodes have `/etc/apt/sources.list.d/pgdg.list` (archive line) and `/etc/apt/sources.list.d/pgdg-main.list` or `pgdg-archive.list` with the row's line, plus the ACCC4CF8 key (`main.yml:99-121`).
5. Data and config paths: EL `/var/lib/pgsql/<maj>/data`; Debian/Ubuntu `/var/lib/postgresql/<maj>/main` and `/etc/postgresql/<maj>/main` (`vars/main.yml:37-38`).
6. Unit `postgresql-<maj>` (EL) or `postgresql` (Debian/Ubuntu) is enabled and active on non-Patroni nodes (`setup.yaml:73-76, 100-103`), with drop-in `override.conf` containing `KillMode=process` (`setup.yaml:7-19`).
7. `postgresql.conf` ends with `listen_addresses = '*'` on EL primaries and on Debian nodes; `wal_level = logical` is appended with `wal=logical` (`setup.yaml:32, 53-59`).
8. `pg_hba.conf` on EL primaries has the appended md5 (or LDAP) lines, `local all repmgr md5` after the `peer` line, and every `host ... ident` line commented out (`setup.yaml:31-39`).
9. Root files: `/root/.pgpass` with `<ip>:5432:*:postgres:<pw>` and `127.0.0.1:5432:*:postgres:<pw>`, 0600; `/root/.bash_profile` contains `export PGUSER=postgres PGHOSTADDR=<ip> PGHOST=<ip>` (`setup.yaml:29, 40-42`).
10. The `postgres` role's password is `extra_db_password` (initdb `--pwfile` on EL, `ALTER USER` on Debian) (`setup.yaml:28-30, 78-81`). initdb uses `-A md5` when `pmm-client` is on the node (`setup.yaml:30`).
11. A streaming replica has `standby.signal`, `primary_conninfo` to the primary IP and `primary_slot_name = slot_<ip as integer>`, and the primary has that physical slot (`tools/setup_postgresql_replication.sh:11-49`).
12. A logical replica has role `sbtest`, database `<logical-db or sbtest>` on both sides, publication `<db>_publication` on the primary and subscription `<db>_<ip int>_subscription` on the replica, plus `/root/<db>.schema.sql` (`setup_postgresql_replication.sh:53-75`).
13. Markers: `/root/replication.configured`, `/root/wal_level_logical.applied`, `/root/kerberos-pg.configured`, `/root/pg_tde.configured`, `/root/pg_tde_wal.configured`, `/root/pmm-postgresql.applied`, `/root/patroni.configured`, `/root/pgbackrest-stanza.created`, `/root/pmm-patroni.applied`, `/root/barman_configured` exist when their step ran (code references in sections 2 to 6).
14. `tde`: extension `pg_tde` in `postgres` and `template1`, global provider `anydbver-file` (`/var/lib/pgsql/keyring.per`) or `anydbver-vault`, default key `anydbver-key`, `pg_tde` in `shared_preload_libraries`; `tde-wal` adds `pg_tde.wal_encrypt = on` (`pg_tde.yaml:131-171`).
15. `tde=vault`: `/usr/local/bin/vault` 2.2.2, `vault.service` enabled and active on `127.0.0.1:8200`, unsealed, KV v2 mount `tde`, `/etc/vault.d/init.json`, `/var/lib/pgsql/vault-token`, drop-in `vault.conf` on the PG unit (`pg_tde.yaml:10-129`).
16. `clustercheck`: `/usr/local/bin/pgsqlchk`, `/etc/xinetd.d/pgchk` on port 9200, `xinetd` enabled and active with `LimitNOFILE=1024`; `curl <ip>:9200` answers 200 on the primary and 206 on a standby (`setup.yaml:146-177`).
17. repmgr (pg on EL): user and database `repmgr`, `repmgr.conf` with `node_id=10+N` and `conninfo='host=nodeN ...'`, four sudoers lines, `/var/lib/pgsql/.pgpass`, `repmgr-<maj>` enabled and active, `repmgr cluster show` lists every node as running (`setup.yaml:308-395`).
18. pgBackRest: `/etc/pgbackrest.conf` (root:postgres 0660) with stanza `db`, `pg1-path=/var/lib/pgsql/<maj>/data`, filesystem or S3 settings as in section 4; without Patroni an `archive_command = 'pgbackrest --stanza=db archive-push %p'` block in `postgresql.conf`; `pgbackrest info` shows stanza `db` (`setup.yaml:215-300`).
19. `pgbackrest:s3=`: `/usr/local/bin/mc` and the `MC_HOST_minio` line in `/root/.bashrc` (`minio-client.yaml:1-10`).
20. Patroni: `etcd` active (not enabled) with `/etc/etcd/etcd.conf` and `.yaml`; `/etc/patroni/<member>.yml` (postgres 0600); `patroni.service` active (not enabled); `/usr/local/bin/setup_cluster.sh`; `/tmp/pgpass0`; `PATRONICTL_CONFIG_FILE` in `/etc/profile`; PATH in `/etc/profile.d/sh.local`; `/etc/locale.conf` with `LANG=en_US.UTF-8`; role `replicator`; `patronictl list` shows one leader and running replicas; member names `<cluster>-0` and `<cluster><random>-<n>` (`tools/setup_etcd.sh`, `tools/setup_patroni.sh`).
21. Patroni standby cluster: `patronictl list` on the standby cluster shows a `Standby Leader` replicating from the other cluster's node IP on port 5432 (`setup_patroni.sh:58-62`).
22. Barman rsync: `/etc/barman.d/<pg hostname>.conf`, `crond` enabled and active, key exchange both ways, `barman-cli` installed on the PG node, `archive_command = 'barman-wal-archive -U barman <barman ip> <pg hostname> %p'` and `archive_mode = on` in the PG node's `postgresql.auto.conf` (`setup_barman.sh`).
23. Barman streaming-only: config from the streaming template with `path_prefix` and `create_slot = auto`, and a replication slot `barman` on the PG node (`setup_barman.sh:105-120`).
24. pgbouncer: `/etc/pgbouncer/pgbouncer.ini` and `userlist.txt` as in section 7, `pgbouncer` enabled and active on port 6432, pointing at the first listed node (`roles/pgbouncer`).
25. haproxy-pg and haproxy-patroni: `/etc/haproxy/haproxy.cfg` from the templates in section 8, `haproxy` enabled and active on 5432, 5433 and 8404 (`roles/haproxy`).
26. PMM: `pmm_user` with `pg_monitor`, database `pmm_user`, `pg_stat_statements` preloaded and created, service `postgres-<hostname -f>` (plain) or `postgres-<hostname>` with `--cluster` and `role=` label (Patroni) (`tools/setup_pmm.sh`, `tools/setup_pmm_patroni.sh`).
27. Kerberos (Samba): `/etc/krb5.conf` from the Samba node, `/etc/postgres.keytab`, GSS line first in `pg_hba.conf`, `krb_server_keyfile`, role `dbauser01`; on the Samba node, user `postgressvc_<hostname>` and SPN `postgres/<hostname>` (`tools/setup_pg_kerberos_samba.sh`).
28. `/tmp/root-pw.txt` holds the password on EL primaries until the container restarts (`setup.yaml:28`).
29. Container hostnames `nodeN` resolve across the namespace network (they are used in repmgr `conninfo` and barman `conninfo`); anydbver relies on Docker's embedded DNS for this, not on `/etc/hosts` (`cmd/anydbver/anydbver.go:618-628`, live check).

## Cross-node integrations

| From (keyword, option) | To | What is wired | How it waits |
|---|---|---|---|
| `pg`/`ppg` `master=` (streaming) | primary node | physical slot on primary, `pg_basebackup -R -S` | `psql SELECT 1` every 1 s, no timeout |
| `pg`/`ppg` `master=`, `wal=logical` | primary node | role, DB, publication on primary; schema copy; subscription on replica | same loop |
| `repmgr` with `pg:master=` | primary node | `repmgr standby clone`, `standby register`, repmgrd follows primary by hostname | `pg_isready -h <master> -U repmgr -d repmgr`, 1 s, no timeout; register retried every 1 s |
| `patroni` `master=` | first Patroni node's etcd | etcd member add, Patroni joins scope via local etcd | etcd `member list` loops (2 s / 3 s, no timeout), `member add` every 5 s, `throttle: 1` |
| `patroni` `standby=` | other cluster's node | `standby_cluster` host:5432 using `replicator` | `psql -U replicator` 120 x 5 s, then continues |
| `pgbackrest` + `patroni` | local Patroni | stanza after bootstrap | `/health` running + `SELECT 1`, 120 x 2 s, then fails |
| `pgbackrest` `s3=nodeN` | MinIO docker-image node | S3 repo, bucket `backup` by container name on 9000 | none (MinIO is created first as a docker-image node) |
| `pgbackrest` `repo=` + `nfs-client` | NFS server node | shared repo directory | none in the pgbackrest step |
| `barman` `source=` (rsync) | PG node | SSH keys both ways, `barman-cli` installed there, `archive_command` set there, PG restarted there | root SSH `psql -w SELECT 1` every 1 s, no timeout |
| `barman` `source=`, `method=streaming-only` | PG node | `receive-wal --create-slot`, `pg_switch_wal` | none, then `sleep 60` |
| `pgbouncer:nodes` | first listed node (PG or HAProxy) | `* = host=<ip> port=5432` | none |
| `haproxy-pg:nodes` | PG nodes with `clustercheck` | backends 5432 checked on 9200 | none (HAProxy health checks) |
| `haproxy-patroni:nodes` | Patroni nodes | backends 5432 checked on 8008 `/primary`, `/replica` | none (HAProxy health checks) |
| `pg`/`ppg` `kerberos-server=nodeN` | Samba `kerberos` node | krb5.conf, SPN, keytab | `/root/kerberos-samba.configured` over SSH, 60 x 5 s, then continues |
| `ldap-master:nodeN` on a PG node | `ldap` node | `pg_hba` LDAP line, `createuser <db_user>` | none |
| `pmm-client` `server=` on a PG node | PMM server | `pmm_user`, `pmm-admin add postgresql` | plain: none; Patroni: `/health` 180 x 2 s, replicas wait for `pmm_user` 60 x 2 s |

## Open questions

1. Unpinned `pg` resolves to 19 and el8 has no PostgreSQL 19 row. Is `anydbver deploy pg` on the default OS failing today? If yes, does dbLaunch reproduce the failure (identical) or is it a bug to fix in both? (Same question for anything the contract would freeze in a broken state, items 10.1.)
2. Barman templates: do `/etc/barman.d/streaming-server.conf-template` and `ssh-server.conf-template` use `[streaming-server]`/`[ssh]` or `[streaming]`/`[ssh]` on the barman version EPEL and PGDG ship today? This decides whether test 44 works.
3. On el9/el10, which repo provides `etcd` and `xinetd` for `pg` (PGDG) nodes, and does `percona-patroni` or `patroni-etcd` get installed? Needs `rpm -qi` on a live deploy.
4. Patroni and package versions float with the repos (Patroni, Debian `postgresql-common`/`libpq5`, PGDG rebuild suffix, pgbackrest, barman, pgbouncer, haproxy). The harness must treat these as "same repo, newest at deploy time", or both tools must be run on the same day. Which rule do we adopt?
5. Random etcd member names and the Patroni leader race make the state non-deterministic. Should the harness compare normalised names (`<cluster>-0`, `<cluster>*-<n>`) and "exactly one leader" instead of exact values?
6. Should dbLaunch keep side effects on other nodes exactly as they are (barman installing `barman-cli` and restarting PostgreSQL on the source node, Kerberos creating users on the Samba node), and keep the orphan replication slot left by repmgr replicas?
7. The anydbver skill docs say the pgBackRest stanza is `main` and the haproxy-patroni stats are on 8008; the code says `db` and 8404. These docs are outside dbLaunch, but the copied skill (Phase 5) will need the same fix.
