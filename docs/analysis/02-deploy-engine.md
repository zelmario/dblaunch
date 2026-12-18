# 02. Deploy engine: containers, Ansible runner, inventory, caches, base images, and where the time goes

Scope: anydbver v0.1.58 (commit `4ed34c7`). Every `path:line` points into `../anydbver`. Paths under `cmd/anydbver/` are shortened to the file name when unambiguous (`anydbver.go:2295` means `cmd/anydbver/anydbver.go:2295`).

Evidence used besides the code:

- Live node containers on the maintainer's host, inspected read-only (`docker inspect`, `docker exec … cat|ls|rpm -qa`).
- Inventories in `~/.cache/anydbver/*-ansible_hosts_run` (written by the current binary).
- `~/.cache/anydbver/cache-build/build.log`: three background cache image builds from 2026-12-17, timestamped per task.
- Two older deploy logs on the host (a 3-node PSMDB 8.0 replica set from 2026-05 and a 3-node MongoDB sharded cluster from 2026-10, both from older binaries without the Squid and dnf seed caches).
- `CACHING.md`, which carries the maintainer's own measurements.
- `test-run.log` comes from a removed design (`docker build` of `Dockerfile.anydbver.cache`), see section 7. It is not evidence for the current engine.

Nothing was deployed for this analysis. Timings marked "estimate" are derived, not measured.

## 1. The deploy sequence

### 1.1 From `deploy` to `deployHosts`

| Step | What happens | Code |
|---|---|---|
| 0 | `PersistentPreRun`: provider defaults to `docker`; the version DB is opened (downloaded if missing) and compared with the binary version, printing an "update is available" or "anydbver X is available" line. | `anydbver.go:2839-2860` |
| 1 | `deploy help …` prints help and exits 0. | `anydbver.go:3024-3027` |
| 2 | Validation before anything is touched: keywords, options, versions. | `anydbver.go:3032-3034` |
| 3 | Release prefixes and unpinned versions are resolved per OS. | `anydbver.go:3035-3036` |
| 4 | Implicit destroy of the namespace (`deleteNamespace`) unless `--keep`. With `--keep` only the inventory file is deleted, so earlier nodes are not replayed. | `anydbver.go:3038-3045` |
| 5 | `deployHosts(inventoryPath, provider, namespace, args, verbose, memory, cpus, keep)`. | `anydbver.go:3046` |

The inventory path is `$XDG_CACHE_HOME/anydbver/<ns>-<user>-ansible_hosts_run` (`pkg/common/profile.go:237-239`), dots replaced by dashes (`profile.go:349-357`).

### 1.2 Implicit destroy (`deleteNamespace`)

`anydbver.go:447-511`, in this order:

1. Resolve the k3d binary (`GetK3dPath`, `profile.go:196-235`). If `k3d` is not on `PATH`, not at `tools/k3d` and not in the cache directory, it downloads the k3d installer with curl. This happens on every deploy of a host without k3d until the download succeeds.
2. For every k3d cluster found on the namespace network (containers named `k3d-<cluster>-server-0`, `anydbver.go:164-195`), `k3d cluster delete`.
3. Disconnect the Squid cache container from the network (`rpmcache.go:145-148`).
4. `docker ps -a --filter network=<net> --format {{.ID}}`.
5. If containers exist: lazy unmount of every NFS mount inside each container (`anydbver.go:413-428`), `docker unpause` each (`anydbver.go:437-445`), chaos helper cleanup, then one `docker rm -f -v <ids…>` (`anydbver.go:497-499`), then `removeStubbornContainers`: anything still on the network gets `docker stop -t 10` and another `rm -f -v` (`anydbver.go:526-549`).
6. `docker network rm <net>`, delete the inventory file and the chaos state file (`anydbver.go:503-508`).

The MinIO data directory `$XDG_CACHE_HOME/anydbver/<ns>-<user>-<node>-minio` (`pkg/unmodified_docker/minio.go:38`) is never removed by destroy. The maintainer's cache directory holds more than a dozen such directories for namespaces that no longer exist.

### 1.3 `deployHosts`: parsing the node list

`anydbver.go:2295-2347` walks the arguments once:

- `osvers` starts as `node0=el8` (`anydbver.go:2298`). Every argument starting with `node` opens a new node with OS `el8` (`anydbver.go:2306-2314`). If the very first argument is a node name it replaces `node0=el8`.
- `os:<x>` rewrites the last `=value` of `osvers` with a regex `=[^=]+$` (`anydbver.go:2297, 2322-2324`). The OS string is not validated: an unknown value silently gets the el8 image (`pkg/common/images.go:76-79`).
- `docker-image` on any keyword switches the node to provider `docker-image` and strips its `=os` (`anydbver.go:2325-2327`).
- `expose=` records a published port for the node (`anydbver.go:2328-2329`). It is in an `else if` chain, so `expose` on a keyword that also has `docker-image` is not recorded here (the docker-image provider handles its own `expose`, `profile.go:435-440`).
- `k3d` and any `*-operator` keyword switch the node to `kubectl` **and create the k3d cluster immediately, inside the parsing loop** (`anydbver.go:2330-2345`), before SSH keys, before the network and before any other container. `provider:kubectl` switches without creating a cluster (`anydbver.go:2335-2337`).

Then:

- `CreateSshKeysForContainers` (`anydbver.go:2348`, `profile.go:29-51`): if `<configdir>/secret/id_rsa.pub` does not exist, it runs `ssh-keygen -t rsa -f id_rsa -P ''` inside a throwaway container of the **Ansible image** (2.5 GB). The same key pair is used by every namespace and by every later deploy.
- One `ContainerConfig` per OS node (`anydbver.go:2351-2380`). `Privileged` is always true, because the `privileged` string is hardcoded to `""` (`anydbver.go:2296, 2350-2357`). The order comes from iterating a Go map (`ConvertStringToMap(osvers)`), so **container creation order is random**, as `test-run.log` shows (node1, node2, node3, node0).
- Docker-image nodes are appended only so the network gets created (`anydbver.go:2383-2387`).

### 1.4 Network and OS-node containers

`seedDnfMetadata` starts first (section 3.3), then `createNamespace` (`anydbver.go:2388-2389, 565-582`):

- `docker network create <ns>-<user>-anydbver`, default bridge driver, no subnet or options; "already exists" ignored (`anydbver.go:569-576`). Created once, when the first container of provider docker, docker-image or kubectl is met.
- For every non-docker-image node, `createContainer` **sequentially** (`anydbver.go:578-580`).

`createContainer` (`anydbver.go:589-656`):

With `--keep`, an existing container of the same name is started if stopped and reused, with "Starting existing container … (--keep)" or "Reusing running container … (--keep)" (`anydbver.go:600-613`).

Otherwise it prints (with `fmt`, no timestamp):

```text
Creating container with name node0, OS el8, privileged=true, provider=docker, namespace=mdiag-rs80...
```

and runs, in this exact argument order:

```text
docker run --name <ns>-<user>-<node> --platform linux/<GOARCH>
  -v <configdir>/secret:/vagrant/secret:Z
  -v <cachedir>/data/nfs:/nfs:Z
  -d --cgroupns=host --tmpfs /tmp
  --network <ns>-<user>-anydbver
  --tmpfs /run --tmpfs /run/lock
  -v /sys/fs/cgroup:/sys/fs/cgroup
  --hostname <node>
  [-v <cachedir>/data/dnf-seed:/var/cache/anydbver-dnf-seed:ro,z]     (el8/el9/el10, seed enabled)
  [--memory=<m>] [--cpus=<c>]                                          (global -m / --cpus)
  --privileged --cap-add NET_ADMIN --cap-add SYS_PTRACE --cap-add IPC_LOCK
  --cap-add DAC_OVERRIDE --cap-add AUDIT_WRITE --security-opt seccomp=unconfined
  [-p <expose>]
  <image>
```

Citations: flags `anydbver.go:617-628`, seed mount `dnfseed.go:328-333` via `anydbver.go:629`, memory and CPU `anydbver.go:630-635`, privileged block `anydbver.go:636-646`, port `anydbver.go:647-649`, image `anydbver.go:651` and `cacheimage.go:160-178`.

Observed on a live node (`devpxc-zelmar-node0`): binds `/sys/fs/cgroup`, dnf seed `ro,z`, `secret` `:Z`, `data/nfs` `:Z`; tmpfs `/run`, `/run/lock`, `/tmp`; `CgroupnsMode=host`; `SecurityOpt=["seccomp=unconfined","label=disable"]` (Docker adds `label=disable` for privileged); no memory or CPU limit; `Hostname=node0`; no published ports. **No labels are set by anydbver**, except that a node started from a cache image inherits `anydbver.cache=1` from `docker commit -c LABEL` (`cacheimage.go:297`). Docker Desktop adds `desktop.docker.io/wsl-distro`.

Failure handling: `RunFatal` (`pkg/runtools/runner.go:70-111`) calls `logger.Fatalf`, so a failed `docker run` exits with code 1. A `docker run` that takes more than 300 s (for example a slow first pull of a 400 MB node image) is killed, "Command timed out" is printed and the function **returns 1 without exiting** (`runner.go:95-99`). `createContainer` ignores the return value, so the deploy continues without that node.

Image per OS (`pkg/common/images.go:13-82`), `RELEASE_VERSION = "0.1.23"`, `-arm64` suffix on arm64:

| `os:` values | Image |
|---|---|
| `el7` | `zelmar/centos:7-sshd-systemd-0.1.23` |
| `el8` (default, and any unknown value) | `zelmar/rockylinux:8-sshd-systemd-0.1.23` |
| `el9` | `zelmar/rockylinux:9-sshd-systemd-0.1.23` |
| `el10` | `zelmar/rockylinux:10-sshd-systemd-0.1.23` |
| `focal`, `20.04`, `ubuntu-20.04`, `ubuntu20.04` | `zelmar/ubuntu:focal-sshd-systemd-0.1.23` |
| `jammy`, `22.04`, `ubuntu-22.04`, `ubuntu22.04` | `zelmar/ubuntu:jammy-sshd-systemd-0.1.23` |
| `noble`, `24.04`, `ubuntu-24.04`, `ubuntu24.04` | `zelmar/ubuntu:noble-sshd-systemd-0.1.23` |
| `bookworm`, `debian-12` | `zelmar/debian:bookworm-sshd-systemd-0.1.23` |
| `sles`, `sles15`, `sles-15`, `sles15.7`, `suse`, `suse15` | `zelmar/sles:15-sshd-systemd-0.1.23` |
| (Ansible runner) | `zelmar/rockylinux:8-anydbver-ansible-0.1.57` |

`USE_LOCAL_IMAGES` is a compile-time `false` (`images.go:6`), so the `-<user>` local tags are dead code. The OS image tag `0.1.23` is mutable in practice: on the maintainer's host the amd64 sles image and the arm64 Rocky 9 image carry `0.1.23` but were built in 2026-02 and 2026-07, while the other `0.1.23` images date from 2025-12-09.

### 1.5 Per-node work, in node-index order

`nodeIdxs` is the sorted list of node numbers that have at least one argument (`anydbver.go:2390-2398`). A node given with no keyword (`deploy node0 node1 ps`) gets a container but no inventory line, so it is created and never configured.

Then:

1. ClickHouse docker-image topology is collected before any container (`anydbver.go:2399-2418`).
2. For each node, in index order, `deployHost` (`anydbver.go:2419-2423`, `1263-1434`):
   - **docker-image**: create the container now with `unmodified_docker.CreateContainer` (`anydbver.go:1281-1300`). `coroot-client` is skipped. Any non-docker-image keyword on the node exits with code 5 and "Can't mix docker-image items with non-docker…" (`anydbver.go:1296-1298`). Some products block here: the PMM server waits up to 60 x 3 s for `readyz` and then up to 12 x 5 s for an admin login (`pkg/unmodified_docker/pmm.go:64-80`).
   - **kubectl**: run `run_k8s_operator.py` in the Ansible image, once with all non-version arguments, then once more per argument that contains `--version` (`anydbver.go:1301-1320`), 1800 s timeout each (`anydbver.go:1177-1181`).
   - **docker** (OS node): append one line to the inventory (section 2.2). For PSMDB and MongoDB keywords it first runs `SetupMongoKeyFiles` (`anydbver.go:1039-1044`), which for a `replica-set` creates `secret/<cluster>-keyfile` on the host if missing and starts a throwaway Ansible-image container to copy it to `secret/<rs>-keyfile` and `secret/<rs>-keyfile-docker` (`pkg/unmodified_docker/percona-server-mongodb.go:31-82`). One container per Mongo node, sequential.
3. `WaitClickHouse` (`anydbver.go:2424`, `clickhouse.go:220-228`, 60 x 2 s).
4. `SetupContainer` for every docker-image node: replica set and group replication wiring for image-based Mongo and MySQL (`anydbver.go:2426-2437`, `container.go:84-91`).
5. Wait for the blocking dnf seed refresh (`anydbver.go:2439`).
6. `runPlaybook` (`anydbver.go:2440`), section 2.
7. `startCacheImageBuilds` (`anydbver.go:2441`), section 3.1.
8. Coroot registration (`anydbver.go:2443-2444`, `buildCorootTargets` at `2469-2544`).

**Correction to the brief.** "docker-image nodes first" is true relative to Ansible, but docker-image containers are created *interleaved* with inventory writing, in node-index order. An OS node that references a higher-numbered docker-image node (`node0 ps pmm-client:3,server=node1 node1 pmm-server:3,docker-image`) has its `nodeN` reference resolved before that container exists. See bug B1 in section 7.

All OS nodes are created and booting before any docker-image node is waited on, but Ansible does not start until every docker-image node is ready. A PMM server that needs 60 s to answer `readyz` delays every OS node's install by 60 s.

### 1.6 Sequential vs parallel, summary

| Work | Parallel? | Code |
|---|---|---|
| k3d cluster creation | sequential, during parsing | `anydbver.go:2330-2345` |
| dnf seed refresh, one per EL version | parallel goroutines, overlap container creation | `dnfseed.go:307-322` |
| OS node `docker run` | sequential | `anydbver.go:568-581` |
| docker-image create and wait | sequential, node order | `anydbver.go:2419-2423` |
| k8s operator runs | sequential | `anydbver.go:1301-1320` |
| Mongo keyfile containers | sequential, one per node | `anydbver.go:1341` |
| Ansible on OS nodes | parallel, `strategy: free`, `--forks 16` | `playbook.yml:3`, `anydbver.go:1603` |
| Cache image builds | sequential, detached process after deploy | `cacheimage.go:224-243` |
| Coroot registration | after the playbook | `anydbver.go:2443-2444` |

## 2. The Ansible runner

### 2.1 How the Ansible container starts

`runPlaybookErr` (`anydbver.go:1540-1645`):

- If the inventory file is missing or empty: "no traditional installations with systemd, skipping ansible", return success (`anydbver.go:1543-1547`).
- Mounts (`anydbver.go:1553-1577`): inventory to `/vagrant/ansible_hosts_run:Z`, version DB to `/vagrant/anydbver_version.db:Z`, `secret` to `/vagrant/secret:Z`. When `findProjectRoot` finds a checkout (`roles/` in `.`, in `..`, next to the binary or its parent, `anydbver.go:1511-1530`), it also mounts `roles`, `common`, `tools`, `library`, `configs` and `playbook.yml` over the copies baked into the image. **What runs therefore depends on the current directory**: a binary run from inside an anydbver checkout uses that checkout's roles.
- Command: `docker run -i --rm --name <ns>-<user>-ansible --network <ns>-<user>-anydbver --hostname <ns>-<user>-ansible <mounts> zelmar/rockylinux:8-anydbver-ansible-0.1.57 bash -c "<script>"` (`anydbver.go:1579-1590`). No `-e`: the container gets no environment from the host, which is why the `lookup('env', …)` fallbacks in `playbook.yml` never fire.
- Script (`anydbver.go:1595-1616`):
  1. `cd /vagrant; export ANSIBLE_INVENTORY_UNPARSED_FAILED=True`
  2. `ansible -i ansible_hosts_run all --list-hosts` must print `hosts (1-9…`, otherwise print "FAILED! the generated inventory has no usable hosts:", the host list and the inventory, and `exit 3`.
  3. `until ansible -m ping -i ansible_hosts_run all &>/dev/null; do sleep 1; done` (no bound: waits for sshd and for `rc.local` to install the key on every node).
  4. If the Squid cache is up: `ANSIBLE_PIPELINING=True ansible all -i ansible_hosts_run --forks 16 -m shell -a '<set proxy>'`.
  5. `ANSIBLE_PIPELINING=True ANSIBLE_FORCE_COLOR=True ANSIBLE_DISPLAY_SKIPPED_HOSTS=False ansible-playbook -i ansible_hosts_run --forks 16 playbook.yml` plus `-vvv` with `--verbose`.
  6. With Squid: run the unset script, then `exit $rc` of the playbook.
- Timeout (`anydbver.go:1663-1679`): 1200 s for up to 3 inventory lines, plus 240 s per extra line.

The same container name `<ns>-<user>-ansible` is used by `runOperatorTool`, `shell` and `SetupMongoKeyFiles` (`profile.go:313-347`), so two of them cannot run at once in one namespace.

The Ansible image (`images-build/ansible-anydbver/Dockerfile`): `FROM rockylinux:8`, `ADD anydbver.tar.gz /vagrant/` (a `git archive` of the repo, `images-build/build.sh:72`), EPEL, `ansible`, `rsync`, `openssh-clients`, the `theredgreek.sqlite` collection, the latest `kubectl`, `helm` 3.15.3, the latest `yq` (also copied to `/vagrant/tools/yq`), and the Google Cloud SDK with `gke-gcloud-auth-plugin`. 2.52 GB on the maintainer's host. Every external download is `latest`, so the image is not reproducible. Because `kubectl` is in the image and `yq` is in `/vagrant/tools`, the `test -f … ||` downloads in `runOperatorTool` (`anydbver.go:1179`) do not run with the published image. The brief's claim that the k8s path "downloads kubectl and yq on every run" is wrong for the published image.

### 2.2 Inventory format

One line per OS node, appended in node-index order (`anydbver.go:1345`):

```text
<ns>-<user>-<node> ansible_connection=ssh ansible_user=root ansible_ssh_private_key_file=secret/id_rsa ansible_host=<ip> ansible_python_interpreter=/usr/bin/python3 ansible_ssh_common_args='-o StrictHostKeyChecking=no ' <args>
```

`<args>` is, for each keyword of the node in DSL order, `" " + ExecuteQueries(...)`, so the line has two spaces after `'-o StrictHostKeyChecking=no '`, and one extra space per keyword. `ExecuteQueries` (`anydbver.go:769-829`) emits `arg='value'` (or bare `arg` when the value is empty) for every `ansible_arguments` row of the keyword that is `always_add` or was given, filtered by `version_filter`, grouped by `arg`, joined by a single space. SQLite returns the groups sorted by `arg`, which is why each keyword's block is alphabetical. The `ip` comes from `docker inspect --format '{{ index .NetworkSettings.Networks "<net>" "IPAddress" }}'` (`anydbver.go:102-115`).

`master=<self>` is dropped with "A master can't lead itself" (`anydbver.go:1337-1340`). `master=default` on node0 is not caught.

Real sample, 3-node PSMDB 8.0 replica set (`~/.cache/anydbver/mdiag-rs80-zelmar-ansible_hosts_run`):

```text
mdiag-rs80-zelmar-node0 ansible_connection=ssh ansible_user=root ansible_ssh_private_key_file=secret/id_rsa ansible_host=192.168.128.4 ansible_python_interpreter=/usr/bin/python3 ansible_ssh_common_args='-o StrictHostKeyChecking=no '  extra_cluster_name='cluster1' extra_db_opts_file='mongo/enable_wt.conf' extra_db_password='secret' extra_db_user='dba' extra_mongo_replicaset='rs0' extra_psmdb_version="'8.0'" extra_start_db='1'
mdiag-rs80-zelmar-node1 … extra_master_ip='192.168.128.4' extra_mongo_replicaset='rs0' extra_psmdb_version="'8.0'" extra_start_db='1'
```

Other real values: `extra_pmm_url='https://admin:verysecretpassword1%5E@192.168.160.2:8443'`, `extra_pbm_s3_url='https://UIdgE4sXPBTcBB4eEawU:7UdlDzBF769dbIOMVILV@mdiag-pbm80-zelmar-node0:9000/backup'`, `extra_mongos_cfg='cfg0/192.168.32.3'`, `extra_mongos_shard='rs0/192.168.32.2'`.

The variables themselves (`extra_*`) and what each role does with them belong to the per-family notes (03 to 05). The playbook declares them at `playbook.yml:10-175`.

### 2.3 Rewriting `nodeN` references

Applied to the whole line, in this order (`anydbver.go:1347-1426`):

| # | Pattern | Result | Code |
|---|---|---|---|
| 1 | `(extra_mongos_shard\|extra_mongos_cfg\|extra_haproxy_pg\|extra_haproxy_patroni\|extra_pgbouncer\|extra_patroni_standby)='…nodeN…'` | each `nodeN` inside the value replaced by its IP, repeated until the line stops changing (the greedy `[^']*` replaces the last one first) | `1347-1366` |
| 2 | `extra_pmm_url='nodeN[:port]'` | `https://admin:<QueryEscape("verysecretpassword1^")>@<ip><port>`. Without a port: `:8443` if the container publishes anything containing `8443`, else `:443` if it contains `443`, else nothing (`getContainerPort`, `117-137`) | `1368-1386` |
| 3 | `(extra_minio_url\|extra_pbm_s3_url)='nodeN[/bucket]'` | `https://<user>:<pass>@<ns>-<user>-<node>:9000<bucket>` with the fixed MinIO keys (`profile.go:24-25`). **Container name, not IP.** | `1388-1406` |
| 4 | any value exactly `'nodeN'` or `'default'` | `'<ip>'`, `default` meaning `node0` | `1408-1424` |
| 5 | any value `'<digits>.<digits>'` | `"'<digits>.<digits>'"` so Ansible keeps `1.70` as a string | `1426`, `1649-1658` |

Only whole values are rewritten in step 4: `nodeN` inside a longer value of a variable not listed in step 1 stays literal.

### 2.4 What the playbook does around the roles

`playbook.yml` is a single play: `hosts: all`, `strategy: free`, `become: true`, implicit fact gathering (`playbook.yml:1-4`). Before any role, every node runs:

| Order | Task | Note | Line |
|---|---|---|---|
| 1 | Gathering Facts | implicit | |
| 2 | Fail when an `extra_*` var is read by no file in the image | `grep -rhoE` over playbook, roles and common, run through `lookup('pipe')` on the controller | `254-273` |
| 3 | Fail when software is requested on SUSE | | `274-282` |
| 4 | `include_vars common/vars/package_description.yaml` | | `283-286` |
| 5 | Repair CentOS 7 repos (el7) | | `287-290` |
| 6 | Copy the dnf seed into `/var/cache/dnf` (el8 to el10), `creates: .anydbver-seeded` | | `291-300` |
| 7 | `package: sudo` ("vagrant compat") | first package task, loads repo metadata | `301-304` |
| 8 | stat `/vagrant/tools/node_ip.sh` (registered, used by nothing in the play) | | `305-308` |
| 9 | `copy_files.yaml`: mkdir `/vagrant`, `/vagrant/Docker`; rsync `tools/`, `configs/`, `secret/`, `Docker/tools/` to `/vagrant/…`; `package: iproute`/`iproute2` | runs unless `extra_sync_is_required` is 0 | `309-311`, `common/tasks/copy_files.yaml:1-7` |
| 10 | `yum: ca-certificates state=latest` on EL | checks the mirrors on every deploy | `312-317` |
| 11 | `alias ll='ls -l'` in `/root/.bash_profile` | | `318-323` |
| 12 | docker, mariadb roles | | `324-332` |
| 13 | Percona yum repo: `percona-release-latest.noarch.rpm`, patch `SUPPORTED_ARCHS` for aarch64 | when any Percona product is requested | `334-346` |
| 14 | `repo_cache.yaml` (only acts with `LOCAL_REPO_CACHE`, which never reaches the container) | dead in practice | `347-348`, `common/tasks/repo_cache.yaml` |
| 15 | Percona apt repo: `gnupg2`, `curl`, `percona-release_latest.generic_all.deb`, `apt update` | | `349-364` |

Role order after that (`playbook.yml:366-457`): pmm-client tasks, minio-client tasks, nfs-server, nfs-client, user_security, haproxy, pgbouncer, postgresql, barman, patroni, mongodb, clickhouse, mysql, kubernetes, tools_and_monitoring, benchmarks.

The `install_only` split (`playbook.yml:175`) is honoured in `roles/mysql/tasks/main.yml:244`, `roles/postgresql/tasks/main.yml:229`, `roles/mongodb/tasks/main.yml:108`, `roles/mariadb/tasks/main.yml:104`, `roles/patroni/tasks/main.yml:22`, `roles/tools_and_monitoring/tasks/main.yml:73`, `roles/tools_and_monitoring/tasks/pmm-client.yaml:30,44`, `roles/user_security/tasks/main.yml:50`, `roles/vault/tasks/main.yml:30`, `roles/kubernetes/tasks/kubernetes_install.yaml:47`. Only the background cache builder sets `extra_install_only='1'` (`cacheimage.go:276-278`).

Cross-node coordination lives in the scripts, not in Ansible. Nearly all waits are unbounded shell loops: for example `setup_mongo_replication.sh:12-25` (sleep 2), `setup_mysql_replication.sh:31,36,203,345,365,396-423` (sleep 1 to 6), `setup_postgresql_replication.sh:13-14` (sleep 1), `setup_etcd.sh:36-84`, `setup_mongos.sh:20-32`. The only bound is the global playbook timeout. Galera and group replication joiners serialize on a lock file created on the primary **over SSH between nodes** (`setup_mysql_replication.sh:338-346, 410-415`, `roles/mysql/library/galera_join:62`), and barman, Kerberos and Samba also SSH node to node with `/vagrant/secret/id_rsa` (`setup_barman.sh:6`, `setup_kerberos_client.sh:82-85`, `setup_samba_ldap_client.sh:13`). Node-to-node SSH as root with the shared key is therefore a runtime dependency of the configure step, not only of Ansible.

### 2.5 Coroot and k8s hand-off

- Coroot: after the playbook, `buildCorootTargets` pairs each `coroot-client` with the database keyword on the same node and takes credentials from `ansible_arguments` defaults, or the docker-image defaults, or `user=`/`password=`/`port=` overrides (`anydbver.go:2469-2544`); `SetupCoroot` registers them (`pkg/unmodified_docker/coroot-client.go:247`). Details in note 06.
- k8s: covered in note 06. The engine-level facts: clusters are created during parsing with a 600 s timeout and `Fatalf` on failure (`anydbver.go:1681-1774`), and the operator tool runs in the Ansible image with `~/.kube`, `~/.config/gcloud`, `secret` and `<cachedir>/data` mounted, plus only `tools/run_k8s_operator.py` from a checkout (`anydbver.go:1150-1163`).

## 3. The three caches

### 3.1 Cache images (`docker commit`)

`cacheimage.go`. Switch: `ANYDBVER_NO_CACHE_IMAGES` non-empty disables it (`cacheimage.go:81-83`).

- **Eligible nodes**: every keyword of the node is one of `percona-server`, `percona-xtradb-cluster`, `mysql`, `mariadb`, `percona-server-mongodb`, `mongodb`, `percona-postgresql`, `postgresql`, `patroni`, and none has `docker-image` (`cacheimage.go:44-54, 107-127`). One `pmm-client` on the node disables caching for that node.
- **Key**: SHA-256 of `os` + node image name + Ansible image name + SHA-256 of the version DB file + the node's `ExecuteQueries` output with `master` removed and the volatile vars `extra_cluster_name`, `extra_db_password`, `extra_db_user`, `extra_master_ip`, `extra_start_db`, `extra_mongo_replicaset`, `extra_mongo_shardsrv`, `extra_mongo_configsrv`, `extra_mongos_shard`, `extra_mongos_cfg` stripped. Name `<user>/anydbver-cache:<first 32 hex>` (`cacheimage.go:56-62, 131-151`). The `os` string is used raw, so `os:jammy` and `os:22.04` get different keys.
- **Use**: at container creation, if `docker images -q <cache>` is non-empty, the node starts from it and the log says "Using cache image … : its packages are already installed" (`cacheimage.go:160-173`). Otherwise the spec is queued.
- **Build**: after a successful playbook, one detached `anydbver cache-build <base64 json>` process, `Setsid`, output appended to `<cachedir>/cache-build/build.log`; the deploy prints "Building N cache image(s) in the background, so the next deploy of this software skips the package install (log: …)" (`cacheimage.go:183-221`). The builder, per spec and one at a time (`cacheimage.go:224-303`): skip if the image exists; skip if `<tag>.failed` is younger than 24 h; skip if network `cachebuild-<tag12>-<user>-anydbver` exists (another builder); seed dnf (blocking), create a single privileged node `node0` in namespace `cachebuild-<tag12>`, write a one-line inventory with `extra_install_only='1'`, run the full playbook; then inside the node `dnf clean all || yum clean all || apt-get clean`, remove `/var/cache/dnf/*`, the seed stamp and `/var/lib/apt/lists/*`, truncate `/etc/machine-id`; `docker commit -c "LABEL anydbver.cache=1"` (900 s timeout); destroy the namespace.
- **Invalidation**: any change of node image tag, Ansible image tag or version DB bytes (so `anydbver update` and every release). No time-based expiry. Pruning keeps the newest 12 by `CreatedAt` (`cacheimage.go:305-324`). `destroy --remove-cache` removes all `<user>/anydbver-cache:*` (`anydbver.go:367-406`).
- **What it saves**: only the package download and unpack. The real deploy still runs the whole playbook; every package task becomes a no-op "ok" but still loads repository metadata.

Measured (build.log, 2026-12-17, el8, single node, install-only): PXC 8.0 with clustercheck 5 m 16 s, PXC 8.0 joiner 4 m 21 s, PSMDB 8.0 3 m 11 s; of that, `docker commit` plus teardown took 60 to 75 s. Images are 1.59 to 1.79 GB each.

### 3.2 Squid package proxy

`rpmcache.go`. Switch: `ANYDBVER_NO_RPM_CACHE` non-empty (`rpmcache.go:74-76`).

- One container per user, `anydbver-rpm-cache-<user>`, image `ubuntu/squid:6.6-24.04_edge`, `--restart unless-stopped`, volume of the same name at `/var/spool/squid`, config passed in env `ANYDBVER_SQUID_CONF` and written by a bash entrypoint, label `anydbver.config=<sha256(image+config)[:12]>` (`rpmcache.go:27-31, 94-133`). A label mismatch replaces the container, keeping the volume.
- Config (`rpmcache.go:33-61`): 10 GB `ufs` cache, `maximum_object_size 4 GB`, `collapsed_forwarding on`, metadata never cached (`refresh_pattern … 0 0% 0`), `.rpm/.deb` cached 90 days with override flags, only ports 80 and 443, CONNECT only to 443.
- Lifetime per deploy: `ensureRpmCache` runs inside `runPlaybookErr` (`anydbver.go:1608`): start or create, then `docker network connect --alias anydbver-rpm-cache <net> <name>`. The nodes get `proxy=http://anydbver-rpm-cache:3128` appended to `/etc/dnf/dnf.conf` or `/etc/yum.conf` (skipping symlinks) and `/etc/apt/apt.conf.d/00anydbver-rpm-cache`, via an ad hoc Ansible shell before the playbook; both are removed after it (`rpmcache.go:66-72`). The container is disconnected by a deferred call and at destroy (`anydbver.go:1609`, `463`).
- Only plain-HTTP repositories benefit (repo.percona.com is configured with `http://` in the version DB, and Debian mirrors). Rocky, EPEL and PGDG are HTTPS tunnels, uncached.
- Verified on a live node after deploy: no `proxy=` line remains in `/etc/dnf/dnf.conf`.
- `destroy --remove-cache` removes the container and its volume (`rpmcache.go:150-155`).

Measured by the maintainer (`CACHING.md:85-86`): PXC 8.0 RPM download 44 s cold, 13 s from the cache.

### 3.3 dnf metadata seed

`dnfseed.go`. Switch: `ANYDBVER_NO_DNF_SEED` non-empty (`dnfseed.go:201-203`). Only el8, el9, el10 (`dnfseed.go:199`).

- Location: `<cachedir>/data/dnf-seed/<os>-<arch>` (`x86_64` or `aarch64`), a symlink to a timestamped directory, switched atomically with `mv -T` (`dnfseed.go:205-247`).
- Refresh: `docker run --rm --platform … -v <seedroot>:/seed:z <node image> bash -c '<script>'`: `dnf -q makecache`, copy `/var/cache/dnf/.` into a new directory, touch `.anydbver-seed`, switch the symlink, delete non-current directories older than one hour (`dnfseed.go:230-263`).
- Policy per OS in the deploy (`dnfseed.go:269-323`): younger than 6 h, used as is; 6 to 24 h, used, and a detached `anydbver-dnf-seed-<user>-<os>-<arch>` container refreshes it for next time (60 s start timeout); missing or older than 24 h, refreshed in a goroutine with a 600 s timeout, printing "Refreshing dnf metadata for <os> once, in parallel with node creation; all <os> nodes reuse it" and "dnf metadata for <os> ready in <d>"; the deploy waits for it right before the playbook.
- The node sees all seeds read-only at `/var/cache/anydbver-dnf-seed` (`dnfseed.go:328-333`), and the playbook copies the right one into `/var/cache/dnf` once (`playbook.yml:291-300`). The mount stays on the node after the deploy.

Measured by the maintainer: without the seed, 48 s wall and 32 s CPU per EL node (`dnfseed.go:173-175`); a blocking refresh on a busy host took over 4 minutes (`dnfseed.go:184-185`).

### 3.4 All environment switches read by the engine

| Variable | Effect | Code |
|---|---|---|
| `ANYDBVER_NO_CACHE_IMAGES` | non-empty: no cache image use or build | `cacheimage.go:81-83` |
| `ANYDBVER_NO_RPM_CACHE` | non-empty: no Squid | `rpmcache.go:74-76` |
| `ANYDBVER_NO_DNF_SEED` | non-empty: no seed refresh, no seed mount | `dnfseed.go:201-203` |
| `ANYDBVER_PROGRESS_INTERVAL` | heartbeat interval in seconds, `0` off, default 45; non-integer ignored | `runner.go:39-46` |
| `XDG_CONFIG_HOME`, `XDG_CACHE_HOME`, `USER` | config, cache, default profile | `profile.go:53-94, 173-194, 241-276` |
| `ANYDBVER_SKIP_PREFLIGHT` | image build script only | `images-build/build.sh:14` |

`ANYDBVER_TC_IMAGE` and `ANYDBVER_PING_IMAGE` are chaos (note 06). The `lookup('env', …)` names in `playbook.yml` (`PS`, `PG`, `SYNC`, `LOCAL_REPO_CACHE`, …) are not reachable: the Ansible container gets no `-e`.

## 4. Progress and final output

- Everything goes to **stdout**: the logger is `log.New(os.Stdout, "", log.LstdFlags)` (`anydbver.go:2834`), so lines carry `YYYY/MM/DD HH:MM:SS `. Lines printed with `fmt` (`Creating container…`, dnf seed messages, the cache build line) have no timestamp.
- Every external command run with `printCmd=true` is echoed in full (`runner.go:76-79, 119-122`): `docker network create …`, every `docker run …` including the whole Ansible `bash -c` script.
- Each keyword's resolved inventory arguments are logged by `handleDeploymentKeywordParsed` (`anydbver.go:1128`), and "Deploy [args]" per OS node (`anydbver.go:1323`).
- Ansible output is streamed line by line through `logger.Println("", line)` (`runner.go:156`), so each line is `<timestamp>  <line>` with two spaces, and keeps its ANSI colours (`ANSIBLE_FORCE_COLOR=True`). Skipped hosts are hidden.
- Heartbeat while a streamed command is silent (`runner.go:164-191`): `... still working: 3m00s elapsed, quiet for 1m07s, last step: <last non-empty line, ANSI stripped, 90 chars>`. The ticker fires every interval and prints only if the quiet time is at least the interval, so the first heartbeat comes 45 to 90 s into a silence.
- Success: the Ansible `PLAY RECAP`, then optionally the "Building N cache image(s)…" line, then Coroot output. **There is no final "deploy finished" message.** Exit code 0.
- Playbook failure (`anydbver.go:1623-1643`): RunPipe prints `Error running Ansible '<full docker command>'` (`runner.go:208`) or `Command timed out` (`runner.go:200`), then "Ansible failed with errors: ", then every captured line matching `FAILED[!]|ERROR[!]|failed=` (which includes every `PLAY RECAP` host line, even with `failed=0`), then `Timed out during: TASK [...]` on timeout. Exit code 4 (`ANYDBVER_ANSIBLE_PROBLEM`, `runner.go:23`, `anydbver.go:1534`). The empty-inventory `exit 3` inside the container also ends as exit 4.
- Other deploy-time exits: 1 from any `RunFatal`/`logger.Fatalf` (network create, node `docker run`, k3d create, PMM login, `ExecuteQueries` errors); 2 for "permission denied while trying to connect" on the paths that call `HandleDockerProblem` (`runner.go:63-68`); 4 for a failed operator run (`anydbver.go:1182-1193`); 5 for docker-image mixing (`anydbver.go:1298`).

Timeouts in the engine:

| What | Timeout | Effect on expiry | Code |
|---|---|---|---|
| any `RunFatal` command | 300 s | prints "Command timed out", returns 1, **no exit** | `runner.go:96-99` |
| `RunGetOutput` | caller's, mostly 300 s | returns error | `runner.go:240-244` |
| playbook | 1200 s + 240 s per node over 3 | exit 4 | `anydbver.go:1663-1679` |
| k3d create | 600 s | exit 1 | `anydbver.go:1766-1769` |
| operator tool | 1800 s | exit 4 | `anydbver.go:1181` |
| dnf seed blocking refresh | 600 s | warning, nodes fetch their own | `dnfseed.go:315` |
| Squid start | 300 s | warning, no cache | `rpmcache.go:127` |
| cache image commit | 900 s | `.failed` marker | `cacheimage.go:298` |
| Ansible `ping` loop, script loops | none | bounded only by the playbook timeout | `anydbver.go:1598`, `tools/*.sh` |

On timeout `RunPipe` kills the `docker run -i` client. SIGKILL cannot be proxied, so the Ansible container keeps running until it finishes or the namespace is destroyed.

## 5. The base images

All nine OS images share one pattern (`images-build/*/Dockerfile`):

- `ENV container docker`, `STOPSIGNAL SIGRTMIN+3`, `EXPOSE 22`, `VOLUME ["/sys/fs/cgroup"]`.
- `CMD ["/usr/lib/systemd/systemd","--system","--unit=multi-user.target","--log-target=console","--log-level=debug","--show-status=true"]`: systemd is PID 1, logging at debug level to the console (so `docker logs` of a node is a systemd debug log).
- Masked units: `console-getty.service`, `dbus.service`, `dbus.socket`, `dev-hugepages.mount`, `getty.target`, `sys-fs-fuse-connections.mount`, `systemd-logind.service`, `systemd-remount-fs.service`, `systemd-udevd`, `systemd-vconsole-setup.service`; plus `dnf-makecache.timer` on Rocky 8/9/10; plus `systemd-networkd.socket`, `systemd-networkd`, `networkd-dispatcher`, `systemd-networkd-wait-online` on focal, jammy, noble and bookworm.
- sshd enabled (`sshd` on EL and SLES, `ssh` on Debian family). Host keys are generated by the package or first start (SLES runs `ssh-keygen -A` at build), so **every container has its own host keys**, and nothing pins them (`StrictHostKeyChecking=no` everywhere).
- `/usr/bin/node_ip.sh` (copy of `tools/node_ip.sh`): prints the IPv4 of the default-route device.
- `/etc/rc.local` plus `rc-local.service` (enabled): at boot copies `/vagrant/secret/id_rsa.pub` to `/root/.ssh/authorized_keys` with 0700/0600 (`images-build/common/rc.local:1-7`). That is how the shared key reaches the node: through the `secret` bind mount, at every boot. The EL/Debian unit uses `ExecStartPre=+/etc/rc.local start`, `Type=forking`, `ExecStart=/bin/true` (`images-build/common/rc-local.service`); CentOS 7 uses `ExecStart=/etc/rc.local start` (`images-build/centos7/rc-local.service`).
- `yq` from GitHub `latest` into `/usr/local/bin/yq`.

Per OS:

| OS | Base | Extra packages | Notes |
|---|---|---|---|
| el7 | `centos:centos7` | openssh-server rsync python3 iproute procps-ng openssh-clients | repos pointed at vault.centos.org; `systemd-nologin.conf` removed |
| el8 | `rockylinux:8` | same as el7 plus **epel-release, kitty-terminfo, vim, less, man** | live node reports Rocky 8.9, 198 RPMs after a PSMDB deploy |
| el9 | `rockylinux:9` | openssh-server rsync python3 iproute procps-ng openssh-clients | **no EPEL**; live node reports Rocky 9.3 |
| el10 | `rockylinux/rockylinux:10` | same as el9 | |
| focal, jammy, noble | `ubuntu:<codename>` | openssh-server rsync python3 iproute2 openssh-client gawk | **no `yq`**: the base has no `curl`, so the download fails silently (verified on a live jammy node: empty `/usr/local/bin`, no `/usr/bin/curl`); `sudo` arrives only with the playbook |
| bookworm | `debian:bookworm` | same as Ubuntu | same missing `yq` |
| sles15 | `registry.suse.com/bci/bci-base:15.7` | systemd openssh-server openssh-clients rsync python3 iproute2 procps sudo curl tar gzip gawk hostname which | from SLE_BCI repos |

The Docker Hub `rockylinux:8` and `rockylinux:9` tags are frozen at 8.9 and 9.3, so EL8 and EL9 nodes report those minor releases while dependency RPMs come from today's mirrors. Base tags are floating (`rockylinux:8`, `ubuntu:jammy`), and `yq` is `latest`, so rebuilding from `images-build/` does not reproduce the published images. `docker image history` of the published `0.1.23` images matches these Dockerfiles. **For 100 % OS fidelity dbLaunch should start `FROM` the published `zelmar/*-sshd-systemd-0.1.23` images by digest, not rebuild them.**

What the playbook adds to every OS node on every deploy (part of the node state contract): `sudo`, `iproute`/`iproute2`, the latest `ca-certificates` on EL, `/vagrant`, `/vagrant/tools`, `/vagrant/configs`, `/vagrant/Docker/tools` (copies), `/root/.bash_profile` alias, the dnf seed copy in `/var/cache/dnf` with `.anydbver-seeded` (EL8 to EL10), and the Percona release package when a Percona product is requested (`playbook.yml:291-364`, `common/tasks/copy_files.yaml`).

Mounted, not copied, on every node: `/vagrant/secret` (read-write, the host's own `secret` directory, shared by every node of every namespace), `/nfs` (`<cachedir>/data/nfs`, shared by every namespace), `/sys/fs/cgroup`, and the dnf seed on EL8 to EL10.

## 6. Where the time goes

### 6.1 Measured numbers

From `CACHING.md:13-27` (maintainer, idle 20-core Linux host, el8):

| Deploy | v0.1.56 | First deploy | Cached (cache image hit) |
|---|---|---|---|
| PXC 8.0, 3 nodes | 254 s, 256 s | 270 s | 200 s |
| PSMDB 8.0, 3-node replica set | 113 s | 101 s | 43 s |
| PostgreSQL 17, primary + replica | 84 s | 82 s | 63 s |

On a busy 8-core WSL2 laptop PSMDB went from 290 s to 142 s; a 3-node PXC took 8 to 11 minutes before the caches (`CACHING.md:3-5, 23`).

From the 2026-05 log (3-node PSMDB 8.0 replica set, el8, older binary, no seed, no Squid, no cache image), total **207 s**:

| Phase | Wall time |
|---|---|
| destroy, network, 3 `docker run`, 3 keyfile containers | 3 s |
| Ansible container start to `PLAY` | 2 s |
| facts, metadata, sudo, rsync x4, iproute, ca-certificates, percona-release | 64 s |
| `install Percona Server for MongoDB`, 3 nodes in parallel | 92 s |
| configure: start mongod, users, `rs.initiate`, add secondaries | 46 s |

PLAY RECAP per node: `ok=30 changed=19 skipped=46`. A 3-node MongoDB sharded cluster (2026-10 log) took **335 s**: about 2 minutes from facts to the first package task, about 2 minutes of install, 53 s of configure, `ok=30 skipped=48`.

From `build.log` (2026-12-17, current binary, seed and Squid on, single install-only node, attributing each task the time since the previous task finished):

| Step | PXC 8.0 (a) | PXC 8.0 (b) | PSMDB 8.0 |
|---|---|---|---|
| network + `docker run` node | 2 s | 0 s | 1 s |
| Ansible `docker run` to `PLAY` (list-hosts, ping loop until sshd, Squid connect, proxy ad hoc) | 26 s | 11 s | 15 s |
| facts | 4 s | 2 s | 5 s |
| seed copy | 0 s | 2 s | 3 s |
| `package: sudo` | 11 s | 4 s | 8 s |
| rsync tools, configs, secret, Docker/tools + mkdirs | 10 s | 1 s | 11 s |
| `package: iproute` | 3 s | 3 s | 8 s |
| `ca-certificates state=latest` | 14 s | 6 s | 8 s |
| `percona-release` install | 8 s | 8 s | 7 s |
| role repo setup (enable repo, module disable) | 19 s | 20 s | 3 s |
| **package install** | **83 s** | **86 s** | **38 s** |
| skipped tail to RECAP | 16 s | 19 s | 1 s |
| cleanup, `docker commit`, teardown (background only) | 80 s | 69 s | 60 s |

So on a warm host, before any database package is installed, a node spends **about 60 to 100 s** in container start, Ansible start and the common preamble. That cost is paid on every deploy, cache image or not.

Pipelining: 0.6 s per task instead of 1.3 s on a 3-node deploy, about 70 tasks per cluster deploy (`anydbver.go:1600-1602`, `CACHING.md:131-133`).

### 6.2 Timing model (estimates where marked)

| Component | 1-node PS 8.0 | 3-node PSMDB RS | PG primary + replica | Source |
|---|---|---|---|---|
| destroy + network + `docker run` | 1 to 3 s | 3 s | 2 s | logs |
| Ansible start, sshd wait, Squid | 10 to 25 s | 10 to 25 s | 10 to 25 s | build.log |
| common preamble per node (parallel) | 45 to 70 s | 45 to 70 s | 40 to 60 s (no Percona repo) | build.log, 2026-05 log |
| package install (parallel, shared CPU) | 60 to 85 s (estimate from PXC) | 38 s alone, 92 s for 3 | 20 to 40 s (estimate) | build.log, 2026-05 log |
| configure and wiring | 15 to 30 s (estimate) | 46 s | 20 to 40 s (estimate) | 2026-05 log |
| Ansible per-task overhead inside the above | about 30 tasks x 0.6 s | same per node | same | `anydbver.go:1600-1602` |
| **Total** | **2.5 to 3.5 min (estimate)** | **101 to 207 s measured** | **82 s measured** | |

With a cache image hit the install row drops to a few seconds of "already installed" checks, and the rest stays: PSMDB 43 s, PG 63 s, PXC 200 s on the 20-core host.

### 6.3 Ranked time sinks

1. **Package download and unpack.** 38 s (PSMDB) to 86 s (PXC) for one node alone, 92 s for three PSMDB nodes in parallel, "about 4 minutes per node on a 3-node cluster" for PXC on an 8-core laptop (`cacheimage.go:25-26`). The cache image removes it only from the second deploy, only for database-server-only nodes, and only after a 3 to 5 minute background build.
2. **The per-deploy Ansible preamble.** 45 to 70 s per node on every deploy: metadata load for `sudo` and `iproute`, `ca-certificates state=latest` hitting the mirrors, four rsyncs, `percona-release`, repo enabling and module disabling. A cache image does not remove it.
3. **Cluster formation done by polling scripts.** PXC SST to one joiner at a time (lock file over SSH), group replication clone, replica set joins, with `sleep 2` to `sleep 6` between polls. The 200 s cached PXC deploy is mostly this (`CACHING.md:26-27`). 46 s for a PSMDB replica set.
4. **Docker-image readiness serialized before Ansible.** A PMM server waits up to 180 s for `readyz` plus up to 60 s for login (`pmm.go:70-80`), ClickHouse up to 120 s (`clickhouse.go:224-228`), all before the first OS node starts installing.
5. **Ansible start and SSH.** 11 to 26 s to reach `PLAY` (2.5 GB image start, inventory check, `ping` loop waiting for systemd, sshd and `rc.local`, Squid connect, proxy ad hoc command), then about 0.6 s per executed task and a controller-side cost for each of about 46 skipped tasks per node.
6. **dnf metadata.** 48 s wall and 32 s CPU per EL node without the seed; a blocking seed refresh over 4 minutes on a busy host, once per 24 h per EL version.
7. **First-use pulls.** The Ansible image is 2.5 GB and changes tag every release; a node image is 400 MB; the key generation on first run also needs the Ansible image.
8. **Sequential creation.** About 0.5 to 1 s per node `docker run`, plus one Ansible-image container per Mongo node for keyfiles. Small today, but it scales with node count.
9. **Background cache builds.** 3 to 5 minutes each, one at a time, plus 60 to 80 s of `docker commit` of a 1.6 to 1.8 GB image. Not on the deploy path, but they compete for CPU with the next deploy.

### 6.4 What a new design removes

| Sink | BuildKit image per node recipe, cache mounts | Prebuilt per-version images | Parallel creation | `docker exec` instead of SSH + Ansible |
|---|---|---|---|---|
| 1 package install | first build only, then a layer hit; shared across nodes with the same recipe | gone | | |
| 2 preamble | moves into image layers (tools, configs, repos, `sudo`, `iproute`) | gone | | the remaining per-deploy steps become one exec |
| 3 polling waits | | | | stays, but with bounded timeouts and 1 s polls; serialized galera joins stay for correctness |
| 4 docker-image readiness | | | overlap with OS node builds | |
| 5 Ansible and SSH | | | | gone (sshd still has to run: contract, and node-to-node SSH in the scripts) |
| 6 dnf metadata | only at image build, `--mount=type=cache` on `/var/cache/dnf` | gone | | |
| 7 pulls | no 2.5 GB Ansible image on the deploy path | per-version image pulls instead | | |
| 8 sequential creation | | | gone | |
| 9 background builds | gone (the build is the install) | gone | | |

Fidelity caveats for the image approach: `ca-certificates state=latest` and dependency resolution against live mirrors make today's nodes depend on the deploy date; an image layer freezes them at build time. The cache image already has this property for every package it installs. Whether that is acceptable is an open question below.

## 7. Bugs, dead code, surprises

- **B1. Failed IP lookups are written into the inventory.** `RunGetOutput` returns Docker's error text as the output (`runner.go:250`) and `getContainerIp` returns it as the IP (`anydbver.go:111-112`). `deployHost` prints "Error getting node ip:" and still substitutes it (`anydbver.go:1353-1358, 1373-1383, 1416-1421`). Triggered by a reference to a node that does not exist, or to a higher-numbered docker-image node that is not created yet (section 1.5). By code reading, not executed.
- **B2. Possible infinite loop.** For the list variables in step 1 of section 2.3 the loop runs until the line stops changing. If the lookup fails, Docker's error ("No such object: <ns>-<user>-node7") contains `node7` again, so the line keeps growing. No validation rejects a reference to an undefined node. By code reading, not executed.
- **B3. A 300 s `docker run` timeout is not fatal** (`runner.go:96-99`): the deploy goes on without the node.
- **B4. Random container creation order** from Go map iteration (`anydbver.go:2351`). Harmless for state, but logs and IP assignment differ run to run: a node's IP is not predictable from its index (the sample above has node0 at `.4`).
- **B5. `os:` after `docker-image` or `k3d` on the same node** rewrites the previous node's OS, because the regex `=[^=]+$` then matches the last `=` of the string, which belongs to the previous node (`anydbver.go:2323-2327`).
- **B6. `anydbver shell` likely exits 4 after a clean shell.** `RunCommandInBaseContainerWithTimeout` runs the interactive command, then falls through and runs the same command again through `RunPipe` with `-t` and no TTY (`profile.go:334-346`). By code reading, not executed.
- **B7. Data race**: `full_output` is appended from the stdout and stderr goroutines without a lock (`runner.go:149`).
- **B8. Failure summary prints every RECAP line** because `failed=` also matches `failed=0` (`anydbver.go:1626`).
- **B9. Debian-family images have no `yq`** although the Dockerfile tries to install it (no `curl` in the base).
- **B10. `namespace create --expose`** is read but never defined as a flag, so it is always empty (`anydbver.go:2874`).
- **B11. Leftover state**: MinIO data directories in the cache directory and inventories of namespaces removed outside anydbver are never cleaned.
- **Dead code**: `USE_LOCAL_IMAGES` and the `-<user>` image map (`images.go:6, 46-74`); the `privileged` map in `deployHosts` (`anydbver.go:2296, 2350`); `Dockerfile.anydbver.cache.disabled` and the "Building cache image … docker build" path seen in `test-run.log` (no Go code references it any more); `common/tasks/repo_cache.yaml` and every `LOCAL_REPO_CACHE` branch; the `vagrant_dir_mounted` stat (`playbook.yml:305-308`); the empty `percona-xtradb-cluster` branch of `handleDBPreReq` (`anydbver.go:1042-1043`).
- **Surprises**:
  - Behaviour depends on the working directory: from inside an anydbver checkout, local `roles/`, `tools/`, `playbook.yml` replace the image's (`anydbver.go:1559-1577`).
  - The Ansible image tag (0.1.57) lags the binary (0.1.58) and node images are still 0.1.23 (`images.go:10-11`).
  - Every deploy downloads the k3d installer on a host without k3d, because destroy looks for k3d first (`anydbver.go:449`, `profile.go:207-228`).
  - k3d clusters are created during argument parsing, before SSH keys and before the namespace network (`anydbver.go:2330-2345`).
  - A cache-image node carries the label `anydbver.cache=1` and a regenerated machine-id; a fresh node does not. Node state differs by cache hit.
  - Mongo keyfiles live forever in the shared `secret/` directory, keyed by cluster name (`cluster1-keyfile`), so every replica set on the host shares the same key unless `cluster=` differs.
  - A node with only `os:` still runs the whole preamble (about 60 s) for no software.

## Contract items

1. The implicit destroy runs after validation and before anything is created, unless `--keep`; `--keep` deletes only the inventory file (`anydbver.go:3032-3045`).
2. Destroy order: k3d clusters on the network, Squid disconnect, NFS lazy unmount, unpause, chaos helpers, `docker rm -f -v`, stop and remove survivors, `docker network rm`, inventory and chaos state removed (`anydbver.go:447-511`).
3. Network name `<ns>-<user>-anydbver`, created with no options, "already exists" ignored (`anydbver.go:565-576`).
4. OS node `docker run` flags and mounts exactly as in section 1.4, including `/vagrant/secret` (rw), `/nfs`, `/sys/fs/cgroup`, tmpfs `/tmp`, `/run`, `/run/lock`, `--cgroupns=host`, `--hostname <node>`, privileged with five extra capabilities and `seccomp=unconfined` (`anydbver.go:617-651`).
5. OS image per `os:` value and alias, unknown values falling back to el8, `-arm64` suffix on arm64 (`images.go:13-82`).
6. The dnf seed is mounted read-only at `/var/cache/anydbver-dnf-seed` on el8, el9, el10 nodes when enabled (`dnfseed.go:328-333`).
7. `--memory`/`--cpus` apply to every OS node; `expose=` publishes `-p <value>` (`anydbver.go:630-649`).
8. With `--keep`, existing containers are reused or started, with the messages in `anydbver.go:604, 609, 1277`.
9. `Creating container with name <node>, OS <os>, privileged=true, provider=docker, namespace=<ns>...` printed per OS node (`anydbver.go:615`).
10. A node listed without keywords gets a container and no configuration (`anydbver.go:2390-2398`).
11. Mongo replica-set keyfiles are created in `secret/` as `<cluster>-keyfile`, `<rs>-keyfile`, `<rs>-keyfile-docker` (owner uid 1001) for OS nodes too (`percona-server-mongodb.go:31-82`).
12. The SSH key pair `secret/id_rsa{,.pub}` is created once, if missing, and installed on every node at boot by `rc.local` (`profile.go:29-51`, `images-build/common/rc.local`).
13. Inventory file path, line format, keyword order, alphabetical `arg` order inside a keyword, spacing, and the `nodeN` rewrites of section 2.3, including the URL-encoded PMM password and the MinIO URL by container name (`anydbver.go:1345-1426`). The file is read by `anydbver playbook`.
14. Decimal values are double-quoted (`"'8.0'"`) in the inventory (`anydbver.go:1649-1658`).
15. Docker-image nodes are created in node order before Ansible starts; ClickHouse is waited for and docker-image Mongo/MySQL wiring done before Ansible (`anydbver.go:2419-2437`).
16. "no traditional installations with systemd, skipping ansible" when no OS node has keywords (`anydbver.go:1544-1546`).
17. Every OS node ends with the preamble state of section 5: `sudo`, `iproute(2)`, latest `ca-certificates` on EL, `/vagrant/{tools,configs,Docker/tools}` copies, `alias ll` in `/root/.bash_profile`, Percona release package when needed (`playbook.yml:287-364`).
18. No `proxy=` line or apt proxy file remains on a node after the deploy (`rpmcache.go:70-72`).
19. Coroot registration runs after the configure step (`anydbver.go:2443-2444`).
20. After a successful deploy, missing cache images are queued and "Building N cache image(s) in the background, … (log: …)" is printed; the builder appends to `<cachedir>/cache-build/build.log` (`cacheimage.go:183-221`).
21. `destroy --remove-cache` removes `<user>/anydbver-cache:*`, the Squid container and its volume (`anydbver.go:2918-2922`).
22. Environment switches of section 3.4 keep their names and meaning.
23. All output on stdout with `log.LstdFlags` timestamps; the heartbeat format and the 45 s default (`runner.go:36-46, 182-187`).
24. Exit codes on the deploy path: 0 success, 1 fatal command errors, 2 Docker permission, 4 playbook or operator failure or timeout, 5 docker-image mixing (`runner.go:19-28`).
25. Playbook failure output: the `FAILED!|ERROR!|failed=` lines after "Ansible failed with errors: ", and "Timed out during: TASK [...]" on timeout (`anydbver.go:1624-1641`).
26. Global configure timeout of 1200 s plus 240 s per node over three (`anydbver.go:1663-1679`).
27. Node hostnames are the bare node names; container names are `<ns>-<user>-<node>` with dots replaced by dashes (`anydbver.go:619, 627`, `profile.go:349-357`).
28. Nodes can SSH to each other as root with `/vagrant/secret/id_rsa` (used by `setup_mysql_replication.sh`, `setup_barman.sh`, `setup_kerberos_client.sh`, `galera_join`).
29. Base images: systemd as PID 1 with the masked units and the debug console logging of section 5; sshd and `rc-local` enabled; EPEL only on el8; `yq` only on EL and SLES.

## Speed findings

Ranked by wall time saved on a typical deploy:

1. **Install packages at image build time, not at deploy time.** 38 to 92 s on a PSMDB replica set, 83 to 86 s per PXC node alone, minutes on a loaded host. A BuildKit image per node recipe, from the published `0.1.23` base by digest, with `--mount=type=cache` for `/var/cache/dnf` and apt, and keyed like today's cache image, removes it from every deploy after the first, for every keyword, not only database servers.
2. **Bake the common preamble into the same image.** 45 to 70 s per node per deploy, paid even with a cache image today. `sudo`, `iproute`, `ca-certificates`, `/vagrant/tools`, `/vagrant/configs`, `/vagrant/Docker/tools`, `.bash_profile`, `percona-release` and repo enabling are all deterministic.
3. **Replace Ansible and SSH with `docker exec` of per-keyword scripts.** 11 to 26 s to start Ansible and wait for sshd, plus about 0.6 s per executed task and the controller cost of about 46 skipped tasks per node. Keep sshd running on the nodes: the contract needs it and the configure scripts SSH between nodes.
4. **Overlap docker-image readiness with OS node work.** A PMM server can hold every OS node idle for up to 4 minutes today. Start OS builds and configure steps that do not depend on the docker-image node immediately.
5. **Shorten the polling intervals and bound every wait.** `sleep 5` and `sleep 6` loops in the MySQL scripts, `sleep 2` in Mongo; 1 s polls with an explicit timeout cut the configure phase without changing the resulting state. Keep the one-joiner-at-a-time galera and group replication serialization.
6. **Create containers in parallel and drop the per-node keyfile containers.** Write keyfiles from Go on the host.
7. **Drop the 2.5 GB Ansible image from the deploy path.** It is needed today for key generation, keyfiles, the playbook and the k8s tool; a small tools image is only needed for the k8s path.
8. **Drop the dnf seed and Squid.** Metadata and downloads then happen only inside image builds, where BuildKit cache mounts do the same job without per-deploy proxy edits on the nodes.

## Open questions

1. **Package freshness.** Today every deploy resolves dependencies and `ca-certificates state=latest` against live mirrors, while cache-image nodes are frozen at their build date. Is a node built from a cached image layer (same version DB row, older dependency RPMs) "identical" for the contract, given that anydbver's own cache images already behave this way? If not, what invalidation period is acceptable (anydbver uses none for cache images, 24 h for metadata)?
2. **Cache label and machine-id.** A cache-image node carries `anydbver.cache=1` and a regenerated machine-id. Should dbLaunch nodes carry that label, never carry it, or carry a dbLaunch label? The harness will see it in `docker inspect`.
3. **Base images.** Can dbLaunch pin the published `zelmar/*-sshd-systemd-0.1.23` images by digest as its base? The tag has been overwritten in place at least twice, and the Dockerfiles do not reproduce it (floating bases, `latest` yq).
4. **Missing `yq` on Debian-family nodes.** Keep it missing for fidelity, or fix it? Any role that calls `yq` on those OSes fails today.
5. **Container creation order and IPs.** anydbver assigns IPs in random node order. Is deterministic order (node0 first) acceptable? It changes which IP each node gets, but no contract item should depend on IPs.
6. **Forward references to docker-image nodes (B1) and the possible infinite loop (B2).** Reproduce anydbver's broken output, or fail fast with a clear error? Both are "additive only" if the current behaviour is a hang or a broken inventory.
7. **`playbook` command.** It re-runs everything against the stored inventory, including installs. If dbLaunch re-runs only the configure step, is a stored plan file at the same path acceptable, given that agents may read `*-ansible_hosts_run`?
8. **Progress output.** The `TASK [...]` stream, the heartbeat and the echoed `docker run … bash -c '<ansible script>'` lines cannot stay identical. Confirm the brief's proposal: keep the final success and error messages and exit codes, change progress lines.
9. **Working-directory override of roles.** anydbver uses a local checkout's roles when run from inside one. dbLaunch recipes are embedded; is a development override wanted at all?
10. **Timeouts that are not fatal (B3).** Keep "continue without the node" on a 300 s `docker run`, or fail?
