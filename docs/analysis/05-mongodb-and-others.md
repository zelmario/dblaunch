# 05. MongoDB, PBM, mongot, sharding, ClickHouse, LDAP, Kerberos, PMM client, MinIO, NFS, Valkey and the shared Ansible structure

Scope: anydbver v0.1.58, commit `4ed34c7`, checkout at `../anydbver`. Every `path:line` below is relative to that checkout unless it starts with `docs/`. Version database facts come from a copy of `anydbver_version.db` (the live one, newer than the one `PARITY_SEED.md` was generated from: `percona-search-mongodb` now defaults to `1.79`, not `1.70`).

End-state observations marked **(observed)** come from read-only `docker exec` on containers that anydbver deployed on this host (`mdiag-rs80-*`, `mdiag-pbm80-*` on el8 with PSMDB 8.0.38, `cs0066108-*` with a jammy `kerberos` node and an el9 PSMDB node). Those containers have been running for days and some were edited by hand, so only facts that match the code are reported.

## 1. The shared Ansible structure

### 1.1 How the playbook runs

- One play, `hosts: all`, `strategy: free`, `become: true`, facts gathered (no `gather_facts: false`) (`playbook.yml:1-4`). There is no `serial`, no `any_errors_fatal`, no `max_fail_percentage`: a failing node stops only itself, the other nodes go on, and `ansible-playbook` exits non-zero at the end, which anydbver turns into exit code 4.
- The playbook runs in a throwaway `<ns>-<user>-ansible` container with `--forks 16` and `ANSIBLE_PIPELINING=True` (`cmd/anydbver/anydbver.go:1603`). Before it, the runner checks that the inventory has hosts and loops `ansible -m ping` until every node answers, with no timeout of its own (`cmd/anydbver/anydbver.go:1594-1597`).
- `--forks 16` plus `strategy: free` means at most 16 nodes run a task at the same time. A node blocked in a polling loop (a secondary waiting for its primary) holds a fork. With more than 16 nodes, a deadlock is possible if the 16 running nodes all wait for a node that has not been scheduled yet. dbLaunch with unbounded parallelism removes this.
- Nodes never talk to the Ansible container during a task. Cross-node ordering is done only by polling loops inside shell scripts (section 6).

### 1.2 Variable layer (`playbook.yml:9-247`)

Every input is a play var of the form `x: "{{ lookup('vars', 'extra_x', default=lookup('env', 'X', default='')) }}"`. There are **136 distinct `extra_*` variables read with `lookup('vars', …)`** in `playbook.yml:10-175` (135 top-level vars, plus `extra_minio_version`, read as a nested fallback of `extra_minio` at `playbook.yml:83`).

Derived vars that matter for this area:

| Var | Definition | Notes |
|---|---|---|
| `dist` | `playbook.yml:11-20` | `el7`/`el8`/`el9`/`el10` for CentOS, Rocky, RHEL, OracleLinux; `sles15`/`sles16`; otherwise `ansible_distribution_release` (`focal`, `jammy`, `noble`, `bookworm`). |
| `psmdb_name`, `psmdb_major_ver` | `playbook.yml:166-167` | Only used for PSMDB 3.0 to 3.6 package names. |
| `pbm_version_short` | `playbook.yml:168` | Read by nothing. Dead. |
| `pmm_client_full_name` | `playbook.yml:169` | Read by nothing in this area (el7 only). Dead. |
| `db_systemd_service` | `playbook.yml:173` | `mongod` when `psmdb_version` or `mongo_org_version` is set. Overwritten to `mongos` by `set_fact` at `roles/mongodb/tasks/setup.yaml:204-206`, too late to matter (section 2.6). |
| `install_only` | `playbook.yml:175` | Set only by the cache image builder, never from the CLI (`cmd/anydbver/cacheimage.go:278`). |
| `is_percona_repo_required` | `playbook.yml:176-194` | Non-empty when any of ps, pxb, pxc, psmdb, pbm, mongot, ppg, pt, pmm-client, sysbench, percona-orchestrator, percona-proxysql, percona-haproxy, patroni is requested. |
| `soft` | `playbook.yml:195-220` | Picks a `package_description.yaml` entry. For this area: `ldap_server` (keyword `ldap`) and `kerberos_samba` (keyword `kerberos`). It also decides which service the MongoDB role restarts (section 2.4). |
| `node_software_requested` | `playbook.yml:226-247` | Used only by the SUSE check. Maps `'valkey': vites_version`, which is the Vitess variable, not Valkey: a mislabel. |

### 1.3 Pre-flight checks

1. **Fail early on an unhandled `extra_*` var** (`playbook.yml:254-273`). It greps `extra_[a-z0-9_]+` across `playbook.yml`, `roles/` and `common/` on the controller, subtracts `extra_patroni_version`, `extra_minio_access_key`, `extra_minio_secret_key`, `extra_minio_bucket`, and fails if a host var named `extra_*` is left. This is a text grep, so a var mentioned only in a comment counts as handled.
2. **Fail on SUSE with software** (`playbook.yml:274-282`).

### 1.4 Common pre-tasks, run on every OS node in this order

| # | Task | Code | End state |
|---|---|---|---|
| 1 | Load `common/vars/package_description.yaml` as `os` | `playbook.yml:283-286` | Lazily evaluated Jinja dict, see 1.6. |
| 2 | el7: point CentOS repos at vault.centos.org | `playbook.yml:287-290` | `/etc/yum.repos.d/CentOS-*.repo` edited. |
| 3 | el8/9/10: copy host dnf metadata seed into `/var/cache/dnf` | `playbook.yml:291-300` | `/var/cache/dnf/.anydbver-seeded` when a seed exists. Cache only. |
| 4 | Install `sudo` | `playbook.yml:301-304` | Package `sudo`. |
| 5 | `stat /vagrant/tools/node_ip.sh` | `playbook.yml:305-308` | Registered, never read. Dead. |
| 6 | Sync files (`common/tasks/copy_files.yaml`) | `playbook.yml:309-311` | See 1.5. Gated by `sync_is_required`, which has no `ansible_arguments` row, so it always runs. |
| 7 | EL: `yum ca-certificates state=latest` | `playbook.yml:312-317` | Newest `ca-certificates` at deploy time. |
| 8 | `alias ll='ls -l'` in `/root/.bash_profile` | `playbook.yml:318-323` | **(observed)** last line of `/root/.bash_profile`. |
| 9 | Percona yum repo (EL, when `is_percona_repo_required`) | `playbook.yml:334-346` | `yum install https://repo.percona.com/yum/percona-release-latest.noarch.rpm` with GPG check off, then `/usr/bin/percona-release` patched to accept `aarch64`. The RPM is "latest" at deploy time: **(observed)** `percona-release-1.0-34`, which also writes `percona-prel-release.repo` and `percona-telemetry-release.repo`. |
| 10 | `common/tasks/repo_cache.yaml` | `playbook.yml:347-348` | No-op: it needs `LOCAL_REPO_CACHE` in the controller env, which is never set (`common/tasks/repo_cache.yaml:1-5`). |
| 11 | Percona apt repo (Debian/Ubuntu, when required) | `playbook.yml:349-364` | `gnupg2`, `curl`, then `percona-release_latest.generic_all.deb`, then `apt update` if it changed. |

Then the role includes, in file order: docker, mariadb, PMM client tasks, MinIO client tasks, NFS server, NFS client, user_security, haproxy, pgbouncer, postgresql, barman, patroni, **mongodb** (`playbook.yml:412-415`), **clickhouse** (`417-420`), mysql, kubernetes, tools_and_monitoring (`450-453`), benchmarks. Inside one node this order is strict. For this area it means: PMM client registration, NFS mount, LDAP client and Kerberos/LDAP server setup happen **before** MongoDB and ClickHouse are configured on the same node, and `tools_and_monitoring` (MinIO on an OS node) runs last.

### 1.5 Files copied to every node (`common/tasks/copy_files.yaml:1-7`)

- `/vagrant` and `/vagrant/Docker` directories, mode 0755.
- `rsync` (Ansible `synchronize`, over SSH from the Ansible container) of `tools/` to `/vagrant/tools`, `configs/` to `/vagrant/configs`, `secret/` to `/vagrant/secret`, `Docker/tools/` to `/vagrant/Docker/tools`.
- Package `iproute` (EL) or `iproute2` (others).

**(observed)** `/vagrant/secret` is also a bind mount of the host `$XDG_CONFIG_HOME/anydbver/secret`, and `/nfs` a bind mount of `$XDG_CACHE_HOME/anydbver/data/nfs`; `/vagrant/tools` and `/vagrant/configs` are not mounts, they are rsync copies. `tools/` includes the 19 MB `tools/anydbver` binary tracked in git, so every node receives a copy at `/vagrant/tools/anydbver`.

`/vagrant/tools/yq` is not in `tools/`: the MongoDB role copies it from the Ansible image (`roles/mongodb/tasks/setup.yaml:1-5`), which downloads `yq` "latest" from GitHub at image build time (`images-build/ansible-anydbver/Dockerfile:13-18`). **(observed)** `yq v4.54.3`. The exact bytes of `/etc/mongod.conf` depend on this yq version (section 2.4).

Ansible also leaves `/root/.ansible/` on every node **(observed)**. A harness should ignore it.

### 1.6 `common/tasks/install_db_packages.yml` and `common/vars/package_description.yaml`

`install_db_packages.yml` installs `os[dist][soft].install_packages` plus optional lists. In this area it runs only for `ldap` (via `roles/user_security/tasks/main.yml:23-25`; `kerberos_server` would also trigger it but is unreachable).

`package_description.yaml` (696 lines) has top-level keys `k3s`, `stretch`, `buster`, `xenial`, `bionic`, `focal`, `el7`, `el8`, `el9` only. There is no `jammy`, `noble`, `bookworm`, `el10` key. For this area:

| Entry | Defined for | Content |
|---|---|---|
| `ldap_server` | `bionic` (`:321-325`), `el7` (`:557-566`), `el8` (`:601-607`) | el8: `openssl openldap symas-openldap-clients symas-openldap-servers`, service `slapd`. el7: `openssl openldap openldap-clients openldap-servers openldap-servers-sql openldap-devel compat-openldap`. bionic: `slapd ldap-utils`. |
| `kerberos_server` | `el7` (`:568-572`) | `krb5-server krb5-workstation`. Unreachable. |
| `pmm_client` | `focal` (`:451-453`), `el7` (`:533-535`), `el8` (`:624-626`) | focal: a `.deb` URL under `downloads.percona.com/downloads/pmm2/…/focal/x86_64/…_amd64.deb`. Only the focal entry is used (Debian path of pmm-client, section 4.1). |
| `percona_toolkit` | focal, el7, el8 | Unreachable (no `ansible_arguments` row). |

Consequences: `ldap` works only on el7 and el8 (the default OS). On el9 and el10 the `yum` task at `common/tasks/install_db_packages.yml:47-70` dereferences `os['el9']['ldap_server']` and fails. On jammy, noble, bookworm and focal the apt task at `:29-45` fails the same way (no key). `pmm-client` on jammy, noble and bookworm fails at `roles/tools_and_monitoring/tasks/pmm-client.yaml:5-9`.

### 1.7 `library/`

- `library/load_sql_from_s3` (`library/load_sql_from_s3:1-64`): bash Ansible module. Signs an S3 GET with SigV4 in inline Python (region `us-east-1`, path style, TLS verify off) and pipes the object into `client`. For `mysql` it first waits for `SELECT 1` through `/root/.my.cnf` every 5 s with no timeout (`:47-49`). `pipefail` makes a failed download fail the task (`:53-60`). Called from `roles/mysql/tasks/setup.yaml:258-262` (`client: mysql`) and `roles/postgresql/tasks/setup.yaml:302-306` (`client: psql -U postgres -h 127.0.0.1`), driven by `extra_s3sql` (`sql=` option of mysql, ps, pxc, pg, ppg). The value is not rewritten by any `nodeN` regex except when it is exactly `nodeN` (`cmd/anydbver/anydbver.go:1408`), so users pass a full URL. Not used by MongoDB.
- Role-local modules: `roles/user_security/library/install_pykmip` (unreachable, see "Unreachable features"), `roles/mysql/library/galera_join` and `setup_group_replication` (file 03).

### 1.8 First-pass claims in `BRIEF.md` section 3, checked

| Claim | Verdict |
|---|---|
| Roles split install from configure through `install_only` (… pmm-client, tools_and_monitoring, user_security, mongodb). | **Partly true.** `mongodb`: split at `roles/mongodb/tasks/main.yml:107-109`, but configure scripts still install packages (`tools/setup_mongo_ldap.sh:8`, `tools/setup_mongodb_kerberos.sh:9-13`) and `yq` is copied at configure time. `user_security`: split at `roles/user_security/tasks/main.yml:49-51`, but `tools/setup_samba_kerberos.sh:6-7` installs packages again in the configure half. `tools_and_monitoring`: split at `roles/tools_and_monitoring/tasks/main.yml:72-74`, but MinIO is installed, configured and started before the split (`:43-70`). `pmm-client.yaml` has no split, only `install_only == ''` guards on `pmm-admin config` (`:29-53`). `clickhouse`, `nfs-server.yaml`, `nfs-client.yaml`, `minio-client.yaml`: **no split at all**. |
| Roles pick a row with `version LIKE '<v>%' AND os AND arch`, numeric ORDER BY, `LIMIT 1`. | True for PSMDB, MongoDB, PBM, mongot, pmm-client. ClickHouse uses `version = '<v>' OR version LIKE '<v>.%'` with its own ORDER BY (`roles/clickhouse/vars/main.yml:6-10`). The plain `LIKE '<v>%'` has a prefix bug: `pbm:2.1` resolves to `2.17.1-1`, `psmdb:7.0.5` to `7.0.50-26` (checked with the role SQL on the live DB). |
| 70 of the 136 `extra_*` variables have no `ansible_arguments` row. | **True** (136 read in `playbook.yml`, 70 without a row; list under "Unreachable features"). One of the 70, `extra_install_only`, is set by Go for cache images (`cmd/anydbver/cacheimage.go:278`), so 69 are unreachable from any input. Two variables go the other way: `extra_valkey_version` and `extra_sentinel` have rows but no reader. |
| The `lookup('env', …)` fallbacks never fire. | **True with one exception.** The Ansible container gets no `-e` (`cmd/anydbver/anydbver.go:1579-1589`), and the cache build runs in `docker build` with none either. But Docker always sets `HOSTNAME` in a container, so `server_hostname` (`playbook.yml:107`) becomes `<ns>-<user>-ansible`. Its only reader is the unreachable docker role (`roles/docker/tasks/main.yml:28-31`), so there is no visible effect. The non-empty constant defaults do apply: `cluster_name` = `cluster1` (`:94`), `clickhouse_shard` = `1` (`:32`), `nfs_client_mount` = `/mnt/nfs` (`:152`), `k3s_flannel_backend` = `vxlan` (`:86`). |
| `valkey` without `docker-image` installs nothing. | **Wrong: it fails.** It emits `extra_valkey_version='latest'` and `extra_db_password` (and `extra_sentinel`, `extra_master_ip`, `extra_cluster_name` if given). No file reads `extra_valkey_version`, so the check at `playbook.yml:254-273` fails the node with "Nothing in this ansible image installs extra_valkey_version … add ',docker-image'". Go has no earlier check. Exit code 4. |
| 15 scripts in `tools/` are referenced by nothing. | **13**, listed under "Unreachable features". Many more are referenced only from unreachable tasks. |

## 2. MongoDB: `percona-server-mongodb` (psmdb), `mongodb`

### 2.1 Inputs

`ansible_arguments` rows (live DB):

| Keyword | Option | Var | Default | always_add |
|---|---|---|---|---|
| psmdb, mongodb | `version` | `extra_psmdb_version` / `extra_mongo_org_version` | `8.0` / `9.0` | yes |
| both | `cluster` | `extra_cluster_name` | `cluster1` | yes |
| both | `opts-file` | `extra_db_opts_file` | `mongo/enable_wt.conf` | yes |
| both | `master` | `extra_master_ip` (NODE) | | no |
| both | `start-db` | `extra_start_db` | `1` | yes |
| both | `role` filter `shard` | `extra_mongo_shardsrv` | `1` | no |
| both | `role` filter `cfg` | `extra_mongo_configsrv` | `1` | no |
| both | `replica-set` | `extra_mongo_replicaset` | | no |
| both | `user` | `extra_db_user` | `dba` | yes |
| both | `password` | `extra_db_password` | `secret` | yes |
| psmdb only | `kerberos-server` | `extra_kerberos_samba_ip` (NODE) | | no |

Notes:

- `role=shard` emits `extra_mongo_shardsrv='shard'`, not `'1'`: the query uses `COALESCE(NULLIF(ps.val,''), arg_default)` (`cmd/anydbver/anydbver.go:800`) and the provided value is `shard`. Roles only test `!= ''`.
- `password=` with an empty value still yields `secret`, so `db_password != ''` is always true on a MongoDB node. The `user=` option reaches only `setup_mongos.sh`; everything else hard-codes `dba` (2.4).
- Unpinned versions resolve to the newest `lts` series in `version_series` (`cmd/anydbver/anydbver.go:1087-1117`): psmdb `8.0`, mongodb `9.0`. The role then picks the newest build of that prefix for the node OS.
- Pinned versions are checked per OS in Go, but only when the node has an explicit `os:` (`cmd/anydbver/anydbver.go:1983-2016`: `osName == ""` skips the check). Unpinned versions are never checked. `os:jammy psmdb` passes Go and fails in Ansible.

### 2.2 Version rows and OS coverage

`percona_server_mongodb_version` and `mongodb_version` columns: `version, os, arch, repo_url, repo_file, repo_enable_str, systemd_service, conf_file, packages, debug_packages`. `packages` is `|`-separated; `debug_packages` is read by no role in this area.

| Series | PSMDB OS | MongoDB Community OS |
|---|---|---|
| 3.0 to 3.4 | el7 | |
| 3.6 to 5.0 | el7, el8 | 5.0: el8 |
| 6.0 | el7, el8, el9 | el8, el9 |
| 7.0 | el8, el9 | el8, el9, el10 |
| 8.0 | el8, el9, el10 | el8, el9, el10 |
| 8.2 | | el8, el9 |
| 8.3 | el8, el9, el10 | el8, el9, el10 |
| 9.0 | | el8, el9, el10 |

**There are no Debian or Ubuntu rows for either product.** BRIEF.md Phase 2 asks for "a 3-node `percona-server-mongodb` replica set on jammy": anydbver cannot deploy that today. MongoDB is EL-only.

Example rows (live DB, x86_64): `psmdb:8.0` on el8 resolves to `8.0.40-17` with packages `percona-server-mongodb-tools-8.0.32-14.el8.x86_64|percona-mongodb-mongosh|percona-server-mongodb-server-8.0.40-17.el8.x86_64|percona-server-mongodb-mongos-8.0.40-17.el8.x86_64|percona-server-mongodb-8.0.40-17.el8.x86_64`, `repo_enable_str` `psmdb-80`. Note the tools package is pinned to an older build than the server **(observed on 8.0.38: tools 8.0.32-14)**, and `percona-mongodb-mongosh` is unpinned (newest at install time). `mongodb:9.0` on el9 resolves to `9.0.9-1`: `mongodb-org-server`, `-mongos`, `-database`, `-database-tools-extra`, `-tools`, `mongodb-org` (all pinned), plus unpinned `mongodb-mongosh` and `mongodb-database-tools`; `repo_url` `https://repo.mongodb.org/yum/redhat/9/mongodb-org/9.0/x86_64/`.

### 2.3 Install (before the `install_only` split)

Role included when `psmdb_version`, `pbm_version`, `pbm_agent`, `mongo_org_version` or `mongot_version` is set (`playbook.yml:412-415`).

1. **mongot pre-checks** (`roles/mongodb/tasks/main.yml:3-27`), see 2.8.
2. **PSMDB repo:** `percona-release enable <repo_enable_str>` (e.g. `psmdb-80`), `creates: /etc/yum.repos.d/percona-psmdb-<major no dot>-release.repo` (`main.yml:29-33`). **(observed)** `/etc/yum.repos.d/percona-psmdb-80-release.repo` with `baseurl = http://repo.percona.com/psmdb-80/yum/release/$releasever/RPMS/x86_64`, `gpgcheck = 1`.
3. **MongoDB Community repo:** file at `repo_file` (e.g. `/etc/yum.repos.d/mongodb-org-9.0.repo`) with exactly:
   ```
   [mongodb-org]
   name=MongoDB Repository
   baseurl=<repo_url>
   gpgcheck=0
   enabled=1
   ```
   (`main.yml:35-44`).
4. `repo_cache.yaml`: no-op (`main.yml:46-47`).
5. apt refresh for old PSMDB on Debian (`main.yml:49-55`): dead, no Debian rows.
6. **Packages:** `package` module with `packages.split('|')` (`main.yml:57-61` for PSMDB except 3.2/3.4, `main.yml:75-79` for MongoDB). PSMDB 3.2 and 3.4 install five RPMs by URL from `https://repo.percona.com/percona/yum/release/7/RPMS/x86_64/` (`main.yml:63-73`); reachable with `os:el7 psmdb:3.4`.
7. PBM and mongot packages, sections 2.7 and 2.8.

The large `pkg:` dict in `roles/mongodb/vars/main.yml:7-56` (per-OS package lists for el7, el8, el9, stretch, buster, bionic, focal) is read by nothing. Dead.

Version selection SQL, PSMDB (`roles/mongodb/vars/main.yml:60-62`), the same for `mongodb_version` (`:64-66`):

```sql
select * from percona_server_mongodb_version
where version like '<v>%' and os='<dist>' and arch='<ansible_architecture>'
ORDER BY CAST(SUBSTR(version,1,INSTR(version,'.')-1) as integer) DESC,
  CAST(SUBSTR(version,INSTR(version,'.')+1, INSTR(SUBSTR(version,INSTR(version,'.')+1),'.')-1 ) AS INTEGER) DESC,
  CAST( SUBSTR(version, INSTR(version,'.')+1+ INSTR(SUBSTR(version,INSTR(version,'.')+1),'.')  ) AS INTEGER) DESC,
  CAST(SUBSTR(version, INSTR(version,'-')+1) AS INTEGER) DESC, version DESC LIMIT 1
```

No matching row leaves `package_info` empty and the first `package_info['…']` access fails with a Jinja error (exit 4).

rpm scriptlets matter for a Dockerfile build: `percona-server-mongodb-server` and `percona-backup-mongodb` run `systemctl enable` in `%post`, and PSMDB pulls `percona-telemetry-agent`. **(observed)** enabled units on a PSMDB node: `mongod`, `percona-telemetry-agent`, `sshd` (plus OS defaults); `pbm-agent` also enabled where PBM is installed.

### 2.4 Configure (`roles/mongodb/tasks/setup.yaml`, after `main.yml:107-109`)

Tasks in order. Every YAML merge is `/vagrant/tools/yq -i ea '. as $item ireduce ({}; . * $item )' /etc/mongod.conf <fragment>`.

| # | Task | Code | Condition | Effect |
|---|---|---|---|---|
| 1 | Copy `yq` from the Ansible image | `:1-5` | always | `/vagrant/tools/yq`, 0755. |
| 2 | Merge `opts-file` | `:6-14` | psmdb or mongodb, `db_opts_file` set | Default `configs/mongo/enable_wt.conf`: `storage.engine: wiredTiger`, `storage.wiredTiger.engineConfig.cacheSizeGB: 1`. Marker `/root/<basename>.applied` (e.g. `/root/enable_wt.conf.applied`). |
| 3 | Create the `dba` user | `:16-32` | `db_password != ""` and (psmdb, or mongodb without `mongos_cfg`) | One shell line: start mongod; wait for it (2 s loop, no timeout); `db.createUser({user:"dba", pwd:<password>, roles:["root"]})`; on PSMDB run `percona-server-mongodb-enable-auth.sh -q`; `db.changeUserPassword("dba", <password>)`; merge `configs/mongo/authorization.conf` (`security.authorization: enabled`); stop mongod; `sed s/127.0.0.1/0.0.0.0/g /etc/mongod.conf`; write `/root/.mongorc.js` and `/root/.mongoshrc.js`, each one line `db = connect("mongodb://dba:<password>@127.0.0.1:27017/admin")`. `creates: /root/.mongorc.js`. |
| 4 | Merge `shardsrv.conf` | `:34-38` | `role=shard` | `sharding.clusterRole: shardsvr`. `creates: /root/shardsrv.applied`, but nothing creates that file, so it re-merges on every run (harmless, the merge is idempotent). |
| 5 | Replica set config | `:40-59` | password, mongo, `replica-set` | Copy `secret/<rs>-keyfile` to `/etc/<rs>-keyfile`, 0400, `mongod:mongod`. Render `configs/mongo/replica.conf.j2` to `/root/replica-<rs>.yaml` (`security.keyFile: "/etc/<rs>-keyfile"`, `replication.replSetName: "<rs>"`), merge it, touch `/root/replica-<rs>.applied`. |
| 6 | Merge `configsrv.conf` | `:61-65` | `role=cfg` | `sharding.clusterRole: configsvr`. Same never-created marker problem (`/root/configsrv.applied`). |
| 7 | LDAP client | `:67-71` | `ldap-master` | Same command and marker as `roles/user_security/tasks/setup.yaml:19-23`, which already ran earlier, so it is skipped. |
| 8 | Mongo LDAP | `:73-77` | psmdb and `ldap-master` | Section 3.3. |
| 9 | Samba AD LDAP for Mongo | `:79-89` | `samba_ip`, `samba_pass`, `samba_sid` | Unreachable (no rows). |
| 10 | Kerberos for Mongo | `:91-95` | `kerberos-server` | Section 3.4. |
| 11 | mongot parameters | `:97-105` | mongot | Section 2.8. |
| 12 | Start mongod | `:107-110` | `start_db == '1'` | `systemctl stop mongod; systemctl restart <svc>` where `<svc>` is `os[dist][soft].systemd_service` if `soft` is non-empty, else `mongod`. With `ldap` or `kerberos` on the same node `soft` is set and the wrong service is restarted. The unit is never `enabled` here; it is enabled by the RPM scriptlet. |
| 13 | Replica set init or join | `:112-124` | replica set | Section 2.5. |
| 14 | mongot setup | `:126-170` | mongot, replica set | Section 2.8. |
| 15 | mongos | `:172-206` | `mongos-cfg` | Section 2.6. |
| 16 | PBM agent | `:208-211` | `pbm_agent`, or pbm with `replica-set` | Section 2.7. |
| 17 | PMM | `:213-224` | pmm-client 2 or 3 with `server=` | `pmm-admin add mongodb --username=dba --password=<password> [--replication-set=<rs>] --cluster=<cluster>`. `--query-source=profiler` needs `pmm_profiler` in `extra_db_features`, which no row ever sets: unreachable. `--cluster` is always present because `cluster` is `always_add`. |

What the enable-auth helper really does (from the PSMDB package, **(observed)** `/usr/bin/percona-server-mongodb-enable-auth.sh`): it tries `db.createUser` for `dba` with a random password, which fails because step 3 already created `dba`, prints "ERROR! User cannot be added!" and exits 1. The `;` chain ignores it. Auth is then enabled by the yq merge, not by the helper. On MongoDB Community the helper call is replaced by `false &&`.

Resulting `/etc/mongod.conf` on a PSMDB 8.0 replica set member **(observed, comments trimmed)**:

```yaml
storage:
  dbPath: /var/lib/mongo
  engine: wiredTiger
  wiredTiger:
    engineConfig:
      cacheSizeGB: 1
systemLog:
  destination: file
  logAppend: true
  path: /var/log/mongo/mongod.log
net:
  port: 27017
  bindIp: 0.0.0.0
security:
  authorization: enabled
  keyFile: "/etc/rs0-keyfile"
replication:
  replSetName: "rs0"
```

The real file keeps the package comments, and yq moves some of them (a new `replication:` block is written before the original `#replication:` comment). Byte parity of this file needs the same yq version or an exact reimplementation of its comment handling.

Files left in `/root` on a replica set member **(observed)**: `.mongorc.js`, `.mongoshrc.js`, `.mongodb/` (mongosh history), `enable_wt.conf.applied`, `replica-rs0.yaml`, `replica-rs0.applied`, `rs0.init`.

mongod is started and stopped two to four times per node (step 3, LDAP, Kerberos, step 12).

### 2.5 Replica set wiring (`tools/setup_mongo_replication.sh`)

- **Primary** (no `master=`): wait for local mongod (2 s loop, no timeout), then `rs.initiate({_id: <rs>, members: [{_id: 0, host: "<first IP of hostname -I>:27017"}]})`, with `configsvr: true` when `/etc/mongod.conf` contains `clusterRole: configsvr` (`:11-17`). It does not wait for the election.
- **Secondary** (`master=nodeN`, rewritten to the primary IP): `MYSELF=$(node_ip.sh):27017`, wait for local mongod (2 s, no timeout), wait until `rs.status()` on `<primary>:27017` as `dba` shows `PRIMARY` (2 s, no timeout), then `rs.add({host: MYSELF})` every 2 s until `rs.status()` lists `MYSELF` (`:18-27`).
- Marker `/root/<rs>.init` (`roles/mongodb/tasks/setup.yaml:119`, `:124`).
- Members are IP addresses with port, not hostnames. The primary uses `hostname -I`, the secondary uses the default route device (`tools/node_ip.sh:1-10`); on one network both give the same address.
- There is no priority, no arbiter, no write concern setting.
- `master=` pointing to the node itself is dropped by Go (`cmd/anydbver/anydbver.go:1337-1341`), which makes it a primary.
- `start-db=0` with `replica-set` hangs: mongod is stopped after step 3 and the script waits for it forever.

### 2.6 Sharding: `role=shard`, `role=cfg`, `mongos-cfg`, `mongos-shard`

Parsing: `mongos-cfg` and `mongos-shard` take their whole value as the "version", not split on commas (`cmd/anydbver/anydbver.go:988-994`). Rows: `mongos-cfg` → `extra_mongos_cfg`, `mongos-shard` → `extra_mongos_shard`, both NODE, `always_add`. Every `nodeN` in them is replaced by the node IP in a loop (`cmd/anydbver/anydbver.go:1347-1366`). Example: `mongos-cfg:cfg0/node6,node7,node8` → `extra_mongos_cfg='cfg0/10.x.x.6,10.x.x.7,10.x.x.8'`.

Requirements that are implicit:

- The mongos node must also carry `psmdb` (or `mongodb`). `mongos-cfg` alone does not include the MongoDB role (`playbook.yml:412-415` does not test `mongos_cfg`), so the node ends up empty with exit 0.
- `mongos-shard` is what starts mongos. With `mongos-cfg` and no `mongos-shard`, the unit file is installed but mongos is never started, and the local mongod keeps running.
- Shards and config servers need `replica-set=` (a sharded mongod without one does not start on modern versions; nothing checks it).

What happens on the mongos node (`roles/mongodb/tasks/setup.yaml:172-206`), after the local mongod was set up as a standalone with auth and restarted:

1. `/etc/mongos.conf` from `configs/mongo/mongos.conf.j2`: log to `/var/log/mongo/mongos.log` (EL) or `/var/log/mongodb/mongos.log` (others) (`roles/mongodb/vars/main.yml:57`), `fork: true`, `pidFilePath: /run/mongos/mongos.pid`, `sharding.configDB` = `cfg0/ip1:27017,ip2:27017,ip3:27017` (`:27017` appended unless the list already has ports, `configs/mongo/mongos.conf.j2:12`), `security.keyFile: "/etc/<cfgRS>-keyfile"`, `net.port: 27017`, `net.bindIp: 0.0.0.0`.
2. Keyfile `secret/<cfgRS>-keyfile` to `/etc/<cfgRS>-keyfile`, 0400 `mongod:mongod` (`mongos_keyfile`, `roles/mongodb/vars/main.yml:58`).
3. `/etc/systemd/system/mongos.service` from `roles/mongodb/files/mongos.rpm.service` (EL) or `mongos.deb.service`: `Type=forking`, `User=mongod`, `ExecStartPre=+/usr/bin/percona-server-mongodb-helper.sh` (deb: without `+`), `ExecStart=/usr/bin/env bash -c "/usr/bin/mongos ${OPTIONS} > ${STDOUT} 2> ${STDERR}"`, `RuntimeDirectory=mongos`, `PIDFile=/run/mongos/mongos.pid`.
4. `/etc/sysconfig/mongos` (EL: `OPTIONS="-f /etc/mongos.conf"`, `STDOUT="/var/log/mongo/mongos.stdout"`, `STDERR="/var/log/mongo/mongos.stderr"`, `NUMACTL="numactl --interleave=all"`, the last one unused by the rpm unit) or `/etc/default/mongos`.
5. `systemctl daemon-reload`.
6. If `mongos-shard`: `tools/setup_mongos.sh <db_user> <db_password> <mongos_shard>`, marker `/root/mongos.configured`:
   - copies the keyfile again; `systemctl disable mongod; systemctl stop mongod; systemctl start mongos`;
   - loops `mongosh --eval print(...)` until mongos answers, running `systemctl start mongos` every 2 s, no timeout (mongos cannot start until the config replica set has a primary);
   - splits the shard list on `,<name>/`, and for each shard waits (1 s, no timeout) until `rs.status()` on the first listed host shows `PRIMARY`, authenticating with **hard-coded `dba` / `secret`** (`tools/setup_mongos.sh:29`), then runs `sh.addShard('<rs>/<hosts>')` every 1 s until `sh.status()` shows the shard;
   - creates role `pbmAnyAction` (`anyResource`, `anyAction`) in `admin` and grants it to `dba` (`:36`);
   - `IFS=OLDIFS` (missing `$`, harmless).
7. `set_fact db_systemd_service: mongos`: no later task reads it in a way that changes anything.

End state of the mongos node: `mongod` disabled and stopped, `mongos` running but **not enabled** (it does not come back after a container restart), `/root/.mongoshrc.js` connects to mongos as `dba`. `/etc/mongod.conf` still has auth on.

Keyfiles: all keyfiles of a deploy are copies of one per-host secret. For each psmdb or mongodb keyword with `replica-set`, Go calls `SetupMongoKeyFiles` (`cmd/anydbver/anydbver.go:1039-1044`, `pkg/unmodified_docker/percona-server-mongodb.go:55-82`): it creates `secret/<cluster>-keyfile` once if missing (756 random bytes, standard base64, no newline, 1008 bytes, `pkg/unmodified_docker/percona-server-mongodb.go:18-53`), then runs a `docker run` of the Ansible image to copy it to `secret/<rs>-keyfile` and `secret/<rs>-keyfile-docker` (chown 1001 or 999, 0600). `<cluster>` is `cluster1` unless `cluster=` is given. Consequences:

- The keyfile content is stable across deploys and namespaces on one host, because `cluster1-keyfile` is never regenerated.
- Shards and config servers with different `cluster=` values get different keys and cannot form a cluster.
- One extra container start per replica set member, sequential, before any node is created.

Built-in tests 6 and 7 cover this topology. Test 6 also puts `pbm` on every shard and config node.

**MongoDB Community sharding is probably broken:** `mongos.rpm.service` calls `/usr/bin/percona-server-mongodb-helper.sh` in `ExecStartPre`, which the `mongodb-org` packages do not ship. To verify on a live run.

### 2.7 `percona-backup-mongodb` (pbm)

Rows: `version` → `extra_pbm_version` (default `2`, `always_add`), `s3` → `extra_pbm_s3_url`. `s3=nodeN/bucket` is rewritten to `https://UIdgE4sXPBTcBB4eEawU:7UdlDzBF769dbIOMVILV@<ns>-<user>-nodeN:9000/bucket` (`cmd/anydbver/anydbver.go:1388-1405`, credentials from `pkg/common/profile.go:24-25`). It uses the container name, not the IP, and assumes a docker-image MinIO on port 9000.

Install (`roles/mongodb/tasks/main.yml:82-93`): `percona-release enable pbm release` (`creates: /etc/yum.repos.d/percona-pbm-release.repo`), then `yum install percona-backup-mongodb-<version>.<os>.<arch>` with GPG check off. The version comes from `percona_backup_mongodb_version` with the same LIKE/ORDER BY query (`roles/mongodb/vars/main.yml:70-79`); the `packages` column (a URL for old rows) is ignored. EL only (`yum` module, and rows exist only for el7 to el10). `pbm:2` on el8 resolves to `2.17.1-1` today.

Configure (`roles/mongodb/tasks/setup.yaml:208-211`, `tools/setup_pbm_agent.sh`), only when the node also has `replica-set=`. `psmdb pbm` without a replica set (built-in test 15) installs PBM and configures nothing.

1. `sed` on `/etc/sysconfig/pbm-agent`: `backupUser:backupPassword@localhost:27017` → `dba:secret@127.0.0.1:27017` (**hard-coded `secret`**, ignores `password=`) and `replicaSet=rs1` → `replicaSet=<rs>`. **(observed)** result `PBM_MONGODB_URI="mongodb://dba:secret@127.0.0.1:27017/?authSource=admin"`, file mode 0640 root:root.
2. `pbm_config.yaml` in the current directory, which is `/root` under Ansible **(observed)**:
   - no `s3=`: `storage.type: filesystem`, `path: /nfs/local_backups`, and `mkdir /nfs/local_backups` (no `-p`; `/nfs` is the shared host bind mount, so all nodes and namespaces share it), `chown mongod:mongod`;
   - with `s3=`: the URL is split by a sed regex into proto, user, password, host, port, bucket and written as `storage.type: s3`, `endpointUrl: "https://<host>:9000"`, `region: my-region`, `bucket`, `insecureSkipTLSVerify: true`, `credentials.access-key-id`, `credentials.secret-access-key`. With `s3=nodeN` and no bucket the regex does not match and every field gets the whole URL.
3. Appends `source /etc/sysconfig/pbm-agent` and `export PBM_MONGODB_URI` to `~/.bashrc` once.
4. `cp pbm_config.yaml /etc/pbm-storage.conf`.
5. Background job, detached: `until pgrep -xn pbm-agent; do systemctl start pbm-agent; sleep 5; done; pbm config --file pbm_config.yaml`, output to `/root/pbm-start.log`. The task returns at once. `pbm config` runs once, as soon as an agent process exists, with no retry: if the replica set has no primary yet it fails silently. Every node writes the same config; last one wins.

**(observed)** `/root/pbm-start.log` holds the agent PID and the stored config. After a container restart `pbm-agent` was `failed`: the packaged unit has no `Restart=` and started before mongod was ready.

Fallback when `replica-set` is empty (`tools/setup_pbm_agent.sh:4-6`) uses yq v3 syntax `yq r` and is reachable only through `extra_pbm_agent`, which has no row. Dead.

### 2.8 `percona-search-mongodb` (mongot)

Rows: `version` → `extra_mongot_version`, default `1.79`, `always_add`. Rows live in `general_version` (`program='percona-search-mongodb'`): `1.70.3-1`, `1.70.4-2`, `1.70.5-3`, `1.79.1-4`, for el8 and el9, x86_64 and aarch64 only. Go quotes decimal values (`'1.70'` → `"'1.70'"`) so Ansible does not read them as floats (`cmd/anydbver/anydbver.go:1656-1658`).

Checks (`roles/mongodb/tasks/main.yml:3-27`): fail if no row for the OS; fail without psmdb or mongodb on the node; fail without `replica-set`, with psmdb below 8.3 or MongoDB below 8.2. The unpinned psmdb default is `8.0`, so `psmdb mongot` always fails; `psmdb:8.3` is required, and 8.3 is a `preview` series.

Install: `percona-release enable ps4m release` (`creates: /etc/yum.repos.d/percona-ps4m-release.repo`), package `percona-search-mongodb-<version>.<os>.<arch>` (`main.yml:95-105`, `vars/main.yml:83-92`).

Configure:

1. Merge `configs/mongo/mongot.conf` into `/etc/mongod.conf`: `setParameter.searchIndexManagementHostAndPort: localhost:27028`, `mongotHost: localhost:27028`, `skipAuthenticationToSearchIndexManagementServer: false`, `useGrpcForSearch: true`, `searchTLSMode: disabled`. Marker `/root/mongot.conf.applied` (`setup.yaml:97-105`). Applied before mongod is restarted.
2. After the replica set step: `/etc/mongot/secrets/passwordFile` = the psmdb password, no trailing newline, 0400 `mongod:mongod` (`setup.yaml:131-137`).
3. `/etc/mongot/mongot.yml` from `roles/mongodb/templates/mongot.yml.j2`, owner root, group mongod, 0640: sync source `localhost:27017`, SCRAM user `mongot`, `authSource: admin`, TLS off; `storage.dataPath: /var/lib/mongot`; gRPC `localhost:27028`; metrics `0.0.0.0:9946`; health `0.0.0.0:8080`; `logging.verbosity: INFO`.
4. Primary only: loop every 2 s, **no timeout**, until `db.hello().isWritablePrimary`, then `createUser({user: "mongot", pwd: <password>, roles: [{role: "searchCoordinator", db: "admin"}]})`, marker `/root/mongot-user.created` (`setup.yaml:146-155`).
5. `systemctl restart mongot`, `enabled: yes` (`:156-160`).
6. Wait until `curl -s localhost:8080/health` contains `SERVING`: 60 tries, 3 s apart (`:163-170`). On a secondary this waits for the user to arrive by replication.

Sharded clusters are not wired for mongot (stated in `instructions.md:672`).

### 2.9 OS and combination notes for MongoDB

- EL only (2.2). el7 for PSMDB up to 6.0, el10 from 7.0 (Community) or 8.0 (PSMDB).
- `setup_mongo_ldap.sh` uses `yum` and `/etc/sysconfig/saslauthd`: EL only.
- `kerberos-server` exists for psmdb, not for mongodb. The Kerberos task tests `mongo_org_version` too, so a mongodb node gets Kerberos only if another keyword on the same node sets `kerberos-server`.
- Mixing docker-image MongoDB with OS MongoDB in one replica set cannot work: the image uses `admin` / `verysecretpassword1^` (`pkg/unmodified_docker/percona-server-mongodb.go:104-105`), OS nodes use `dba` / `secret`.

## 3. LDAP and Kerberos

### 3.1 `ldap` (server)

Rows: `version` → `extra_ldap_server` = `1`, `password` → `extra_db_password` = `secret`, `user` → `extra_db_user` = `dba` (all `always_add`). `soft` becomes `ldap_server`.

Install (`roles/user_security/tasks/main.yml`):

1. el8 only: download `https://repo.symas.com/configs/SOFL/rhel8/sofl.repo` to `/etc/yum.repos.d/sofl.repo` (`:7-11`).
2. bionic only: `pre-setup_ldap_server.sh` (debconf for slapd) (`:18-21`). No bionic base image: dead.
3. `install_db_packages.yml` with `os[dist]['ldap_server']` (`:23-25`): see 1.6. Works on el7 and el8 only.

Configure (`roles/user_security/tasks/setup.yaml:7-17`): `tools/setup_ldap_server.sh <user> <password> ssl` on EL, `creates: /root/ldaprootpasswd.ldif`. The `user` argument is unused. What it does:

- Self-signed cert `/etc/openldap/certs/perconaldap.crt` and `.key`, CN `server.percona.local`, 1460 days (`:40`).
- First run: appends `<node IP> server.percona.local server` to `/etc/hosts`, symlinks `password` and `OpenLDAP Server` in the certs dir, starts slapd by hand, points `olcTLSCertificateFile`/`KeyFile` at the self-signed pair, kills it, starts the service (`:42-56`).
- `/root/ldaprootpasswd.ldif` from `configs/ldap_server/ldaprootpasswd.ldif` with an SSHA hash of the password (random salt), sets `olcSuffix dc=percona,dc=local`, `olcRootDN cn=ldapadm,dc=percona,dc=local`, `olcRootPW` on `{2}hdb` or `{2}mdb` (`:8-12`, `:58`).
- `DB_CONFIG`, schemas `cosine`, `nis`, `inetorgperson`, `monitor.ldif` ACL, `base.ldif` (`dc=percona,dc=local`, `cn=ldapadm`, `ou=People`, `ou=Group`).
- Users `uid=postgres` (uid 26), `uid=perconaro` (9998), `uid=dba` (9999, from `configs/ldap_server/dba.ldif`), all with the `ldap` password; groups `cn=dbas` (678, member `dba`) and `cn=developers` (679, member `perconaro`).
- Then tries `tar -xzf /vagrant/secret/ldap-certs.tar.gz` into `/etc/openldap/certs` (`:146-174`). **Nothing in anydbver creates that archive** (`tools/generate_ldap_ssl_certs.sh` writes `/root/ldap-certs.tar.gz` and is referenced by nothing), so the tar, the CA copy and the cert switch fail, `TLS_CACERT /etc/openldap/certs/ca.pem` is still appended to `/etc/openldap/ldap.conf`, and the script exits with the status of `systemctl restart slapd`. TLS stays on the self-signed pair.
- `#!/bin/sh` without `set -e`: most failures are invisible.

Debian/Ubuntu: `setup_ldap_server_ubuntu.sh` (`setup.yaml:13-17`) is never reached because the install step fails first (1.6).

Open point: SOFL installs OpenLDAP 2.6 from Symas; whether `slapd`, `slappasswd` and `/etc/openldap/slapd.d` exist at the paths the script uses needs one live el8 run. The LDAP path was fixed and tested by the author recently (commit `652a853`, "mongodb: fix LDAP login").

### 3.2 `ldap-master` (client)

Row: `version` → `extra_ldap_server_ip` (NODE). `ldap-master:default` and `ldap-master:nodeN` are rewritten to the server IP by the generic regex (`cmd/anydbver/anydbver.go:1408-1424`).

On EL (`roles/user_security/tasks/setup.yaml:19-23`, `tools/setup_ldap_client.sh`): `yum install openssh-server openldap-clients nss-pam-ldapd authconfig`, `authconfig --enableldap --enableldapauth --ldapserver=ldap://<ip> --ldapbasedn=dc=percona,dc=local --enablemkhomedir --update`, `tls_reqcert allow` appended to `/etc/nslcd.conf`, restart `nslcd` and `sshd`, marker `/root/ldap-client.configured`. On el9 and el10 `authconfig` does not exist, the single `yum` transaction fails, every later command fails, and `touch` still makes the task succeed.

On Debian (`setup.yaml:25-29`, `tools/setup_ldap_client_ubuntu.sh`): debconf preseed for `ldap-auth-config` and `libnss-ldap` (bind DN `cn=ldapadm`, password = this node's `db_password`), install `libnss-ldap libpam-ldap ldap-utils`, append to `/etc/ldap/ldap.conf` and `/etc/pam.d/common-session`, disable nscd passwd/group cache, add `ldap` to `nsswitch.conf`. Reachable, but untested by any built-in test.

No step waits for the LDAP server node.

### 3.3 PSMDB with LDAP (`ldap node1 ldap-master:default psmdb:8.0`, test 8, no check)

`tools/setup_mongo_ldap.sh perconaro <psmdb password> <ldap ip> no secret` (`roles/mongodb/tasks/setup.yaml:73-77`, `creates: /etc/sasl2/mongodb.conf`):

1. `yum install openldap-clients cyrus-sasl-ldap cyrus-sasl-plain cyrus-sasl` (configure-time install).
2. `MECH=pam` → `MECH=ldap` in `/etc/sysconfig/saslauthd`.
3. `/etc/sasl2/mongodb.conf`: `pwcheck_method: saslauthd`, `saslauthd_path: /var/run/saslauthd/mux`, `log_level: 5`, `mech_list: plain`.
4. `/etc/saslauthd.conf`: `ldap_servers: ldap://<ip>:389`, `ldap_search_base: ou=People,dc=percona,dc=local`, `ldap_filter: (uid=%u)`.
5. `/root/mongo-allow-plain.conf` (`setParameter.authenticationMechanisms: PLAIN,SCRAM-SHA-1`) merged into `/etc/mongod.conf`.
6. `systemctl enable --now saslauthd` (two commands).
7. If the config has a replica set, comments out `replSetName:` and `replication:`, restarts mongod standalone, waits up to 60 s, creates `$external` user `perconaro` with role `read` on `percona`, checks login with PLAIN and the **hard-coded LDAP password `secret`**, exits 1 on failure, restores replication and restarts mongod.
8. `/root/mongo-ldap.configured` holds the login command line.

Timing: nothing waits for the LDAP server. The check works only because the PSMDB node usually takes longer to install than the LDAP node. If `ldap` is deployed with `password=` other than `secret`, step 7 fails and the deploy fails.

### 3.4 `kerberos` (Samba AD KDC) and `kerberos-server=` on psmdb

Rows: `kerberos`: `version` → `extra_kerberos_samba` = `1`, `password` → `extra_db_password` = `MyPassword2026`. `kerberos-server=nodeN` on psmdb (and ps, pg, ppg) → `extra_kerberos_samba_ip`, rewritten to the IP.

Server, Debian/Ubuntu only:

1. Install (`roles/user_security/tasks/main.yml:33-47`): apt `samba winbind bind9-dnsutils ldap-utils krb5-user net-tools iputils-ping`, noninteractive.
2. Configure (`setup.yaml:31-35`, `tools/setup_samba_kerberos.sh`, marker `/root/kerberos-samba.configured`): `apt-get update` and the same install again; remove `/etc/samba/smb.conf`; `samba-tool domain provision --realm EXAMPLE.NET --domain EXAMPLE --adminpass=<password> --option="ldap server require strong auth=No"`; users `dbauser01..03` (`DbaPassword1..3`), `devuser01..03` (`DevPassword1..3`); `/etc/krb5.conf` with `kdc` and `admin_server` = own IP; start `samba` **as a plain daemon, not a systemd unit**; overwrite `/etc/resolv.conf` with `nameserver 127.0.0.1`.

**(observed, jammy)** `smb.conf` has `server role = active directory domain controller`, `dns forwarder = 127.0.0.11`, `netbios name = NODE1`; `smbd`, `nmbd`, `winbind` enabled (and failed after a restart), `samba-ad-dc` masked. After a container restart nothing restarts `samba`.

On EL (the default OS) the apt task is skipped and the script's `apt-get` and `samba-tool` calls fail, but its last command is `touch`, so the deploy succeeds with **no KDC**, a rewritten `/etc/krb5.conf` and `/etc/resolv.conf` pointing at 127.0.0.1 (breaks Docker DNS on that node). The docs say to use `os:jammy` (`instructions.md:287`, `1127-1130`).

Client side for PSMDB (`roles/mongodb/tasks/setup.yaml:91-95`, `tools/setup_mongodb_kerberos.sh <kdc ip> <psmdb password>`, marker `/root/kerberos-mongodb.configured`):

1. `yum install krb5-workstation` or `apt-get install krb5-user`.
2. Wait for the server by SSH with `/vagrant/secret/id_rsa`: `test -f /root/kerberos-samba.configured`, 60 tries 5 s apart, then **continue even if it never appeared**.
3. `scp` the server `/etc/krb5.conf`, append `    <hostname> = EXAMPLE.NET` (lands in `[domain_realm]`).
4. Over SSH on the KDC: `samba-tool user create mongodbsvc_<hostname> 'SvcPassword2026'`, `spn add mongodb/<hostname>`, `domain exportkeytab /root/<hostname>_mongodb.keytab --principal=mongodb/<hostname>`; `scp` it to `/etc/mongodb.keytab`, `mongod:mongod` 0600.
5. `/etc/systemd/system/mongod.service.d/krb5.conf`: `[Service]` `Environment="KRB5_KTNAME=/etc/mongodb.keytab"`; `daemon-reload`.
6. Start mongod, create `$external` user `dbauser01@EXAMPLE.NET` with `root` (as `dba` if `/root/.mongorc.js` exists).
7. Stop mongod, `yq` set `net.bindIp: 0.0.0.0`, `security.authorization: enabled`, `setParameter.authenticationMechanisms: SCRAM-SHA-1,SCRAM-SHA-256,GSSAPI`, start mongod.

This runs before the replica set is initiated, so with `replica-set=` the `createUser` in step 6 hits a mongod that is not primary and fails silently. The KDC node needs sshd with the shared key; dbLaunch must keep that. **(observed, el9 client)** `/etc/krb5.conf`, the drop-in and the mongod parameters match the script.

### 3.5 Unreachable auth paths in this area

`samba_ad` (Samba AD built from source, `tools/install_samba_ad.sh`, `tools/setup_samba_ad.sh`), MIT `kerberos_server` (`tools/setup_kerberos_server.sh`), `kerberos_client` (`tools/setup_kerberos_client.sh`), `samba_ip`/`samba_pass`/`samba_sid` (`tools/setup_samba_ldap_client.sh`, and the Active Directory branch of `setup_mongo_ldap.sh`), KMIP (`install_pykmip`), Vault. None has an `ansible_arguments` row.

## 4. Tools and monitoring

### 4.1 `pmm-client`

Rows: `version` → `extra_pmm_client_version` (default `3`, `always_add`), `server` → `extra_pmm_url` (URL type). `server=nodeN[:port]` is rewritten to `https://admin:verysecretpassword1%5E@<ip><port>`; with no port Go inspects the server container and uses `:8443` if it exposes 8443, else `:443`, else nothing (`cmd/anydbver/anydbver.go:1368-1386`, `117-137`).

`playbook.yml:366-368` includes `roles/tools_and_monitoring/tasks/pmm-client.yaml`:

1. Load `roles/tools_and_monitoring/vars/main.yml` (`:1-3`). The version comes from `general_version` (`program='pmm-client'`) with the usual LIKE query (`vars/main.yml:6-17`): `pmm-client:3` on el9 resolves to `3.12.0-1`. Rows exist for el7 to el10 only.
2. Debian/Ubuntu: `apt deb:` from `os[dist].pmm_client.install_packages` (`:5-9`). Only `focal` is defined, with an amd64 URL under `/pmm2/`. jammy, noble, bookworm fail.
3. EL: `percona-release enable pmm3-client` or `pmm2-client`, as a shell command on every run (`:12-21`).
4. EL: `yum install pmm-client-<full version>.<dist>` (or `pmm2-client-…` for 2.x), GPG check off (`:22-27`).
5. Unless `install_only`: wait up to 120 tries of `curl -k <url>/graph/ | grep grafana` with 1 s sleeps, then up to 5 tries of `pmm-admin config --server-insecure-tls --server-url=<url>` 5 s apart, success also on "already exists"; fail with "pmm-admin config failed 5 times …" (`:29-42`). PMM 1.x branch (`:43-53`) is reachable only with a 1.x version string that has no `general_version` row.

The service registration (`pmm-admin add mongodb`) is in the MongoDB role (2.4 step 17); the other databases add themselves in their roles (files 03 and 04).

### 4.2 MinIO client tasks (`roles/tools_and_monitoring/tasks/minio-client.yaml:1-10`)

Run when `minio_url` is set, which is `pgbackrest s3=` (file 04). One `;` chain, so only the last command's status counts:

- `tar -xzf /vagrant/secret/minio-certs.tar.gz`: the archive is created by nothing in anydbver, so this fails; so do the `cp` of the CA and `chown -R minio` (no `minio` user);
- `update-ca-trust` (EL only);
- download `mc` from `https://dl.minio.io/client/mc/release/linux-amd64/mc` to `/usr/local/bin/mc` (amd64 even on arm64; MinIO no longer publishes there per the comment at `library/load_sql_from_s3:10-12`, so the file may be an error page);
- append `export MC_HOST_minio=https://UkVQ…:UkVQ…@minio.percona.local:9443` to `/root/.bashrc`.

Net effect: possibly a broken `/usr/local/bin/mc` and one `.bashrc` line. Nothing uses either.

### 4.3 `minio` on an OS node (no `docker-image`)

Rows: `version` → `extra_minio_version` (`latest`), `access-key`, `secret-key`, `bucket` (all `always_add`, all ignored by Ansible on purpose, `playbook.yml:257-264`). Go does not force `docker-image` for `minio` (only for `pmm-server` and `coroot-server`, `cmd/anydbver/anydbver.go:1027-1031`), so `anydbver deploy minio` builds an OS node. `minio` (`playbook.yml:83`) includes `tools_and_monitoring` (`playbook.yml:450-453`), which runs one shell block (`roles/tools_and_monitoring/tasks/main.yml:43-70`):

- `minio` and `mcli` (renamed `mc`) from pgsty GitHub releases pinned to `RELEASE.2026-08-04T00-00-00Z`, into `/usr/local/bin`;
- `/etc/systemd/system/minio.service` (`User=minio`, `EnvironmentFile=/etc/sysconfig/minio`, `Restart=always`, `LimitNOFILE=65536`), `useradd -m minio`;
- `/etc/sysconfig/minio`: `MINIO_VOLUMES="/home/minio"`, `MINIO_OPTS="--certs-dir /etc/minio/certs --address :9443"`, root user `UkVQTEFDRS1XSVRILUFXUy1BQ0NFU1MtS0VZ` and password `UkVQTEFDRS1XSVRILUFXUy1TRUNSRVQtS0VZ` (base64 of "REPLACE-WITH-AWS-ACCESS-KEY" and "…-SECRET-KEY");
- TLS from `tools/generate_ssl_certs.sh minio.percona.local client` (downloads cfssl "latest", amd64), CA trusted with `update-ca-trust` (EL path);
- `systemctl enable --now minio`, `MC_HOST_localhost` line in `~/.bashrc`, wait up to 60 s, `mc mb --ignore-existing localhost/backup`.

This MinIO listens on **9443 with different credentials** from the docker-image MinIO (9000, `UIdgE4…`/`7UdlDz…`). `pbm s3=` and `pgbackrest s3=` always build the 9000 URL with the docker-image credentials (`cmd/anydbver/anydbver.go:1388-1405`), so they cannot use an OS-node MinIO. All examples use `minio:docker-image`. The block is installed before the `install_only` split.

Everything else in `tools_and_monitoring/tasks/main.yml` (podman, Percona Toolkit, perf, cloning anydbver, PMM server under podman in `setup.yaml`) is unreachable (see "Unreachable features").

### 4.4 `nfs-server` and `nfs-client`

Rows: `nfs-server`: `version` → `extra_nfs_server` = `1`. `nfs-client`: `version` → `extra_nfs_client` = `1`, `server` → `extra_nfs_client_server` (NODE, rewritten to IP), `mount` → `extra_nfs_client_mount` = `/mnt/nfs`. Alias `nfs` → `nfs-server`.

Server (`roles/tools_and_monitoring/tasks/nfs-server.yaml`), no install/configure split:

1. `nfs-utils` (RedHat family) or `nfs-kernel-server` (Debian family, with `update_cache`) (`:1-12`).
2. `/srv/nfs`, mode 0777 (`:14-18`).
3. `mount -t tmpfs -o size=512m,mode=0777 tmpfs /srv/nfs` unless already a mount point (`:20-30`). Not in `/etc/fstab`: gone after a container restart.
4. Disable NFSv2/v3: `vers2=n`, `vers3=n` after `[nfsd]` in `/etc/nfs.conf` (EL), or `RPCNFSDOPTS="-N 2 -N 3"` in `/etc/default/nfs-kernel-server` (Debian) (`:32-49`).
5. `/etc/exports` = `/srv/nfs *(rw,sync,no_subtree_check,fsid=0)` plus newline, 0644 (`:51-56`).
6. `nfs-server` or `nfs-kernel-server` enabled and started, restarted if the config changed (`:58-70`); `exportfs -rav` if exports changed (`:72-75`).

This needs the privileged container (the default, **(observed)** `Privileged=true`) and the host kernel `nfsd` module.

Client (`nfs-client.yaml`): `nfs-utils` or `nfs-common` (`:1-12`); mount point 0755 (`:14-18`); `wait_for` the server port 2049, timeout 180 s (`:20-24`); `ansible.posix.mount` `src=<ip>:/`, `fstype=nfs4`, `opts=vers=4,soft,_netdev`, `state=mounted` (`:26-32`). `state=mounted` also writes `/etc/fstab`: `<ip>:/ /mnt/nfs nfs4 vers=4,soft,_netdev 0 0`.

Included at `playbook.yml:374-380`, before any database role, so a database on the client node starts after the share is mounted (`pgbackrest:repo=/mnt/nfs/pgbackrest`, help example).

### 4.5 `valkey` on an OS node

Fails at the playbook pre-check (1.8). Valkey works only with `docker-image`, as the failure message says.

## 5. ClickHouse on an OS node

Rows: `version` → `extra_clickhouse_version` (`26.8`), `master` → `extra_master_ip` (NODE), `cluster` → `extra_cluster_name` (`cluster1`), `shard` → `extra_clickhouse_shard` (`1`), `user` → `extra_db_user` (no default), `password` → `extra_db_password` (`verysecretpassword1^`). Alias `clickhouse-server`. OS coverage: el8, el9, el10, jammy, noble, bookworm; x86_64 and aarch64.

Version SQL (`roles/clickhouse/vars/main.yml:6-10`):

```sql
select * from clickhouse_version
where (version = '<v>' or version like '<v>.%') and os='<dist>' and arch='<arch>'
ORDER BY CAST(version AS INTEGER) DESC,
  CAST(SUBSTR(version, INSTR(version,'.')+1) AS INTEGER) DESC,
  CAST(SUBSTR(SUBSTR(version, INSTR(version,'.')+1), INSTR(SUBSTR(version, INSTR(version,'.')+1),'.')+1) AS INTEGER) DESC,
  LENGTH(version) DESC, version DESC LIMIT 1
```

Tasks (`roles/clickhouse/tasks/main.yml`), with no `install_only` split:

1. Fail with "No ClickHouse <v> package for <dist> <arch> …" when no row (`:3-8`).
2. EL: `repo_file` (`/etc/yum.repos.d/clickhouse.repo`) with `[clickhouse-stable]`, `name=ClickHouse stable`, `baseurl=https://packages.clickhouse.com/rpm/stable/`, `gpgcheck=0`, `enabled=1` (`:10-19`). Debian: `apt-transport-https`, `ca-certificates`, then `/etc/apt/sources.list.d/clickhouse.list` = `deb [trusted=yes] https://packages.clickhouse.com/deb stable main`, `apt update` (`:21-37`).
3. One transaction: `clickhouse-server-<v>`, `clickhouse-client-<v>`, `clickhouse-common-static-<v>` (deb: `=<v>`) (`:42-45`). `debug_packages` (`clickhouse-common-static-dbg`) is not installed.
4. Cluster members (`:53-67`): every inventory host with `extra_clickhouse_version`, as `{num: node number from the host name, ip: ansible_host, root: its extra_master_ip or its own IP, shard}`, filtered to `root == this node's keeper IP`, sorted by node number.
5. Keepers (`:71-76`): the root, plus the next two members by node number when there are three members or more.
6. `/etc/clickhouse-server/config.d/anydbver.xml` (`clickhouse:clickhouse`, 0640) from `templates/anydbver-config.xml.j2`: `listen_host` `0.0.0.0` and `::1` with `listen_try 1`; `interserver_http_host` = node IP; macros `cluster`, `shard`, `replica` = short hostname (`ansible_hostname`, e.g. `node1`); a `keeper_server` block (TCP 9181, Raft 9234, `server_id` = position in the keeper list, raft members by IP) only on keeper nodes; `zookeeper` nodes = keepers on 9181; `remote_servers.<cluster>` with one `shard` per shard value, `internal_replication true`, replicas on port 9000 with user and password in clear text.
7. `/etc/clickhouse-server/users.d/anydbver.xml` (0640): `default` user with `<password remove="remove"/>`, `password_sha256_hex` of the password, `access_management 1`; plus a second user when `user=` is given (`networks ::/0`, profile and quota `default`).
8. Remove `/etc/clickhouse-server/users.d/default-password.xml` (`:96-99`).
9. `/root/.clickhouse-client/config.xml` (0600, dir 0700) with user and password (`:101-116`).
10. `systemctl restart clickhouse-server`, enabled (`:118-122`).
11. Wait for `select 1`: 60 tries, 2 s (`:124-130`).
12. Wait for Keeper quorum (`select count() from system.zookeeper where path='/'`): 60 tries, 5 s (`:134-140`). This is the only cross-node wait; the cluster layout itself is computed from the inventory, so there is no ordering between nodes.

Surprises: `user=default` cannot work, the generic regex rewrites any option value `default` to node0's IP (`cmd/anydbver/anydbver.go:1408-1424`, comment at `roles/clickhouse/vars/main.yml:16-19`). The keeper and member layout uses only one level of `master=`. OS-node and docker-image ClickHouse nodes are never in the same cluster: docker-image topology is computed separately (`cmd/anydbver/anydbver.go:2399-2418`).

## 6. Timing and polling summary

| Wait | Where | Interval | Limit |
|---|---|---|---|
| Local mongod up (create user) | `roles/mongodb/tasks/setup.yaml:23` | 2 s | none |
| Local mongod up, primary has PRIMARY, member added | `tools/setup_mongo_replication.sh:12`, `21-26` | 2 s | none |
| mongos answers (restarting it) | `tools/setup_mongos.sh:20` | 2 s | none |
| Each shard has PRIMARY (as dba/secret) | `tools/setup_mongos.sh:29` | 1 s | none |
| `addShard` until listed | `tools/setup_mongos.sh:30-33` | 1 s | none |
| pbm-agent process exists, then `pbm config` once | `tools/setup_pbm_agent.sh:56` | 5 s | none, background |
| Primary writable (mongot user) | `roles/mongodb/tasks/setup.yaml:150-151` | 2 s | none |
| mongot SERVING | `setup.yaml:163-170` | 3 s | 60 tries |
| mongod after LDAP restart | `tools/setup_mongo_ldap.sh:68` | 1 s | 60 tries, then continues |
| Samba marker on KDC (SSH) | `tools/setup_mongodb_kerberos.sh:16-21` | 5 s | 60 tries, then continues |
| PMM server Grafana | `pmm-client.yaml:37` | 1 s + curl | 120 tries, then 5 config tries 5 s apart |
| NFS server port 2049 | `nfs-client.yaml:20-24` | 1 s | 180 s |
| ClickHouse local, Keeper quorum | `roles/clickhouse/tasks/main.yml:124-140` | 2 s, 5 s | 60 tries each |
| MinIO OS node up | `roles/tools_and_monitoring/tasks/main.yml:69` | 1 s | 60 tries, then continues |
| LDAP server | nowhere | | |

Every unbounded loop is bounded only by the global playbook timeout (`cmd/anydbver/anydbver.go:1663`, file 02). Randomness: keyfile content (once per host), slapd SSHA salt, MinIO and cfssl CA keys, `percona-release` and unpinned mongosh "latest" at install time, yq "latest" at Ansible image build time.

## 7. Speed notes

What can move into a prebuilt image (pure function of OS, arch and version row):

- PSMDB/MongoDB: repo file, `percona-release` (pin or record its version), the package set. `/etc/mongod.conf` can be fully rendered at build time: it contains no IP and no host-specific value (wiredTiger cache, `bindIp 0.0.0.0`, auth, `keyFile` path, `replSetName`, `clusterRole`, mongot parameters). The `.applied` markers, `/root/replica-<rs>.yaml`, `.mongorc.js`/`.mongoshrc.js` also depend only on parameters.
- PBM, mongot, pmm-client packages and their repo enables.
- Packages installed today at configure time: `cyrus-sasl*`, `openldap-clients` (LDAP), `krb5-workstation`/`krb5-user` (Kerberos), Samba packages (installed twice today), `nfs-utils`/`nfs-common`/`nfs-kernel-server`, ClickHouse packages and repo, MinIO and cfssl binaries.
- `yq` and `/vagrant/tools`, `/vagrant/configs`: copy once into the image instead of rsync per node (the 19 MB `tools/anydbver` binary alone is copied to every node today).

What must stay at configure time:

- Keyfile copy from the host secret dir (a secret, and shared across deploys).
- Anything with an IP or a peer: `rs.initiate`/`rs.add`, `mongos.conf` `configDB`, `addShard`, `pbm config` (endpoint is a container name, known before start, but needs the replica set up), `pmm-admin config`/`add`, ClickHouse `config.d/anydbver.xml` (IPs, keepers), NFS mount, LDAP/Kerberos client wiring, Samba provision (embeds its own IP), slapd setup.
- The `dba` user: it needs a running mongod. It could be created during the image build by starting mongod in a `RUN` step, which leaves data files in the image; worth measuring, and the file ownership and WiredTiger files must then match a fresh start.

Today's waste: per replica set member, one extra `docker run` of the Ansible image just to copy a keyfile (`pkg/unmodified_docker/percona-server-mongodb.go:76-78`); mongod restarted up to four times; `percona-release enable` re-run each deploy; the PSMDB `enable-auth` helper always fails; Samba packages installed twice; pmm-admin waits on Grafana with a per-try curl.

## Contract items

1. PSMDB/MongoDB nodes resolve the version row with the LIKE prefix query, including its prefix quirk (`pbm:2.1` → 2.17.x) (`roles/mongodb/vars/main.yml:60-66`, `70-79`).
2. Installed MongoDB packages are exactly `packages.split('|')` of the row, never `debug_packages` (`roles/mongodb/tasks/main.yml:57-79`).
3. PSMDB repo enabled with `percona-release enable <repo_enable_str>`; MongoDB Community repo file content as in 2.3 (`roles/mongodb/tasks/main.yml:29-44`).
4. `/etc/mongod.conf` gains wiredTiger `cacheSizeGB: 1`, `bindIp 0.0.0.0`, `security.authorization: enabled`, and with `replica-set` `security.keyFile: "/etc/<rs>-keyfile"` and `replication.replSetName` (`roles/mongodb/tasks/setup.yaml:6-59`, `configs/mongo/*.conf`).
5. User `dba` with role `root` in `admin`, password from `password=` (default `secret`) (`roles/mongodb/tasks/setup.yaml:16-32`).
6. `/root/.mongorc.js` and `/root/.mongoshrc.js` each contain `db = connect("mongodb://dba:<password>@127.0.0.1:27017/admin")` (`setup.yaml:30-31`).
7. Keyfile `/etc/<rs>-keyfile` is a copy of host `secret/<cluster>-keyfile` (1008 base64 bytes, no newline), 0400 `mongod:mongod`; host gets `secret/<rs>-keyfile` and `secret/<rs>-keyfile-docker` (`pkg/unmodified_docker/percona-server-mongodb.go:18-82`, `setup.yaml:43-49`).
8. Marker files: `/root/<opts>.applied`, `/root/replica-<rs>.yaml`, `/root/replica-<rs>.applied`, `/root/<rs>.init`; `/root/shardsrv.applied` and `/root/configsrv.applied` do not exist (`setup.yaml`).
9. Replica set members are `<ip>:27017`, member 0 is the node without `master=`; config server sets are initiated with `configsvr: true` (`tools/setup_mongo_replication.sh:11-27`).
10. `role=shard` adds `sharding.clusterRole: shardsvr`, `role=cfg` adds `configsvr` (`configs/mongo/shardsrv.conf`, `configsrv.conf`).
11. mongos node: `/etc/mongos.conf` as in 2.6, `/etc/<cfgRS>-keyfile`, `/etc/systemd/system/mongos.service`, `/etc/sysconfig/mongos` (EL), mongod disabled and stopped, mongos active and not enabled, all shards listed in `sh.status()`, role `pbmAnyAction` granted to `dba`, `/root/mongos.configured` (`setup.yaml:172-206`, `tools/setup_mongos.sh`).
12. PBM: package `percona-backup-mongodb-<v>.<os>.<arch>`; `/etc/sysconfig/pbm-agent` URI `mongodb://dba:secret@127.0.0.1:27017/?authSource=admin…`; `/etc/pbm-storage.conf` and `/root/pbm_config.yaml` as in 2.7; `~/.bashrc` exports `PBM_MONGODB_URI`; `pbm status` shows S3 storage with `s3=` (test 41) (`tools/setup_pbm_agent.sh`).
13. PBM without `s3=` uses filesystem storage `/nfs/local_backups` on the shared host mount (`tools/setup_pbm_agent.sh:16-24`).
14. mongot: mongod `setParameter` block from `configs/mongo/mongot.conf`; `/etc/mongot/mongot.yml` (root:mongod 0640); `/etc/mongot/secrets/passwordFile` (mongod 0400, no newline); user `mongot` with `searchCoordinator`; `mongot` enabled and active; `localhost:8080/health` reports `SERVING` (test 59) (`setup.yaml:97-170`).
15. PMM client: `pmm-client-<v>.<dist>` from `general_version`; `pmm-admin config --server-insecure-tls --server-url=https://admin:verysecretpassword1%5E@<ip>:<port>`; MongoDB service added with `--username=dba`, `--replication-set=<rs>` when set, `--cluster=<cluster>` (`pmm-client.yaml`, `setup.yaml:213-224`).
16. `ldap` (el7/el8): slapd with suffix `dc=percona,dc=local`, root DN `cn=ldapadm,…`, users `postgres`, `perconaro`, `dba` with the `ldap` password, groups `dbas`, `developers`, `/root/ldaprootpasswd.ldif` (`tools/setup_ldap_server.sh`).
17. `ldap-master` on EL: `authconfig` LDAP client to `ldap://<ip>`, `/root/ldap-client.configured` (`tools/setup_ldap_client.sh`).
18. PSMDB with `ldap-master`: `/etc/sasl2/mongodb.conf`, `/etc/saslauthd.conf`, saslauthd enabled and active with `MECH=ldap`, `authenticationMechanisms: PLAIN,SCRAM-SHA-1`, `$external` user `perconaro` (read on `percona`), `/root/mongo-ldap.configured` (`tools/setup_mongo_ldap.sh`).
19. `kerberos` on Debian/Ubuntu: Samba AD DC for `EXAMPLE.NET`, six test users, `/etc/krb5.conf` with own IP as KDC, `samba` process running outside systemd, `/etc/resolv.conf` = `nameserver 127.0.0.1`, `/root/kerberos-samba.configured` (`tools/setup_samba_kerberos.sh`).
20. `kerberos` on EL: deploy succeeds with no KDC, but `/etc/krb5.conf`, `/etc/resolv.conf` and the marker are written (`tools/setup_samba_kerberos.sh:6-46`).
21. PSMDB with `kerberos-server`: `/etc/mongodb.keytab` (mongod 0600), drop-in `KRB5_KTNAME`, `/etc/krb5.conf` from the KDC plus the hostname mapping, `$external` user `dbauser01@EXAMPLE.NET` (root), GSSAPI in `authenticationMechanisms`, SPN `mongodb/<hostname>` and account `mongodbsvc_<hostname>` on the KDC (`tools/setup_mongodb_kerberos.sh`).
22. `nfs-server`: tmpfs `/srv/nfs` (512m), `/etc/exports` line, NFSv4 only, server unit enabled and active (`nfs-server.yaml`).
23. `nfs-client`: mounted `<ip>:/` at `mount=` (default `/mnt/nfs`) as nfs4 with `vers=4,soft,_netdev`, and the same line in `/etc/fstab` (`nfs-client.yaml:26-32`).
24. `minio` without `docker-image`: OS MinIO on 9443 with TLS, credentials `UkVQ…`, bucket `backup`, `minio.service` enabled (`roles/tools_and_monitoring/tasks/main.yml:43-70`).
25. `valkey` without `docker-image` fails with the playbook's "Nothing in this ansible image installs extra_valkey_version" message and exit code 4 (`playbook.yml:254-273`).
26. ClickHouse: repo file, three packages, `config.d/anydbver.xml`, `users.d/anydbver.xml`, `/root/.clickhouse-client/config.xml`, no `users.d/default-password.xml`, `clickhouse-server` enabled and active, Keeper on the root plus two members when there are three or more, `system.clusters` lists every member (tests 56, 57) (`roles/clickhouse/**`).
27. Every OS node: `sudo`, `iproute`/`iproute2`, newest `ca-certificates` (EL), `alias ll='ls -l'` in `/root/.bash_profile`, `/vagrant/{tools,configs,secret,Docker/tools}` populated, `/vagrant/tools/yq` on MongoDB nodes (`playbook.yml:283-323`, `common/tasks/copy_files.yaml`).
28. `percona-release` installed on EL nodes that request any Percona product, plus `/etc/yum.repos.d/percona-prel-release.repo` and `percona-telemetry-release.repo` as the current `percona-release` writes them (`playbook.yml:334-346`).

## Cross-node integrations

| From (keyword, option) | To | Mechanism | Wait | Code |
|---|---|---|---|---|
| psmdb/mongodb `replica-set`, no `master` | itself | `rs.initiate` with own IP | local mongod, no timeout | `tools/setup_mongo_replication.sh:11-17` |
| psmdb/mongodb `replica-set`, `master=nodeN` | primary | `rs.add` of own IP | PRIMARY on master, no timeout | `tools/setup_mongo_replication.sh:18-27` |
| psmdb `role=cfg` + `replica-set` | itself | `rs.initiate` with `configsvr: true` | as above | `tools/setup_mongo_replication.sh:13-14` |
| psmdb `mongos-cfg:rs/nodes` | config replica set | `/etc/mongos.conf` `configDB` | mongos restart loop, no timeout | `configs/mongo/mongos.conf.j2:12`, `tools/setup_mongos.sh:15-20` |
| psmdb `mongos-shard:rs/nodes,…` | shard replica sets | `sh.addShard`, `pbmAnyAction` role | PRIMARY on each shard as dba/secret, no timeout | `tools/setup_mongos.sh:22-36` |
| pbm `s3=nodeN/bucket` | MinIO docker-image node | `pbm config` with S3 storage, container name, port 9000 | pbm-agent process only | `cmd/anydbver/anydbver.go:1388-1405`, `tools/setup_pbm_agent.sh:25-56` |
| pbm (no `s3`) | all nodes via host `/nfs` | filesystem storage | none | `tools/setup_pbm_agent.sh:16-24` |
| mongot | local mongod | change stream, gRPC 27028, user `mongot` | writable primary, then SERVING | `roles/mongodb/tasks/setup.yaml:97-170` |
| pmm-client `server=nodeN[:port]` | PMM server docker-image node | `pmm-admin config`, `pmm-admin add mongodb` | Grafana 120 tries, config 5 tries | `pmm-client.yaml:29-42`, `setup.yaml:213-224` |
| `ldap-master:nodeN` / `default` | `ldap` node | nslcd/authconfig client; saslauthd for PSMDB | none | `tools/setup_ldap_client.sh`, `tools/setup_mongo_ldap.sh` |
| psmdb `kerberos-server=nodeN` | `kerberos` node | SSH + `samba-tool` SPN and keytab, `scp` krb5.conf | marker via SSH, 60 x 5 s, then continues | `tools/setup_mongodb_kerberos.sh` |
| `nfs-client:server=nodeN` | `nfs-server` node | nfs4 mount + fstab | port 2049, 180 s | `nfs-client.yaml:20-32` |
| clickhouse `master=nodeN` | root ClickHouse node | Keeper (root + 2), `remote_servers`, macros | Keeper quorum 60 x 5 s | `roles/clickhouse/tasks/main.yml:53-140` |
| pgbackrest `s3=` (MinIO client tasks) | none in practice | `mc` download, `.bashrc` line | none | `minio-client.yaml:1-10` |

## Unreachable features

Evidence for "no row" is the absence of the variable in `ansible_arguments` (list below); none is set by Go either, except `extra_install_only`.

1. Roles `vault`, `docker`, `kubernetes`: triggered only by `extra_percona_vault_version`, `extra_docker`, and the k3s/kubeadm/operator/`extra_cert_manager`/`extra_k8s_*`/`extra_vites_version` vars (`playbook.yml:324-327`, `445-448`, `roles/user_security/tasks/main.yml:13-16`). Kubernetes is driven only by the kubectl provider and `run_k8s_operator.py`.
2. `tools_and_monitoring`: podman, Percona Toolkit, perf, anydbver git clone (`main.yml:4-41`), PMM server under podman/docker (`setup.yaml:1-18`): `extra_podman`, `extra_pmm_server_version`, `extra_percona_toolkit_version`, `extra_perf`, `extra_anydbver` have no rows.
3. `user_security`: KMIP (`main.yml:3-6`, `setup.yaml:49-53`), Samba AD from source (`main.yml:27-31`, `setup.yaml:1-5`), MIT Kerberos server and client (`setup.yaml:37-47`), bionic pre-setup (`main.yml:18-21`, no bionic image).
4. MongoDB: `extra_pbm_agent` path (`playbook.yml:34`, `setup.yaml:209`, `tools/setup_pbm_agent.sh:4-6`); Samba AD LDAP for Mongo (`setup.yaml:79-89`); `--query-source=profiler` (`setup.yaml:222`); apt refresh for old PSMDB (`main.yml:49-55`); the `pkg:` dict (`vars/main.yml:7-56`); `pbm_version_short`, `pmm_client_full_name` (`playbook.yml:168-169`).
5. `ldap` on el9, el10 and every Debian/Ubuntu base image: fails on the missing `package_description.yaml` key, so `setup_ldap_server_ubuntu.sh` never runs (`common/tasks/install_db_packages.yml:29-70`).
6. `pmm-client` on jammy, noble, bookworm: fails on the missing `pmm_client` key (`pmm-client.yaml:5-9`).
7. `/vagrant/secret/minio-certs.tar.gz` and `/vagrant/secret/ldap-certs.tar.gz`: read, never written (`minio-client.yaml:4`, `tools/setup_ldap_server.sh:147`).
8. `common/tasks/repo_cache.yaml` and `copy_files.yaml:83-87`: need `LOCAL_REPO_CACHE` in the controller env, never set.
9. `valkey` OS path: no role; the pre-check rejects it (`playbook.yml:254-273`).
10. `extra_sync_is_required`: no row, so `sync_is_required` is always empty and files are always synced (`playbook.yml:10`, `309-311`).

### The 70 `extra_*` variables read by `playbook.yml` with no `ansible_arguments` row

`extra_anydbver`, `extra_backend_ip`, `extra_cert_manager`, `extra_channel`, `extra_debug_packages`, `extra_docker`, `extra_docker_registry`, `extra_galera`, `extra_innodb_ruby_version`, `extra_install_only` (set by Go for cache images), `extra_k3s_flannel_backend`, `extra_k3s_registry`, `extra_k3s_token`, `extra_k3s_url`, `extra_k3s_version`, `extra_k8s_minio`, `extra_k8s_namespace`, `extra_k8s_pmm`, `extra_kerberos_client`, `extra_kerberos_server`, `extra_kmip_server`, `extra_kube_config`, `extra_kubeadm_url`, `extra_kubeadm_version`, `extra_mariabackup`, `extra_minio`, `extra_mydumper_version`, `extra_mysql_connector_java_version`, `extra_mysql_dot_net`, `extra_mysql_ndb_data_nodes`, `extra_mysql_ndb_data_version`, `extra_mysql_ndb_management_nodes`, `extra_mysql_ndb_management_version`, `extra_mysql_ndb_sql_nodes`, `extra_mysql_ndb_sql_version`, `extra_mysql_random_data_load_version`, `extra_odyssey_version`, `extra_orchestrator_version`, `extra_pbm_agent`, `extra_percona_k8s_op_ps_version`, `extra_percona_k8s_op_psmdb_version`, `extra_percona_k8s_op_pxc_version`, `extra_percona_pg_op_version`, `extra_percona_postgresql_version2`, `extra_percona_toolkit_version`, `extra_percona_vault_version`, `extra_percona_xtradb_cluster_galera`, `extra_perf`, `extra_pg_stat_monitor`, `extra_pgpool_version`, `extra_pmm_server_version`, `extra_podman`, `extra_postgresql_version2`, `extra_proxysql_ip`, `extra_proxysql_version`, `extra_python3_pg_version`, `extra_samba_ad`, `extra_samba_ip`, `extra_samba_kerberos`, `extra_samba_pass`, `extra_samba_sid`, `extra_sample_db`, `extra_server_hostname`, `extra_sync_is_required`, `extra_sysbench_pg`, `extra_tests_enabled`, `extra_vault_url`, `extra_vites_version`, `extra_walg_version`, `extra_zalando_pg_op_version`.

Reverse direction: `extra_valkey_version` and `extra_sentinel` have rows and no reader.

### `tools/` scripts referenced by nothing

Searched in `playbook.yml`, `roles/`, `common/`, `configs/`, `library/`, `cmd/`, `pkg/`, `images-build/`, `Docker/`, other `tools/` scripts, `Makefile`, `test-all.sh`, the SQL dump, the skill and the docs. **13** scripts: `add_samba_users_and_groups.sh`, `create_backup_server.sh`, `create_k8s_user_cert.sh`, `docker_registry_cache.sh`, `fix_wsrep_cluster_address.sh`, `generate_ldap_ssl_certs.sh`, `install_postgresql_source.sh`, `restore_from_minio.sh`, `setup_ldap_server_password_policy.sh`, `setup_metallb.sh`, `setup_pg_tpch.sh`, `sysbench_oltp_ro.sh`, `sysbench_pg_oltp_ro.sh`.

Referenced only from unreachable tasks (this area): `install_samba_ad.sh`, `setup_samba_ad.sh`, `setup_kerberos_server.sh`, `setup_kerberos_client.sh`, `setup_samba_ldap_client.sh`, `pre-setup_ldap_server.sh`, `setup_ldap_server_ubuntu.sh` (in practice), `setup_vault_server.sh`, `setup_docker_registry.sh`, `setup_k3s_docker_registry.sh`, `setup_k8s_kubeadm.sh`. `tools/percona-release-latest.noarch.rpm` is an untracked local file, not part of the repository.

## Open questions

1. **MongoDB on Debian/Ubuntu.** The version DB has no Debian rows, so anydbver cannot deploy PSMDB or MongoDB on jammy. BRIEF.md Phase 2 asks for a jammy replica set. Change the Phase 2 target to el8/el9, or is adding Debian rows in scope (that would be a behaviour change)?
2. **yq byte parity.** `/etc/mongod.conf` is produced by yq "latest" at Ansible image build time, with comment movement that depends on the yq version. Is a semantic match (same YAML after parsing, same comments) enough, or must dbLaunch bundle a pinned yq and run the same merges?
3. **Bugs that are part of today's end state.** Hard-coded `dba:secret` in the PBM URI and in `setup_mongos.sh`, the LDAP test password `secret`, `kerberos` on EL silently doing nothing (and breaking DNS), `minio` OS nodes on 9443 with other credentials, `mongos-cfg` without `mongos-shard` never starting mongos, mongos not enabled, MongoDB Community `mongos.service` calling a Percona helper, PBM `s3=nodeN` without a bucket. Rule 1 says identical. Should dbLaunch reproduce each of these, or may it fix the ones where anydbver produces a broken environment (a fix changes only cases that do not work today)?
4. **Validation that anydbver does late.** `valkey` without `docker-image`, `psmdb mongot` with the default 8.0, `ldap` on el9, `pmm-client` on jammy fail inside Ansible with exit 4 today, after the containers are created. May dbLaunch fail earlier with the same message and exit code, or must it also create the containers first?
5. **Configure-time randomness and "latest".** `percona-release` latest, unpinned `percona-mongodb-mongosh` / `mongodb-mongosh` / `mongodb-database-tools`, `ca-certificates` latest. With prebuilt images these freeze at build time. Is an image rebuilt when the vendor publishes a newer one, or is "the newest at the time the image was built" acceptable?
6. **Live verification still needed:** `ldap` on el8 with Symas SOFL paths, MongoDB Community sharding, Kerberos with `replica-set=`. Can Phase 0 run one anydbver deploy of each to record the real end state?
7. **`/root/.ansible`, `/root/pbm-start.log` (holds a PID), `/etc/hosts` lines from the LDAP script:** should the harness ignore Ansible artifacts and PIDs?
8. **Service persistence.** `samba` and `mongos` do not survive a container restart, the NFS tmpfs is lost. Is behaviour after `docker restart` part of the contract?
