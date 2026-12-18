# 06. docker-image provider, k3d and operators, chaos, Everest, fast-mode coverage

Scope: anydbver v0.1.58 (commit `4ed34c7`). Paths are relative to the anydbver checkout. `anydbver.go` means `cmd/anydbver/anydbver.go`, `ud/` means `pkg/unmodified_docker/`, `op.py` means `tools/run_k8s_operator.py`. Docker Hub tag data was read on 2026-12-18.

## 1. How a node becomes a docker-image or kubectl node

### 1.1 Parsing

- `ParseDeploymentKeyword` (`anydbver.go:974-1036`) splits `kw:rest` on the first `:`, resolves the keyword alias (`keyword_aliases`), then splits `rest` on `,`. The first item is the version when `IsDeploymentVersion` accepts it, otherwise the version is set to `latest` (`anydbver.go:996-1001`). Each `k=v` or bare `k` becomes an arg, with `subcmd_aliases` applied to the key (only `primary` to `master` exists).
- Bare `docker-image` gives `args["docker-image"]=""`. `docker-image=img:tag` keeps the whole value; `CreateContainer` later splits it on the **first** `:` into image and version (`ud/container.go:9-13`). The tag overrides the DSL version.
- `coroot-server` and `pmm-server` always get `docker-image=""` when absent (`anydbver.go:1027-1031`), so they are always docker-image nodes. `pmm:3.7.0,port=12443` is a docker-image node without the user writing `docker-image`.
- `mongos-shard`, `mongos-cfg`, `haproxy-pg`, `haproxy-patroni`, `haproxy-galera` and `pgbouncer` are parsed as a raw node list; no options, so `docker-image` can never be set on them (`anydbver.go:988-994`).

### 1.2 Provider per node (`deployHosts`, `anydbver.go:2295-2346`)

The loop walks the DSL in order. For each `nodeN` token it starts a new node with the global provider (`docker` unless `-p`, `anydbver.go:2840-2842`) and adds `nodeN=el8` to the OS list. For each keyword:

| Condition (first match wins) | Effect |
|---|---|
| `os:X` | node OS = X |
| any arg named `docker-image` | provider `docker-image`, node dropped from the OS list (no OS container) |
| arg `expose` | remembered as the OS container's published port (OS nodes only, the chain is `else if`) |
| `k3d` | provider `kubectl`, global `--cpus` copied into `cpus=` unless set (`anydbver.go:2289-2293`), and **the k3d cluster is created right here** (`anydbver.go:2334`) |
| literal `provider:kubectl` | provider `kubectl`, no cluster created |
| keyword ending in `-operator` on a non-kubectl node | provider `kubectl`, `createK3dCluster` with default `k3d` args (`anydbver.go:2338-2345`) |

So k3d clusters are created during parsing, before the network exists and before any other node (the namespace was already destroyed by then, `anydbver.go:3032-3039`). k3d creates the network itself (`--network`), and `createNamespace` later ignores "already exists".

### 1.3 Execution order (verified)

1. `validateDeployKeywords`, `validateDeployOptions`, `validateDeployVersions`, then `deleteNamespace` unless `--keep` (`anydbver.go:3032-3039`).
2. During the parse loop: every k3d cluster, sequentially, in DSL order.
3. `CreateSshKeysForContainers` (runs the Ansible image once if `secret/id_rsa.pub` is missing, `pkg/common/profile.go:29-51`).
4. `createNamespace`: network, then every OS container (`anydbver.go:2388-2389`, `565-582`). docker-image nodes get no container here.
5. ClickHouse topology recorded (`anydbver.go:2399-2418`).
6. `deployHost` for every node **in node index order, sequentially** (`anydbver.go:2419-2423`): docker-image nodes run `docker run` plus their in-line waits; kubectl nodes run `run_k8s_operator.py`; OS nodes only append an inventory line.
7. `WaitClickHouse` (`anydbver.go:2424`).
8. `SetupContainer` for every docker-image keyword, in node order (`anydbver.go:2426-2438`): MongoDB replica set and MySQL group replication wiring.
9. Ansible playbook for OS nodes (`anydbver.go:2440`), skipped when the inventory is empty (`anydbver.go:1543-1547`).
10. `startCacheImageBuilds`, then `SetupCoroot` (`anydbver.go:2441-2444`).

Correction for BRIEF 4b: it is not "docker-image nodes first, then OS nodes". It is "k3d clusters, OS containers created, then docker-image containers and k8s operators interleaved in node order, then docker-image setup, then Ansible, then Coroot". Operators on a k3d node run before the playbook, so an operator can never depend on an OS node being configured.

### 1.4 Mixing rule and exit code 5

In `deployHost` for a docker-image node, every keyword except `coroot-client` must carry `docker-image`; otherwise it logs `Can't mix docker-image items with non-docker. Please keep only a single docker-image command per node.\n Problem with node %s and definition %v` and exits 5 (`anydbver.go:1283-1299`). This check runs **after** the destroy, after k3d creation and after earlier nodes were created, not in the validation phase. Two docker-image keywords on one node both run `docker run` with the same container name, so the second fails with a docker name conflict (exit 1).

### 1.5 Validation that docker-image skips

- `validateDeployVersions` skips any keyword with `docker-image` (`anydbver.go:2005-2009`): any tag is accepted.
- `unknownDeployOptions` skips it too (`anydbver.go:2211-2215`): any option name is accepted and silently ignored if unused. Since `pmm-server` and `coroot-server` always get `docker-image`, their options are never validated either.
- A keyword with `docker-image` that `CreateContainer` does not know (for example `pxc:8.0,docker-image`) falls through the if/else chain with no `else` (`ud/container.go:14-81`): **no container, no error, exit 0**. BRIEF 4c says such combinations "fail today"; they do not, they silently do nothing.

### 1.6 `--keep`

A docker-image node whose main container exists is reused (started if stopped) and nothing else runs for it (`anydbver.go:1264-1281`). `SetupContainer` still runs for it later (rs.initiate / createCluster again, which fail and are ignored or fatal depending on keyword). `createK3dCluster` has no `--keep` guard: an existing cluster makes `k3d cluster create` fail and the deploy exits 1 (`anydbver.go:1766-1769`).

### 1.7 Global flags on docker-image nodes

- `--cpus` is copied to `cpus=` when the keyword has none (`anydbver.go:1290-1293`), then `--cpus=` by `AppendCPUParams`. `cpuset=` adds `--cpuset-cpus=` (`pkg/common/profile.go:425-433`).
- `-m/--memory` is **not** applied to docker-image nodes (the docker-image `ContainerConfig` has no Memory, `anydbver.go:2381-2387`, and `deployHost` does not pass it). Only a per-keyword `memory=` is used, and only by some keywords (table below).

## 2. docker-image provider, per keyword

Common facts:

- Container name `MakeContainerHostName(ns, node)` = `<ns>-<user>-<node>` with dots replaced by dashes (`pkg/common/profile.go:349-357`). Network `<ns>-<user>-anydbver`.
- Default password `verysecretpassword1^` (`pkg/common/profile.go:23`). MinIO keys `UIdgE4sXPBTcBB4eEawU` / `7UdlDzBF769dbIOMVILV`, bucket `backup` (`profile.go:24-26`).
- `expose=<spec>` becomes `-p <spec>` (`profile.go:435-440`). Bare `expose` gives `-p ""`, which docker rejects (exit 1).
- `GetToolsDirectory` (`profile.go:278-307`): if `./tools/setup_postgresql_replication_docker.sh` does not exist in the current directory, it runs the Ansible image (`docker run --rm --name <ns>-<user>-toolscopy ... cp -r /vagrant/tools/* /newtools/`) to copy tools into `$XDG_CACHE_HOME/anydbver/tools`, **on every call** (once per MySQL, PG, Mongo, Valkey, ClickHouse node).
- `RunFatal` (`pkg/runtools/runner.go:70-111`): a failing command calls `logger.Fatalf`, so the process exits **1**, not 4. A command running longer than 300 s is killed and only logged ("Command timed out"), not fatal. `ExecCommandInContainer` (`runner.go:256-262`) uses `RunPipe`; its error is discarded by the MongoDB callers, so MongoDB setup failures never stop the deploy.
- No image is pre-pulled. `docker run` pulls on demand, one node at a time. Only `pmm-server` with a floating tag uses `--pull=always`.

### 2.1 Images, default tags and run flags

| Keyword | Default image (`ud/container.go`) | Tag | `--hostname` | Volumes secret/nfs/tools | `--platform` | `--cgroupns=host` | `--tmpfs /tmp` | `--restart=always` | `memory=` |
|---|---|---|---|---|---|---|---|---|---|
| mysql | `container-registry.oracle.com/mysql/community-server` (34-38) | DSL version or `latest` | short `nodeN` | yes | yes | yes | yes | yes | only as GR buffer pool |
| percona-server | `percona/percona-server` (39-43) | same | short | yes | yes | yes | yes | yes | GR buffer pool |
| mariadb | `mariadb` (44-48) | same | short | yes | yes | yes | yes | yes | GR buffer pool |
| postgresql | `postgres` (14-18) | same | short | yes | yes | yes | yes | no | ignored |
| percona-postgresql | `percona/percona-distribution-postgresql` (19-23) | same | short | yes | yes | yes | yes | no | ignored |
| percona-server-mongodb | `percona/percona-server-mongodb` (49-53) | same | **full container name** | yes | yes | no | no | yes | ignored |
| mongodb | `mongo` (54-58) | same | full | yes | yes | no | no | yes | ignored |
| valkey | `valkey/valkey` (59-63) | same | short | yes | yes | no | yes | no | `--memory=` |
| clickhouse | `clickhouse/clickhouse-server` (64-68) | same (`latest` fallback is dead code, the parser always sets a version) | short | yes | yes | no | yes | no | `--memory=` |
| minio | `pgsty/minio` (69-75, minio/minio is gone, confirmed: Docker Hub returns no repository) | same | full | no | no | no | no | no | `--memory=` |
| pmm-server | `percona/pmm-server` (24-28) | same | full | no | no | no | no | no | `--memory=` |
| pmm-client | `percona/pmm-client` (29-33) | same | full | no | no | no | no | no | `--memory=` |
| coroot-server | `ghcr.io/coroot/coroot` (76-80) | same | full | no | no | no | no | no | `--memory=` |

Hostname inconsistency matters for the contract: `hostname` inside MySQL/PG/Valkey/ClickHouse containers is `node1`, inside Mongo/PMM/MinIO/Coroot it is `<ns>-<user>-node1`. Other containers can resolve only the container name (Docker DNS does not publish `--hostname`, see the comment at `ud/clickhouse.go:56-57`).

### 2.2 MySQL family (`ud/mysql.go`)

- Env: `MYSQL_ROOT_PASSWORD=verysecretpassword1^`, `MYSQL_ROOT_HOST=%` (`ud/mysql.go:33-34`).
- `entrypoint=<host file>`: adds `--entrypoint=/bin/sh` and `-c <file content>` after the image (`ud/mysql.go:38-48`). `args=...` is tokenised by the regex `'.+'|".+"|\S+` and appended (`ud/mysql.go:50-54`).
- `group-replication` appends mysqld flags (`ud/mysql.go:55-87`): `--server-id=51+N` where N is parsed from `nodeN`, `--innodb-buffer-pool-size=<memory= or 512M>`, `--report-host=<nodeN>`, `--log-bin=mysqld-bin`, `--binlog-checksum=NONE`, `--enforce-gtid-consistency=ON`, `--gtid-mode=ON`, and `--loose-` variants of `log-slave-updates`, `log-replica-updates=ON`, `transaction_write_set_extraction=XXHASH64`, `master_info_repository=TABLE`, `relay_log_info_repository=TABLE`, `binlog_transaction_dependency_tracking=WRITESET`, `slave_parallel_type=LOGICAL_CLOCK`, `slave_preserve_commit_order=ON`, `mysql_native_password=ON`.
- `SetupMysqlContainer` (`ud/mysql.go:95-134`), only for `percona-server` and `mysql` (`ud/container.go:88-90`), only with `group-replication`:
  - No `master=`: `docker exec <node> bash -c "until mysqlsh --js --user=root --password=$MYSQL_ROOT_PASSWORD -e \"dba.createCluster('<cluster-name or cluster1>', {})\" ; do sleep 1; done"`. Unbounded loop, cut by the 300 s non-fatal timeout.
  - `master=nodeM`: in the master container, `mysqlsh ... -e "var c=dba.getCluster();c.addInstance('root:<urlencoded pw>@<container>:3306', {recoveryMethod: 'clone', label: '<container>'})"` then loop until `performance_schema.replication_group_members` shows `member_host='<nodeN>'` ONLINE. Output matching `is shutting down` is ignored (clone restarts the joiner, `--restart=always` brings it back).
- **`master=` without `group-replication` does nothing.** There is no async replication for docker-image MySQL, contrary to BRIEF 4c.
- `mariadb` gets the GR flags but no setup; `--gtid-mode` is not a MariaDB option, so `mariadb,docker-image,group-replication` most likely fails to start. To verify.
- Bug: `server-id=` is read only as a presence test (`ud/mysql.go:57-61`); the value is never used, and with it set every node gets 51.
- Risk to verify: `--report-host=nodeN` is a name other containers cannot resolve; MySQL Shell uses `report_host` for the GR local address, so joins may fail. No built-in test covers docker-image group replication.

### 2.3 PostgreSQL family (`ud/postgresql.go`)

- Env `POSTGRES_PASSWORD=verysecretpassword1^` (`:13`). Always `--entrypoint=/bin/sh -c <script content>` (`:15-31`).
- Primary: script `tools/setup_pg_hba.sh`: defaults `PGDATA=/data/db` if unset, appends to `/docker-entrypoint-initdb.d/00-init.sh` a line adding `host replication postgres all scram-sha-256` to `pg_hba.conf`, then runs `/entrypoint.sh postgres` (Percona image) or `docker-entrypoint.sh postgres`.
- `master=nodeM`: env `POSTGRES_PRIMARY_HOST=<master container>` and script `tools/setup_postgresql_replication_docker.sh`: loops `psql -c 'SELECT 1'` against the primary (no timeout), creates physical slot `slot_<hostname>` (hostname is the short `nodeN`, so `slot_node1`), wipes `$PGDATA`, `pg_basebackup -S slot -D $PGDATA -Fp -P -Xs -Rv` (no `-S` on 9.x, which writes `primary_slot_name` to `recovery.conf`), runs a `CHECKPOINT` on the primary in parallel, chowns, then starts the entrypoint. Replication user is `postgres`.
- No `SetupContainer` step, no wait for readiness, no `--restart`.
- `master=default` is not mapped to `node0` here (the OS path maps it at `anydbver.go:1408-1414`); the docker-image path would look for container `<prefix>-default`.

### 2.4 MongoDB family (`ud/percona-server-mongodb.go`)

- Env `MONGO_INITDB_ROOT_USERNAME=admin`, `MONGO_INITDB_ROOT_PASSWORD=verysecretpassword1^` (`:87-88`).
- `replica-set=rs` (`SetupMongoKeyFiles`, `:38-65`): `cluster=` defaults to `cluster1`. If `secret/<cluster>-keyfile` is missing on the host, writes 756 random bytes base64-encoded (`:14-36`). Then **starts the Ansible image** to run `cp secret/<cluster>-keyfile secret/<rs>-keyfile; cp ... secret/<rs>-keyfile-docker; chown <1001|999> ...; chmod 0600 ...` (uid 999 when the image name does not contain `percona`). Extra mongod args: `--replSet <rs> --keyFile /vagrant/secret/<rs>-keyfile-docker --bind_ip localhost,<container name>`.
- `SetupPerconaServerMongoDBContainer` (`:104-132`), in node order after all containers exist:
  - No `master=`: in the node, `until mongosh <uri> --eval 'print(...)'; do sleep 2; done; mongosh '<uri>' --eval 'rs.initiate({_id:"<rs>", configsvr:false, members:[{_id:0, host:"<container>:27017"}]})'`.
  - `master=nodeM`: in the master container, wait until the new member answers, then `rs.add({host:"<container>"})` against the master.
- Errors are ignored (`ExecCommandInContainer` result discarded). There is no wait for the master to become PRIMARY after `rs.initiate`, so an immediate `rs.add` can fail and leave a member out. Images without `mongosh` (PSMDB and mongo before 5.0/6.0) never form the set and the deploy still succeeds.
- No sharding (`mongos-cfg`/`mongos-shard` cannot carry `docker-image`), no PBM.

### 2.5 Valkey (`ud/valkey.go`)

- `--entrypoint=/bin/sh -c` script that writes `/data/valkey.conf` once (`requirepass <pw>`, `masterauth <pw>`, `replicaof <master container> 6379` for `master=`, and with `cluster` `cluster-enabled yes`, `cluster-config-file nodes.conf`, `cluster-node-timeout 5000`), optionally starts `valkey-sentinel` (port 26379, `sentinel monitor mymaster <master container> 6379 2`, `auth-pass`, `auth-user default`, `down-after-milliseconds 10000`, `resolve-hostnames yes`) in the background, then `exec valkey-server /data/valkey.conf` (`:39-78`).
- Options: `password=` (default the anydbver password), `master=`, `cluster`, `sentinel`, `memory=`.
- Bug: `cluster` only enables cluster mode. Nothing runs `valkey-cli --cluster create`, so no slots are assigned and the cluster answers `CLUSTERDOWN`.

### 2.6 ClickHouse (`ud/clickhouse.go`)

- Topology: every docker-image ClickHouse node is recorded first (`anydbver.go:2399-2418`, `shard=` parsed, invalid or <1 becomes 1). Members share a Keeper root (`master=` or itself). Keepers: the root, plus the next two members when there are three or more (`ud/clickhouse.go:99-116`).
- Generated `/etc/clickhouse-server/config.d/anydbver.xml`: `interserver_http_host` = container name, macros `cluster`/`shard`/`replica` (replica = `nodeN`), `keeper_server` (tcp 9181, raft 9234, `server_id` by keeper order, storage under `/var/lib/clickhouse/coordination`) on keeper nodes, `zookeeper` list of all keepers on 9181, `remote_servers.<cluster>` with one `<shard>` per shard number, `internal_replication` true, replicas on port 9000 with user/password. `/root/.clickhouse-client/config.xml` with user/password (`:159-191`).
- Env `CLICKHOUSE_USER` (`user=` or `default`), `CLICKHOUSE_PASSWORD`, `CLICKHOUSE_DEFAULT_ACCESS_MANAGEMENT=1`; `--ulimit nofile=262144:262144`; `--entrypoint=/bin/sh -c '<write files>; exec /entrypoint.sh'` (`:193-206`).
- `WaitClickHouse` (`:220-235`): for every node in order, up to 60 tries of `docker exec <c> clickhouse-client -q 'select 1'`, 2 s apart; on failure only a warning. Not fatal.

### 2.7 MinIO (`ud/minio.go`)

- Options: `access-key=`, `secret-key=`, `bucket=`, `admin-port=<spec>` (raw `-p`), `certs=none`, `memory=`.
- Host directory `$XDG_CACHE_HOME/anydbver/<ns>-<user>-<node>-minio` created 0777 and mounted at `/mnt/data` (`:24-30`). The server runs `server /data --console-address :9090` (`:39`), so object data lives in the container layer, not in that directory; only the certificates persist on the host, across deploys and namespaces of the same name.
- TLS is on unless `certs=none` (`:42-48`). `MakeSelfSignedCerts` runs a **second container** `<ns>-<user>-<node>-create-certs` from `cfssl/cfssl` (no `--rm`, stays as an exited container on the network until destroy) that creates a CA and a server cert for `localhost`, `minio-*.example.net`, `172.17.0.1`, `nodeN`, `<container>` (CN = container), skipped when `/data/certs/private.key` already exists (`:64-134`). MinIO gets `--certs-dir /mnt/data/certs`.
- Bucket: `docker exec ... until mc --insecure alias set local <scheme>://127.0.0.1:9000 <ak> <sk>; do sleep 1; done; mc --insecure rb --force local/<bucket>; mc --insecure mb local/<bucket>` (`:55-60`).
- OS nodes reference it as `https://<ak>:<sk>@<container>:9000/<bucket>` regardless of `certs=none` (`anydbver.go:1388-1406`). With `certs=none` the OS-side URL is still https and backups fail.

### 2.8 PMM Server (`ud/pmm.go`)

- Port: 8443 inside, 443 when the tag starts with `1.` or `2.` (`:28-31`). `expose=` wins, else `port=P` gives `-p P:<inner>`, else `-p :<inner>` (random host port) (`:33-39`).
- Env `PMM_ADMIN_PASSWORD=<pw>`, `GF_SECURITY_DISABLE_BRUTE_FORCE_LOGIN_PROTECTION=true` (`:45-50`). Floating tag (not `^\d+\.\d+\.\d+`) adds `--pull=always` (`:54-56`, test `ud/pmm_tag_test.go`).
- Wait (`:71-81`): up to 60 x 3 s for `https://127.0.0.1:<port>/v1/server/readyz`, then up to 12 x (login check on `/graph/api/user` or `grafana-cli ... admin reset-admin-password`, 5 s). Failure: `PMM Server <container>: the admin login did not work within 5 minutes`, exit 1.
- Logs `PMM Server version: X` from `/v1/server/version` or `/v1/version` (`:128-140`).
- nginx workers: `sed worker_processes auto -> N` and `nginx -s reload`, N = ceil(cpus), else cpuset count, else 2 (`:87-114`).
- OS-side `pmm-client:...,server=nodeN[:port]` becomes `https://admin:<pw>@<ip><port>`, port from the URL or `:8443`/`:443` from `docker inspect` (`anydbver.go:1368-1386`, `117-137`).

### 2.9 PMM Client image (`ud/pmm-client.go`)

- With `server=nodeN`: resolves the node's IP and sets `PMM_AGENT_SERVER_ADDRESS=<ip>` (no port), `PMM_AGENT_SERVER_USERNAME=admin`, `PMM_AGENT_SERVER_PASSWORD=<pw>`, `PMM_AGENT_SERVER_INSECURE_TLS=1`, `PMM_AGENT_SETUP=1`, `PMM_AGENT_CONFIG_FILE=config/pmm-agent.yaml` (`:12-27`). `server=node0:8443` fails the IP lookup and passes `node0:8443` literally, which does not resolve.
- With `mysql=nodeM`: `until pmm-admin add mysql --query-source=perfschema --username=root --password=<pw> --host=<container>; do sleep 1; done` (`:38-46`). No PostgreSQL or MongoDB option. Error message string is a copy-paste ("Error changing password").
- Likely broken against PMM 3: the address has no port, so pmm-agent dials 443 while PMM 3 serves 8443. Test 33 (`perconalab/pmm-server:dev-latest`, now PMM 3) should show it. To verify.

### 2.10 Coroot (`ud/coroot.go`, `ud/coroot-client.go`)

- Server node = five containers: `<c>-clickhouse` (`clickhouse/clickhouse-server:24.3`, `CLICKHOUSE_SKIP_USER_SETUP=1`), `<c>-prometheus` (`prom/prometheus:v2.53.5`, remote-write receiver on), `<c>` (`ghcr.io/coroot/coroot:<tag>`, `-u root`, `AUTH_BOOTSTRAP_ADMIN_PASSWORD=admin`, `--data-dir=/data`, bootstrap Prometheus/ClickHouse, refresh 15s, port 8080 published as `expose=`, `port=P:8080` or random), `<c>-cluster-agent` (scrape and config-update 15s). Leftover sidecars are removed first (`ud/coroot.go:52-56`). UI login `admin`/`admin`.
- After the playbook, `SetupCoroot` (`ud/coroot-client.go:247-336`): writes a host machine-id through a privileged `alpine:3` container if missing (`ud/coroot.go:132-155`), starts or stop/starts `<c>-node-agent` (`--privileged --pid host --init`, cgroup and tracing mounts, `--container-allowlist=^/docker/<prefix>`), logs in to the API on the published port, finds the project, for each target waits up to 3 min for the app id `<project>:_:Unknown:<container>` (5 s polls), enables `pg_stat_statements` on Postgres OS nodes (skipped without systemd, so skipped for docker-image Postgres), POSTs the instrumentation, waits up to 3 min for "metrics collection completed" in the cluster-agent log, restarts the node-agent, prints `Coroot UI:`, credentials and per-database links.
- Targets (`anydbver.go:2469-2543`): type from the database keyword (`mongodb`/27017, `postgres`/5432, `mysql`/3306 incl. PXC and MariaDB, `redis`/6379 for valkey). Credentials: `ansible_arguments` defaults for `user`/`password`; for docker-image databases password = anydbver password and Mongo user `admin`; overridden by the database's then the client's `user=`/`password=`/`port=`.
- All failures are logged and skipped, never fatal.

## 3. kubectl provider and k3d

### 3.1 `createK3dCluster` (`anydbver.go:1681-1775`)

```
k3d cluster create <name> -i rancher/k3s:<version> --network <ns>-<user>-anydbver -a <agents>
  --k3s-arg --kubelet-arg=eviction-hard=imagefs.available<1%,nodefs.available<1%@server:*
  --k3s-arg --kubelet-arg=eviction-minimum-reclaim=imagefs.available=1%,nodefs.available=1%@server:*
  (same two for @agent:*)
  [--volume <storage-path>:/var/lib/rancher/k3s/storage@all]
  --volume /sys/kernel/debug:/sys/kernel/debug@all
  [--host-alias <host-alias with | replaced by ,>]
  [--k3s-arg --disable=traefik@server:0 [-p <ingress>:<ingress>@loadbalancer]]   # only when ingress-type is set and != traefik
  [--registry-config $XDG_CACHE_HOME/anydbver/registry-mirror.yaml]             # registry-cache=URL, mirror for docker.io
```

- Name: `K3dClusterName` = container-style name of the node, cut to 32 chars with a 6-hex sha256 suffix when longer (`pkg/common/profile.go:359-379`). One cluster per kubectl node; several nodes give several clusters on the same network (test 35).
- Version: the DSL version (`k3d:v1.25.16-k3s4`), `latest` when absent.
- Agents: `nodes=N` gives N-1 agents, default 2. Bug: `nodes=1` gives N-1 = 0, which fails the `> 0` test and keeps 2 agents, so a 3-node cluster.
- `cpus=` (or global `--cpus`): `docker update --cpus <n>` on every server and agent container (`anydbver.go:1780-1802`); non-positive value is fatal. Global `-m` is not applied.
- `registry-cache=` is also injected into every k3d keyword of `anydbver test --registry-cache` (`anydbver.go:307-313`). The mirror file is a single shared path, rewritten per cluster.
- k3d binary: `PATH`, else `./tools/k3d`, else `$XDG_CACHE_HOME/anydbver/k3d`, else installed with `curl .../k3d-io/k3d/main/install.sh | K3D_INSTALL_DIR=<cache> USE_SUDO=false bash` (`pkg/common/profile.go:196-235`, unpinned).
- Timeout 600 s, failure fatal with `Error creating k3d cluster <name>: <err>` (exit 1).
- k3d updates the user's `~/.kube/config` and switches context (k3d defaults); anydbver relies on that.

### 3.2 Operator keywords to script arguments

`deployHost` for a kubectl node (`anydbver.go:1301-1320`): every keyword is rendered through `k8s_arguments` (columns `cmd, subcmd, version_filter, arg_type, arg, arg_default, orderno, always_add`, 79 rows). Keywords whose rendering lacks `--version` (k3d, cert-manager, k8s-minio, k8s-pmm, k8s-pmm-ha) are concatenated into a base string, the script runs once with it ("infra run"), then once per operator keyword with `base + operator args`. Defaults from the table: PG operator 3.1.0 ns `pgo`, PXC 1.20.0 ns `pxc`, PSMDB 1.23.1 ns `psmdb` (replicas 3, shards 1), PS 1.2.0 ns `default`, CNPG 1.30.1 ns `cnpg` (replicas 3, storage 1Gi), Crunchy 6.0.2 ns `crunchy` (replicas 3, storage 1Gi), cert-manager 1.21.2, `k8s-minio` = `--minio latest,helm=minio --minio-certs self-signed`, `k8s-pmm` = `--pmm 2.42.0,helm=percona-helm-charts:1.3.14,certs=self-signed,namespace=monitoring`, `k8s-pmm-ha` 1.4.1 deps 1.0.0 ns `pmm` size small replicas 3 password `admin`; `k3d` `ingress` maps to `--ingress-port` (default 443) and `ingress-type` to `--ingress`. All operators get `--cluster-name cluster1`.

A node with only `k3d` renders `" "`, which is not empty, so the script container still starts and does nothing (`anydbver.go:1133-1135`).

Bug: `k8s-pmm-ha` puts `--pmm-ha` in the base string, and the script runs `deploy_pmm_ha` exclusively whenever `--pmm-ha` is set (`op.py:2767-2768`). Any operator on the same node is therefore never deployed; PMM HA is deployed twice instead.

### 3.3 `runOperatorTool` (`anydbver.go:1132-1262`)

- Runs `docker run -i --rm --name <ns>-<user>-ansible --network <net>` with the Ansible image `zelmar/rockylinux:8-anydbver-ansible-0.1.57[-arm64]` (`pkg/common/images.go:11,43`), mounts `secret`, `~/.kube`, `~/.config/gcloud`, `$XDG_CACHE_HOME/anydbver/data` and only `tools/run_k8s_operator.py` from a checkout (`:1150-1162`). Docker creates the host `~/.kube` and `~/.config/gcloud` as root-owned directories when they are missing.
- Shell (`:1179`): copy kubeconfig, rewrite `0.0.0.0:<port>` to `<server-0 IP>:6443`, `kubectl config use-context k3d-<cluster>`, download kubectl (`stable`) and yq (`latest`) **only if missing**. The Ansible image already contains kubectl, helm 3.15.3, yq and `/vagrant/tools/yq` (`images-build/ansible-anydbver/Dockerfile:4-17`), so in practice nothing is downloaded. The BRIEF statement that it downloads kubectl and yq every run does not hold for the published image; it holds only for a custom image without them.
- Timeout 1800 s (`COMMAND_TIMEOUT*6`). On failure it prints `Ansible failed with errors: `, then only lines matching `^fatal:` (the script never prints those; the full output was already streamed by `RunPipe`), and exits 4 (`:1183-1193`). A timeout kills only the `docker run` client; the container may keep running and block the fixed name `<ns>-<user>-ansible` for the next run.
- PMM HA post-step (`:1195-1260`): host `kubectl wait --for=condition=Available --timeout=180s deployment/pmm-ha-haproxy`, then a detached (`Setsid`) host `kubectl port-forward -n <ns> svc/pmm-ha-haproxy 8443:443 --address 0.0.0.0 --context k3d-<cluster>`, log at `$XDG_CACHE_HOME/anydbver/pmm-ha-port-forward.log`, and a printed banner (UI URL, user `admin`, password, PID, manual command). Needs kubectl on the host.

### 3.4 `run_k8s_operator.py` summary

Full notes are in `06b-k8s-operator-notes.md` (scratch). The points that matter for the contract and for speed:

- Sources: operators are git clones of `github.com/percona/<operator>`, `cloudnative-pg/cloudnative-pg`, `CrunchyData/postgres-operator` into `$XDG_CACHE_HOME/anydbver/data/k8s/<operator>` (`op.py:180-231`). Branch from version: `latest` is `main`, `1.20.0` is `v1.20.0` (`op.py:156-161`). First run is a shallow clone; every later run does 19 `git fetch --depth=N`, `--unshallow`, `fetch --tags --force --all`, `reset --hard`, `checkout` under an exclusive file lock, then copies the tree to a per-run work dir (`op.py:213-257`). This is the largest fixed cost of a k8s deploy.
- Apply: `kubectl apply --server-side=true --force-conflicts -n <ns> -f deploy/bundle.yaml`, CR edited with yq then `kubectl apply -n <ns> -f deploy/cr.yaml` (`op.py:783-794`, `653-676`). CNPG uses `releases/cnpg-<ver>.yaml` and the sample cluster; Crunchy uses `kubectl kustomize config/default` and `examples/postgrescluster` with image tags checked against the Crunchy registry (`op.py:260-429`).
- CR edits: PXC `db-version` (image plus matching xtrabackup tag from Docker Hub), `replicas` (pxc, haproxy, proxysql sizes, unsafe flags below 3), `proxysql`, `expose` (NodePort); PSMDB `db-version`, `memory`, `expose`, `replicas` only when `1`, `shards` only when `0`; PS operator `replicas` only; PG `db-version` (exact tag or major via `e2e-tests/release_versions` or Docker Hub), `replicas`, `expose` (LoadBalancer, pgBouncer NodePort), `standby` (`spec.standby.enabled=true`, `repoName=repo1`); CNPG `replicas`, `db-version`, `storage`, `memory`, superuser on; Crunchy `replicas`, `db-version`, `storage`, `memory`, `expose`.
- Helpers in the infra run: cert-manager from the GitHub release manifests (`--server-side`), webhook probe with a `curlimages/curl` pod up to 12 x 10 s (`op.py:853-888`); MinIO with Helm chart `minio-stable/minio 5.4.0`, image `pgsty/minio:RELEASE.2026-08-04T00-00-00Z`, root user `REPLACE-WITH-AWS-ACCESS-KEY`, bucket `operator-testing`, TLS via cert-manager self-signed cert, no readiness wait (`op.py:1226-1294`); PMM by Helm chart `percona/pmm` (`op.py:1036-1161`); PMM HA by `pmm-ha-dependencies` and `pmm-ha` charts with waits up to about 25 and 30 min (`op.py:2592-2674`); ingress nginx, nginxinc or istio by Helm.
- Wiring when the operator run sees `--minio`/`--pmm`: PXC and PSMDB backup storage `minio` at `minio-service.default.svc.cluster.local` (https/443 when `--minio-certs` is non-empty), PSMDB PITR on; PG pgBackRest repo1 on MinIO always https/443; Crunchy only with TLS; PMM `spec.pmm` with fixed users secrets for PXC and PSMDB; PG 2.2+ creates a Grafana API key with an unbounded busy loop, which cannot work on PMM 3 (`op.py:1327-1364`).
- Waits: pod readiness loops run up to about 11 to 13 min each, job waits have no `--timeout` (up to about 2.5 h), `wait_for_cr_ready` only warns on timeout. All are cut by the Go 1800 s timeout.
- Failure: Python traceback, exit 1, which Go turns into exit 4.
- Notable bugs: `distutils` import breaks on Python 3.12+; `StrictVersion` crashes on non-numeric operator versions other than `main`; `--helm` runs never install PMM or MinIO; PG SQL loading uses 1.x labels and silently does nothing on 2.x/3.x; `--smart-update` is inverted; PSMDB replicas other than 1 are ignored.

### 3.5 Everest (`anydbver.go:1804-1917`, command at `3106-3122`)

`anydbver everest [--nodes 3] [--version latest]`:

1. Checks `docker` (and `docker info`), host `kubectl`, and k3d; missing tools: `Missing required tools: ... Please install them before deploying Everest.` (fatal, exit 1).
2. `deleteNamespace` of the current namespace (destroys whatever is deployed there).
3. `createK3dCluster(ns, "cluster1", {version: latest, nodes: N})`, so cluster `<ns>-<user>-cluster1`, image `rancher/k3s:latest`.
4. `k3d kubeconfig get <cluster>` (printed), `k3d kubeconfig write <cluster> --output ~/.kube/config`.
5. `docker run --rm --network <net> -v ~/.kube/config:/root/.kube/config alpine/helm:latest upgrade --install everest-core everest --repo https://percona.github.io/percona-helm-charts/ --namespace everest-system --create-namespace --kubeconfig /root/.kube/config --kube-apiserver https://<server-0 IP>:6443 --wait --timeout 10m [--version V]`, 600 s timeout, error not checked.
6. Host `kubectl port-forward svc/everest 8080:8080 -n everest-system --address 0.0.0.0 --kubeconfig ~/.kube/config` started without `Setsid` (unlike PMM HA), so it can die with the terminal.
7. Prints the banner: `Everest UI: http://localhost:8080`, `Username:   admin`, the `kubectl get secret everest-accounts ...` password command, PID and restart command.

## 4. chaos (`cmd/anydbver/chaos.go`, `chaos_web.go`)

`chaos` is a hidden command (`Hidden: true`, `anydbver.go:3124-3128`), "Inject network faults into deployed containers (experimental)". Only provider `docker`; anything else errors `chaos currently supports only the docker provider (got %q)`. Errors go through `logger.Fatalf("chaos: %v")`, exit 1.

| Subcommand | Args and flags | Action |
|---|---|---|
| `link A B [k=v ...]` | `--ttl` (default 3600) | Symmetric netem on A to B. Params: `delay`/`latency`, `jitter`, `loss`, `corr`/`losscorr`/`burst`, `corrupt`, `duplicate`/`dup`, `reorder`, `rate`/`bw`/`bandwidth`. Values or `lo-hi` ranges; bare numbers get `ms` for times. Default when none: delay 100ms jitter 20ms (`chaos.go:798-801`). |
| `partition A B` | `--ttl` | Same with `loss=100%`. |
| `measure A B` | | `ping -c 5 -W 1 -w 8` inside A; if `ping` is missing, `docker run --rm --net=container:A --cap-add=NET_RAW <ANYDBVER_PING_IMAGE or busybox> ping -c 5 -w 8`. Prints `RTT %.1fms (one-way ~%.1fms)[, N% loss]` or `unreachable (100% packet loss)`. First reply dropped from the average when there are 3 or more. |
| `pause`, `unpause`, `kill`, `start` | node | `docker <action> <container>`; kill/start drop the node's helper. (`stop` is accepted by the code, reachable only via the UI API.) |
| `ui` | `--port 8080`, `--ttl 3600`, `--flux 0` | HTTP server on `127.0.0.1:<port>`, embedded `chaos_ui.html`, opens the browser (`wslview`/`explorer.exe` on WSL, then `xdg-open`, `open`). API: `/api/topology`, `/api/link`, `/api/links`, `/api/node`, `/api/measure`, `/api/clear`, `/api/flux`, `/api/flap` (down 5 s / up 10 s defaults), `/api/monkey` (pause or kill a random running node every 15 s, recover after half the interval, never the last node). Inactivity dead-man timer; Ctrl-C clears everything. |
| `clear` | | `tc qdisc del dev eth0 root` on every running or paused node, removes helpers and the state file. |
| `status` | | Per node `%-12s ip=%-15s state=%-8s [ACTIVE|no shaping|unreachable]` plus `qdisc:` and `filter:` lines. |

Mechanism: one long-lived helper container per node, `chaos-helper-<container>`, `docker run -d --net=container:<node> --cap-add=NET_ADMIN --entrypoint sh <ANYDBVER_TC_IMAGE or gaiadocker/iproute2> -c 'while :; do sleep 3600; done'` (`chaos.go:440-450`). Shaping rebuilds eth0 from scratch: `prio` root with one band per peer plus a default band (all priomap entries to the default), one `netem` per peer band, `u32` filters on peer IP as `dst` and `src` (`chaos.go:597-640`), up to 15 peers. Desired links persist in `$XDG_CACHE_HOME/anydbver/<ns>-<user>-chaos_links.json`; every CLI change reconciles all nodes in parallel. TTL: a detached `sh -c 'sleep TTL; docker run --rm ... tc qdisc del ...; docker rm -f chaos-helper-...; rm -f <state>'` per command (`chaos.go:765-790`). Nodes are every container on the namespace network, so coroot sidecars, the MinIO cfssl container and k3d node containers appear as chaos nodes too. `destroy` unpauses containers, removes helpers and deletes the state file (`anydbver.go:487-508`).

Surprises: each `chaos link` arms a new dead-man without cancelling earlier ones, so the first TTL to expire clears links added later; the helper filter `name=chaos-helper-` is global, not per namespace; the UI default port 8080 collides with the Everest port-forward.

## 5. Where the time goes

docker-image deploys:

1. Everything is sequential: one node after another, `docker run` pulls on demand, no parallel pull.
2. Extra containers of the 1 GB+ Ansible image: tools copy per node when not run from a checkout (`profile.go:278-296`), MongoDB keyfile copy per replica-set node (`ud/percona-server-mongodb.go:61`), SSH keygen once. Each costs a container start (1 to 2 s, more on Docker Desktop) and the first one pulls the image even for a pure docker-image deploy.
3. MinIO TLS: a `cfssl/cfssl` container per MinIO node.
4. PMM: readyz polling every 3 s (typically 30 to 90 s), then the login loop.
5. ClickHouse: up to 2 min per node in `WaitClickHouse`, sequential.
6. Coroot: up to 3 min per target plus up to 3 min scrape wait plus two node-agent restarts.
7. The Ansible playbook step is skipped when there are no OS nodes, but `startCacheImageBuilds` and the DNF seed still run.

k3d and operators:

1. Clusters are created one at a time during parsing (each `k3d cluster create` with 3 nodes is typically 20 to 60 s) and before anything else can start.
2. One Ansible-image container per infra run and per operator, sequential.
3. Git: 21 network round trips per cached operator checkout, then a full tree copy.
4. Helm `repo update` for each helper every run; cert-manager webhook probe pods; per-field yq processes; kubectl process per poll.
5. Long waits with no early failure (pod waits about 12 min each, `wait_for_cr_ready` up to 20 min that only warns).

## 6. Bugs, dead code and surprises (this area)

1. `docker-image` on an unsupported keyword silently creates nothing and exits 0 (`ud/container.go:14-81`).
2. `docker-image=registry:5000/img:tag` is split at the registry port colon (`ud/container.go:9-13`).
3. No async replication for docker-image MySQL; `master=` only works with `group-replication` (`ud/mysql.go:101-133`).
4. `server-id=` value ignored (`ud/mysql.go:57-61`).
5. MariaDB with `group-replication` gets MySQL-only flags and no setup.
6. MongoDB replica-set errors ignored; no wait for PRIMARY before `rs.add`; `mongosh` assumed.
7. Valkey `cluster` never creates the cluster.
8. MinIO data not persisted (mount at `/mnt/data`, data in `/data`); cfssl container left behind; OS-side URL always https even with `certs=none`.
9. pmm-client image: no port in `PMM_AGENT_SERVER_ADDRESS` (PMM 3), `server=nodeN:port` unsupported, only MySQL can be added.
10. Exit 5 checked after destroy and partial creation, not during validation.
11. docker-image failures exit 1, not 4; MongoDB/ClickHouse/Coroot failures do not fail at all.
12. `master=default` not mapped to node0 for docker-image keywords.
13. k3d `nodes=1` gives three nodes; `--keep` with an existing cluster is fatal.
14. `k8s-pmm-ha` plus an operator on the same node never deploys the operator.
15. Operator failure output filter looks for `^fatal:` lines that the script never prints.
16. Everest port-forward not detached; Everest destroys the namespace first; helm error ignored.
17. Chaos dead-man timers stack; chaos lists sidecars and k3d containers as nodes.
18. Dead code: `ClickHouse` and Coroot `version == ""` fallbacks; `SetupMongoKeyFiles` `prefix` variable (`ud/percona-server-mongodb.go:69-73`) unused; script args `--operator-options`, `--helm-chart-version`, `--js`.

## Contract items

1. A keyword with `docker-image` (bare or `=image[:tag]`), or `pmm-server`/`coroot-server` without it, runs the docker-image provider for its node; the tag is the `=image:tag` suffix, else the DSL version, else `latest` (`anydbver.go:996-1031`, `ud/container.go:9-13`).
2. Default images per keyword exactly as in `ud/container.go:14-81` (table 2.1), including `pgsty/minio` and `container-registry.oracle.com/mysql/community-server`.
3. `docker run` flags per keyword as in table 2.1: name `<ns>-<user>-<node>`, network `<ns>-<user>-anydbver`, hostname short or full per keyword, the three volume mounts, `--platform linux/<arch>`, `--cgroupns=host`, `--tmpfs /tmp`, `--restart=always` where listed, `--cpus`/`--cpuset-cpus` from `cpus=`/`cpuset=` or global `--cpus`, `-p <expose>` (`ud/*.go`, `pkg/common/profile.go:425-440`).
4. Global `-m` is not applied to docker-image nodes; `memory=` is applied only where table 2.1 says so (`anydbver.go:2381-2387`).
5. Credentials: MySQL root / `verysecretpassword1^` with `MYSQL_ROOT_HOST=%`; Postgres `postgres` / same; Mongo `admin` / same; Valkey `requirepass` same (or `password=`); ClickHouse `default` (or `user=`) / same; MinIO fixed keys and bucket `backup`; PMM `admin` / same; Coroot `admin`/`admin` (`profile.go:23-26`, `ud/*.go`).
6. Option behaviour per keyword as in sections 2.2 to 2.10 (`group-replication`, `master=`, `cluster-name=`, `replica-set=`, `cluster=`, `shard=`, `user=`, `password=`, `sentinel`, `access-key=`, `secret-key=`, `bucket=`, `admin-port=`, `certs=none`, `port=`, `server=`, `mysql=`, `entrypoint=`, `args=`).
7. Order: k3d clusters during parsing; OS containers; docker-image containers and operators in node order; `WaitClickHouse`; `SetupContainer` in node order; playbook; Coroot (`anydbver.go:2295-2445`).
8. Mixed docker-image and other keywords on one node exits 5 with the exact message, after destroy (`anydbver.go:1283-1299`).
9. docker-image keywords skip version and option validation (`anydbver.go:2005-2009`, `2211-2215`).
10. PMM server: port 443 for tags `1.*`/`2.*` else 8443, `port=` mapping, random host port by default, `--pull=always` for floating tags, the two env vars, readiness and login loop with the fatal message, version log line, nginx worker limit (`ud/pmm.go`).
11. MinIO: self-signed TLS by default via `cfssl/cfssl` helper container named `<prefix>-<node>-create-certs`, host cert dir under the cache, bucket recreated with `mc` (`ud/minio.go`).
12. ClickHouse config files, Keeper selection and wait exactly as `ud/clickhouse.go`.
13. Coroot five containers, names `<c>-clickhouse`, `<c>-prometheus`, `<c>-cluster-agent`, `<c>-node-agent`, pinned sidecar images, post-deploy registration and printed output (`ud/coroot.go`, `ud/coroot-client.go`, `anydbver.go:2469-2543`).
14. k3d create command line, naming with the 32-char hash rule, agents rule, `cpus=` via `docker update`, `registry-cache=` mirror file, 600 s timeout (`anydbver.go:1681-1802`, `pkg/common/profile.go:359-379`).
15. Operator invocation: infra run with all non-operator keywords, then one run per operator with the infra args plus its own, inside the Ansible image with the listed mounts, 1800 s timeout, exit 4 on failure (`anydbver.go:1132-1193`, `1301-1320`).
16. `k8s_arguments` rows and defaults reproduced exactly (79 rows) and `run_k8s_operator.py` behaviour unchanged (sources, CR edits, waits, MinIO and PMM wiring).
17. PMM HA host port-forward and banner (`anydbver.go:1195-1260`); Everest flow, flags `--nodes 3`, `--version latest`, and banner (`anydbver.go:1804-1917`, `3106-3122`).
18. `chaos` hidden, its subcommands, flags, defaults, parameter aliases, messages, helper container naming, `ANYDBVER_TC_IMAGE` / `ANYDBVER_PING_IMAGE` defaults (`gaiadocker/iproute2`, `busybox`), state file path, dead-man behaviour, UI API and bind address (`chaos.go`, `chaos_web.go`, `anydbver.go:3124-3220`).
19. `destroy` removes every container on the namespace network (sidecars, helpers, cfssl, k3d via `k3d cluster delete`), unpauses chaos-paused containers, removes chaos helpers and state (`anydbver.go:447-509`).

## Fast-mode coverage

Tag lists from Docker Hub on 2026-12-18. "DSL to tag" says how a version-DB version maps to an image tag. "Works today" is the existing docker-image provider.

| Keyword | Image | Tag scheme seen | DSL to tag | Options and 4b integrations possible from images | Gaps |
|---|---|---|---|---|---|
| percona-server | `percona/percona-server` | `8.4`, `8.4.13`, `8.4.13-13`, `8.4.13-13.1`, `-amd64`/`-arm64` | exact: `8.4.13-13.1` exists as is; prefix: newest matching | Works today: GR. Add: async `master=` (CHANGE REPLICATION SOURCE over GTID), `sysbench`, PMM client, Coroot | `mysqlsh` presence per tag to verify; GR `report-host` resolution |
| mysql | `container-registry.oracle.com/mysql/community-server` (default), `mysql` on Docker Hub | `9.7.4`, `8.4.13`, `8.4.13.1`, `lts`, `innovation` | strip `-1` package release (`8.4.13-1` to `8.4.13`) | same as percona-server | Oracle registry tags not listed via Docker Hub API |
| mariadb | `mariadb` | `12.3.4`, `11.8.10`, `11.8` | strip `-1` | async `master=` with MariaDB GTID, galera from the same image (`--wsrep-*`) | `group-replication` makes no sense for MariaDB |
| percona-xtradb-cluster | `percona/percona-xtradb-cluster` | `8.4.13-13.1`, `8.4.13`, `8.4`, `9.7.4-4.1` | exact match with DSL | 3-node galera via the image entrypoint (`CLUSTER_NAME`, `CLUSTER_JOIN`); proxysql, haproxy-galera, PMM, Coroot | 8.0+ requires the same SSL certs on every node: generate once and mount; today `pxc,docker-image` silently creates nothing |
| percona-xtrabackup | `percona/percona-xtrabackup` | `8.4.0-8.1`, `8.4`, `9.7.2-3.1` (no 8.0 in the newest 100) | exact | backup of a MySQL node with `--volumes-from` | it is a tool, not a service; needs the DB datadir volume and same major |
| percona-proxysql | `percona/proxysql2`, `proxysql/proxysql` | `2.7.3`, `2.7.3-1.6` | DSL `2.7.3-1.2` has no exact tag: strip to `2.7.3` | async, galera, GR hostgroups via admin SQL (same as OS scripts) | package release suffix not published |
| percona-orchestrator | `percona/percona-orchestrator` | `3.2.6-26.1`, `3.2.6-22` | exact or strip | discovery of image MySQL nodes | config file to generate |
| mysql-router | `percona/percona-mysql-router`, Oracle `community-router` | `8.4.13-13.1`, `9.7.4` | same as the server version | bootstrap against GR primary | `mysql/mysql-router` on Docker Hub stops at 8.0.32 |
| sysbench | `perconalab/sysbench` | `1.1`, `1.0.11`, `latest` | DSL `1.0.20-7` has no tag | run against MySQL or router | versions limited, exit 7 for most DSL versions |
| percona-haproxy, haproxy-galera, haproxy-pg, haproxy-patroni | `percona/haproxy`, `haproxy` | `2.8.33`, `3.4.9`, `3.2` | n/a (node-list keywords have no version) | TCP balancing | clustercheck (xinetd on PXC) and Patroni REST checks need the backend images to provide them |
| postgresql | `postgres` | `18.7`, `18`, `19.0`, `-alpine`, `-trixie` | strip pgdg suffix (`19.0-2.pgdg12+1` to `19.0`) | Works today: streaming `master=`. Add: pgbouncer, haproxy-pg, PMM, Coroot | `pg_stat_monitor` absent |
| percona-postgresql | `percona/percona-distribution-postgresql` | `17.12`, `17.12.1-4`, `17`, `-ubi8`/`-ubi10` | DSL `17.12.1-10.3` build number differs from image `17.12.1-4`: map by upstream `17.12` | same as postgresql, plus pg_stat_monitor | exact package build not selectable |
| pgbouncer | `percona/percona-pgbouncer`, `edoburu/pgbouncer` | `1.26.1`, `1.26.1-5` | n/a (node list) | pooling to listed PG nodes | config generation |
| pgbackrest | `percona/percona-pgbackrest` | `2.60.1`, `2.60.1-5` | strip | S3 to MinIO image node | `archive_command` must run inside the PG container: the official `postgres` image lacks pgbackrest; needs a shared volume plus binary in the PG container |
| patroni (+ etcd) | no standalone image; Percona PG operator postgres images carry Patroni; etcd from `quay.io/coreos/etcd` (`bitnami/etcd` now empty on Docker Hub) | operator image tags | not 1:1 with DSL | HA cluster | gap: no maintained standalone image; standby wiring |
| repmgr, barman | none official (bitnami images moved to legacy) | | | | gap |
| percona-server-mongodb | `percona/percona-server-mongodb` | `8.0.40-17`, `8.0.40`, `8.0`, `-amd64`/`-arm64` | exact | Works today: replica set. Add: `mongos-cfg`/`mongos-shard` (`--configsvr`, `--shardsvr`, `mongos` from the same image), PBM, PMM, Coroot | needs `role=`-style options the docker-image path lacks |
| mongodb | `mongo` | `8.0.40`, `8.0`, `7.0.50` | strip `-1` | same | uid 999 keyfile already handled |
| percona-backup-mongodb | `percona/percona-backup-mongodb` | `2.17.1`, `2` | strip `-1` | `pbm-agent` sidecar per mongod (`--network container:` or URI), storage on MinIO image node | logical backups only unless it shares the dbpath volume; `pbm` CLI not inside the mongod container, so `exec nodeN pbm status` differs |
| percona-search-mongodb | `percona/percona-search-mongodb`, `mongodb/mongodb-community-search` | `1.79.1-4` | exact | mongot next to mongod | mongod search parameters to set |
| clickhouse | `clickhouse/clickhouse-server` | `26.8`, `26.8.69`, `26.8.69.10` | exact (DSL is `26.9.59.12` style) | Works today: replicas, shards, Keeper | none known |
| valkey | `valkey/valkey` | `9.1.5`, `9.1`, `unstable` | direct | Works today: replica, sentinel | `cluster` creation missing |
| minio | `pgsty/minio` | `RELEASE.2026-08-04T00-00-00Z`, `latest` | `latest` only in DSL | Works today | data not persisted |
| pmm-server | `percona/pmm-server` | `3.12.0`, `3.12`, `3` | direct | Works today | none |
| pmm-client | `percona/pmm-client` | `3.12.0`, `3.12`, `2.44` | strip `-1` (`3.12.0-1` to `3.12.0`) | `pmm-admin add mysql|postgresql|mongodb --host=<container>` for any image DB | port 8443 for PMM 3; only MySQL today |
| coroot-server / coroot-client | `ghcr.io/coroot/coroot` | | direct | Works today | none |
| ldap, ldap-master | `osixia/openldap` (last release 1.5.0, unmaintained) | `1.5.0` | n/a | LDAP auth needs plugin config in DB images | weak image choice |
| kerberos, nfs-server, nfs-client, mydb | none suitable | | | | gap: keep OS mode, exit 8 under `--fast` |

Version mapping rule that fits all rows: try the DSL version as an exact tag; then strip the package release after the last `-` (`8.4.13-1` to `8.4.13`), or the distro suffix (`19.0-2.pgdg12+1` to `19.0`); then fall back to the newest tag that starts with the DSL prefix. Docker Hub's API returns at most 100 tags per page, so resolution must page or query `tags/<name>` directly. Architecture-suffixed tags (`-amd64`, `-arm64`) must be ignored when the multi-arch tag exists.

## Open questions

1. BRIEF 4c says docker-image on an unsupported keyword "fails today". It exits 0 and creates nothing. Under `--fast`, exit 8 is specified; for plain `docker-image` on such a keyword, should dbLaunch keep the silent no-op (strict parity) or start creating the node (allowed as "additive")?
2. Bugs with visible effect (Valkey `cluster`, MySQL `server-id=`, `nodes=1`, `k8s-pmm-ha` plus operator, MinIO `certs=none` URL, pmm-client image port on PMM 3): reproduce them byte for byte, or fix them as allowed exceptions? Each needs a decision.
3. Exit codes: docker-image failures exit 1 and several setup failures are ignored (exit 0). Keep that, or use 4?
4. Fast mode skips option and version validation today (docker-image path). Should `--fast` validate options like OS mode, and validate versions against registry tags (exit 7)?
5. For multi-container fast-mode nodes (PBM sidecar, pgBackRest, PMM client next to a DB), what should `dblaunch exec nodeN` enter, and how should `list` show them? Coroot already sets the precedent of `<c>-<suffix>` sidecars.
6. Fast-mode MySQL async replication and PXC need new docker-image options (`master=` without `group-replication`, shared SSL certs). Confirm they are in scope for Phase 4b.
7. Keep `run_k8s_operator.py` as is (BRIEF 5.1) including its git fetch pattern, or allow a faster checkout that yields the same files? The files applied would be identical; only the time changes.
8. Should keywords with no usable image (kerberos, nfs, repmgr, barman, mydb, patroni) be rejected under `--fast` with exit 8, as BRIEF 4c says, or fall back to an OS node for just that node?
