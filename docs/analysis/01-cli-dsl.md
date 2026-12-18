# 01. CLI surface, deploy DSL, validation, versions and host state

Scope: everything a user or the agent skill sees that is not "deploy a node": the command tree, flags, help, completion, the deploy DSL parser, validation and exit codes, version resolution, the `versions` command, and the state anydbver keeps on the host (config, version DB, cache, names). Reference: anydbver v0.1.58, commit `4ed34c7` (the binary reports source commit `246e964`; `4ed34c7` only adds release binaries, so source and binary agree). All paths are relative to `../anydbver`.

## 0. Method

- Code read end to end: `cmd/anydbver/anydbver.go`, `cmd/anydbver/versions.go`, the `*_test.go` files in `cmd/anydbver`, `pkg/common/*`, `pkg/runtools/runner.go`, `pkg/version_fetch`, `pkg/rpmpackages`, `pkg/debianpackages`.
- The release binary `./anydbver` (v0.1.58) was run in a sandbox: `XDG_CONFIG_HOME` and `XDG_CACHE_HOME` pointed at a scratch directory holding a copy of `anydbver_version.db`, `PROFILE=dblprobe`, and a `PATH` whose only `docker` and `k3d` are stubs that print their arguments and exit 1. Every deploy probe therefore stops at the first Docker call (the implicit destroy) if it passes validation. No container, network or file on the real host was touched.
- Parser internals (`ParseDeploymentKeyword`, `ExecuteQueries`, `resolveUnpinnedForOS`, `resolveReleasePrefixes`, `K3dClusterName`, `getNsFromString`) were exercised with a throwaway Go test injected with `go test -overlay` (nothing written to the checkout). Results are quoted below as "probe".
- Log lines are written by `log.New(os.Stdout, "", log.LstdFlags)` (`cmd/anydbver/anydbver.go:2834`), so they go to **stdout** with a `YYYY/MM/DD HH:MM:SS ` local-time prefix. In this document that prefix is shown as `<ts> ` or omitted.

## 1. Command tree

The CLI is a single cobra v1.8.1 program (`go.mod:7`) built in `main()` (`cmd/anydbver/anydbver.go:2821-3238`).

### 1.1 Global (persistent) flags

Defined on the root command, so every subcommand accepts them (`anydbver.go:3222-3226`):

| Flag | Short | Type | Default | Help text | Effect |
|---|---|---|---|---|---|
| `--provider` | `-p` | string | `""` (forced to `docker` in `PersistentPreRun`, `anydbver.go:2840-2842`) | `Container provider` | Default provider of every node. Only `docker` makes `destroy`, `list`, `namespace list`, `exec` do anything (`anydbver.go:65`, `147`, `448`, `732`). |
| `--namespace` | `-n` | string | `""` | `Namespace` | Prefix of every name (section 5.6). |
| `--memory` | `-m` | string | `""` | `Default memory amount per node` | `docker run --memory=` on OS nodes only (`anydbver.go:630-632`). |
| `--cpus` | none | string | `""` | `Default number of CPU core per node` | `--cpus=` on OS nodes (`anydbver.go:633-635`), default `cpus=` for docker-image nodes (`anydbver.go:1292-1294`) and k3d nodes (`anydbver.go:2289-2293`). |
| `--verbose` | none | bool | `false` | `Verbose ansible output` | Adds `-vvv` to `ansible-playbook` (`anydbver.go:1604-1606`). |
| `--version` | `-v` | bool | | `version for anydbver` | cobra built-in, from `Version:` (`anydbver.go:2861`). |
| `--help` | `-h` | bool | | `help for <cmd>` | cobra built-in. |

`--version` prints `anydbver version ` (with a trailing space, cobra's template `{{.Name}} version {{.Version}}`) followed by the multi-line `Version` string `\nVersion: v0.1.58\nBuild: <date> using go1.22.2\nCommit: <sha>` (`anydbver.go:2861`). `printVersion()` (`anydbver.go:2546-2551`) is dead code.

### 1.2 PersistentPreRun (runs before every command that has a `Run`)

`anydbver.go:2839-2860`:

1. Forces `provider=docker` when empty.
2. Calls `GetDatabasePath`, which **creates the config file if missing and downloads the version DB from GitHub if missing** (section 5.3). So even `anydbver versions` or `anydbver completion bash` can hit the network on a fresh host.
3. Reads `select version from general_version where program='anydbver' order by version desc LIMIT 1` (`anydbver.go:901`). The order is a text sort, so `0.1.9` sorts above `0.1.58`.
4. If DB version < binary version (both via `versionLess`, `anydbver.go:865-892`): prints `Version database update is available for <dbpath> . Run anydbver update to see latest versions` (Println, note the space before the dot) (`anydbver.go:2851`).
5. If binary version < DB version: prints `anydbver <dbVer> is available, this binary is <binVer>. Keywords added after <binVer> will not deploy until you download the latest release from https://github.com/zelmario/anydbver/releases` (`anydbver.go:2858`).
6. Both checks are skipped when the binary version is `dev` or `unknown`.

Help (`-h`) does not trigger `PersistentPreRun`. The hidden cobra `__complete` command does, so a version warning is written into completion output (stdout).

### 1.3 Commands

| Command | Use string | Args validator | Flags (long, short, default, help) | Code |
|---|---|---|---|---|
| `deploy` | `deploy` | none (any) | `--keep` bool false `do not remove existing containers and network` | `anydbver.go:3019-3055` |
| `destroy` | `destroy` | none (any, **ignored**) | `--remove-cache` bool false `Also remove anydbver-cache images and the package download cache` | `anydbver.go:2913-2925` |
| `list` | `list` | none | none | `anydbver.go:2992-2998`, added to root at `3228` |
| `container` | `container` | | | `anydbver.go:2988-2991` |
| `container list` | `list` | none | none (same object as `list`) | `anydbver.go:3230` |
| `container create` | `create [name]` | ExactArgs(1) | `--os`/`-o` string `""` `Operating system of the container`; `--expose` string `""` `Expose port, docker -p`; `--privileged` bool true `Whether the container should be privileged` | `anydbver.go:2999-3017` |
| `namespace` | `namespace` | | | `anydbver.go:2863-2866` |
| `namespace create` | `create [name]` | ExactArgs(1) | `--os`/`-o` string `""` `Operating system of containers: node0=osver,node1=osver...`; `--privileged` string `""` `Whether the container should be privileged: node0=true,node1=true...` | `anydbver.go:2867-2897`, `2975-2976` |
| `namespace list` | `list` | none | none | `anydbver.go:2898-2904` |
| `namespace delete` | `delete` | ExactArgs(1) | none | `anydbver.go:2905-2912` |
| `exec` | `exec` | none | none | `anydbver.go:3060-3066` |
| `shell` | `shell` | none | none | `anydbver.go:3096-3102` |
| `update` | `update` | none | none | `anydbver.go:2926-2940` |
| `versions` | `versions [software]` | none | `--os`/`-o` string `""` `Only versions available for this OS (e.g. el9, jammy)`; `--arch`/`-a` string `""` `Only versions available for this arch (x86_64, aarch64)`; `--latest` bool `Show only the newest version per major series`; `--all` bool `Show raw package versions with os/arch availability`; `--json` bool `Output as JSON` | `anydbver.go:3070-3094` |
| `test` | `test` | ExactArgs(1) | `--skip-os` string `""` `Skip tests with specific OS`; `--registry-cache` string `""` `Add a docker registry mirror to all k3d calls` | `anydbver.go:2958-2973` |
| `playbook` | `playbook` | none | none | `anydbver.go:2950-2956` |
| `everest` | `everest` | none | `--nodes` int 3 `Number of k3d nodes`; `--version` string `latest` `Percona Everest version` | `anydbver.go:3106-3122` |
| `chaos` (hidden) | `chaos` | | | `anydbver.go:3124-3220` |
| `chaos link` | `link [nodeA] [nodeB] [delay=100ms] [jitter=20ms] [loss=5%]` | MinimumNArgs(2) | `--ttl` int 3600 | `anydbver.go:3129-3144` |
| `chaos partition` | `partition [nodeA] [nodeB]` | ExactArgs(2) | `--ttl` int 3600 | `anydbver.go:3145-3156` |
| `chaos measure` | `measure [nodeA] [nodeB]` | ExactArgs(2) | none | `anydbver.go:3200-3209` |
| `chaos pause/unpause/kill/start` | `<action> [node]` | ExactArgs(1) | none | `anydbver.go:3157-3168`, `3213-3216` |
| `chaos ui` | `ui` | none | `--port` int 8080, `--ttl` int 3600, `--flux` int 0 | `anydbver.go:3169-3181` |
| `chaos clear`, `chaos status` | | none | none | `anydbver.go:3182-3199` |
| `cache-build` (hidden) | `cache-build` | ExactArgs(1) | none | `anydbver.go:2941-2949` |
| `completion bash/zsh/fish/powershell` | cobra default | | `--no-descriptions` | cobra |
| `help` | cobra default | | | cobra |

Notes on the surface:

- `list` and `container list` are the **same `*cobra.Command`** added to two parents (`anydbver.go:3228`, `3230`). cobra keeps the last parent, so `anydbver list --help` prints `Usage:\n  anydbver container list [flags]` (verified, Appendix A).
- `deploy`, `exec`, `destroy`, `shell`, `update`, `versions`, `list` accept any number of positional arguments (no `Args`). `destroy ns1` silently ignores `ns1` and destroys the namespace given by `-n` (default namespace when absent). Verified: the stubbed docker received `ps -a --filter network=dblprobe-anydbver`.
- `namespace create` reads a flag `expose` that is never defined (`anydbver.go:2874`); `GetString` returns an error that is ignored, so the value is always `""`.
- `namespace create <ns>` without `--os` builds no container list and therefore **does not even create the network** (`anydbver.go:2881`, `565-582`); it exits 0 and does nothing.
- `container create` never creates the network; it fails if the namespace network does not exist.
- `update` takes an optional argument that is a **program name looked up in `download_sites`**, not a URL (`anydbver.go:2931-2934`, `pkg/version_fetch/version_fetch.go:13-40`, `267`). The help text says the DB comes from `.../blob/master/anydbver_version.sql`, while the code downloads `https://github.com/zelmario/anydbver/raw/master/anydbver_version.sql` (`pkg/common/profile.go:22`).
- Hidden commands: `chaos`, `cache-build`, plus cobra's `__complete` and `__completeNoDesc`.

### 1.4 cobra error behaviour

Every cobra error (unknown command, unknown flag, wrong arg count, missing flag value) is printed twice: cobra writes `Error: <msg>` plus the usage (or `Run 'anydbver --help' for usage.` for unknown commands) to **stderr**, then `main` prints `<msg>` to **stdout** and exits 1 (`anydbver.go:3234-3237`). Verified for `test`, `nosuchcmd`, `deploy --bogus`, `namespace delete`, `versions --os`.

Flags are interspersed with DSL tokens (`anydbver deploy pg -n ns1 node1 pg` works). A command passed to `exec` that has dash options must follow `--`: `exec node1 ls -l` fails with `Error: unknown shorthand flag: 'l' in -l`, `exec node1 -- ls -l` works (pflag consumes `--`).

### 1.5 Shell completion

- `completion <shell>` is cobra's generated script (names embed `anydbver`).
- Only `deploy` has a `ValidArgsFunction` (`anydbver.go:3048-3053`). It completes **only the first positional argument** (returns nothing once `len(args) != 0`) with directives `NoFileComp|NoSpace`.
- `fetchDeployCompletions` (`anydbver.go:1453-1504`):
  - Redirects the logger to `/tmp/anydbver.log` (opened `O_APPEND`, mode 0666), and calls `log.Fatalf` if that file cannot be opened (`anydbver.go:1463-1468`).
  - Default candidates: `select distinct keyword from (keyword_aliases.keyword ∪ keyword_aliases.alias ∪ ansible_arguments.cmd ∪ k8s_arguments.cmd) order by keyword` (`anydbver.go:1470`). `os`, `provider`, `coroot-*`, `pmm-server` only appear when they are an alias target.
  - When the word ends with `:`, it lists `<word><subcmd>` (or `<subcmd>=<version_filter>` when the filter is not `%`) from `ansible_arguments` **only, and only when the typed keyword is an alias** (`cmd=(select keyword from keyword_aliases where alias='<kw>')`, `anydbver.go:1474-1477`). `ps:` completes, `percona-server:` and `k3d:` complete nothing. Duplicated subcmds are listed twice (probe: `ps:group-replication` and `ps:nogtid` twice).
  - The query is built with `fmt.Sprintf`, so a `'` in the word breaks it (no completion).
  - Other commands get cobra's default (file completion).

## 2. The deploy DSL

`deploy` receives the shell-split tokens. Processing order in `deployCmd.Run` (`anydbver.go:3022-3047`):

1. `deploy help ...` short-circuits (section 6) and exits 0.
2. `validateDeployKeywords` (exit 6), `validateDeployOptions` (exit 8), `validateDeployVersions` (exit 7).
3. `resolveReleasePrefixes`, then `resolveUnpinnedForOS` rewrite tokens.
4. Unless `--keep`: `deleteNamespace` (the implicit destroy). With `--keep`, only the inventory file is removed (`anydbver.go:3044`).
5. `deployHosts`.

### 2.1 Node splitting

`deployHosts` (`anydbver.go:2295-2347`):

- Any token with prefix `node` (`strings.HasPrefix(arg, "node")`) starts a new node named by the **whole token**. Tokens before the first `nodeX` belong to `node0`.
- `default` is **not** a node separator: `deploy default pg` fails validation with exit 6 (`unknown deploy keyword "default"`, verified). `default` is only accepted as a value that refers to node0 (`master=default`, `ldap-master:default`), rewritten at `anydbver.go:1408-1424`. The test runner also rewrites the text `default` to `node0` in test commands (`anydbver.go:216`, `248`).
- The OS map is a string `node0=el8,node1=el8,...` built as tokens arrive (`anydbver.go:2298`, `2306-2312`). If the first token is a node token, `node0=el8` is replaced, so `deploy node1 pg` creates no node0. With no tokens at all, `deploy` still creates an empty el8 `node0` (initial value `node0=el8`).
- Repeating a node token (`pg node0 ps`) merges keywords into one node (map of slices, `anydbver.go:2316-2320`).
- Only nodes whose suffix parses as an integer are deployed (`anydbver.go:2390-2398`, loop at `2419-2423`), and the deployed name is rebuilt as `fmt.Sprintf("node%d", k)`. Consequences: `node1x` and `nodes` get a container (they are in the OS map) but their keywords are never deployed; `node01` gets a container named `node01` while its keywords are looked up under `node1` (empty). Validation skips every `node*` token (`anydbver.go:2121`, `2207`), so none of this is reported.
- Container creation order comes from `range` over a Go map (`anydbver.go:2351`, `2383`), so it is **random per run**. Docker assigns IPs in creation order, so node IPs are not stable across runs. Keyword deployment (`deployHost`) runs in ascending node number.

### 2.2 Per-token classification in `deployHosts`

For each non-node token, `ParseDeploymentKeyword` runs and the first matching branch applies (`anydbver.go:2321-2345`, an `else if` chain):

| Condition | Effect |
|---|---|
| `Cmd == "os"` | Replace the OS of the **last entry in the OS string** with the raw value after `os:` (regex `=[^=]+$`, `anydbver.go:2297`, `2323-2324`). |
| arg has `docker-image` | Node provider `docker-image`; strip `=<os>` from the last OS entry (`anydbver.go:2325-2327`). |
| arg has `expose` | `expose_ports[node] = value` (last one wins) (`anydbver.go:2328-2329`). Not reached when the same token also has `docker-image`. |
| `Cmd == "k3d"` | Provider `kubectl`, strip OS, apply `--cpus` default, and **create the k3d cluster right now**, during parsing, before SSH keys, network or any OS container (`anydbver.go:2330-2334`). |
| `arg == "provider:kubectl"` (exact string) | Provider `kubectl`, strip OS (`anydbver.go:2335-2337`). `provider:kubectl,x` or any other `provider:` value does nothing. |
| `Cmd` ends with `-operator` and node is not yet kubectl | Provider `kubectl`, strip OS, and create a default k3d cluster for this node (`anydbver.go:2338-2345`). Aliases resolve first, so `k8s-pg` triggers it. |

Pitfalls of the string-based OS map: because docker-image removes `=<os>` from the last entry, a later `os:` or a second docker-image keyword on the same node matches across the previous entry. Example: `pg node1 mysql:docker-image os:el9` turns `node0=el8,node1` into `node0=el9`, so node0 becomes el9. The OS value is used raw for the image (`GetDockerImageName`), with unknown names (including `EL9`, `centos8`) silently falling back to the el8 image (`pkg/common/images.go:76-79`), while validation lower-cases it (`versions.go:570`).

### 2.3 Token grammar: `ParseDeploymentKeyword`

`anydbver.go:974-1037`:

1. **Comma form normalisation** (`normalizeKeywordOptions`, `anydbver.go:963-972`): if the token has a `,` and no `:` before it, the first `,` becomes `:`. `k3d,cpus=2` → `k3d:cpus=2`; `pg,wal=logical,master=node0` → `pg:wal=logical,master=node0`; `pmm-client:3.7.0-7,server=node0:8443` unchanged (`deploy_args_test.go:5-21`).
2. Split once on `:` → keyword and rest.
3. **Keyword alias**: `SELECT keyword FROM keyword_aliases WHERE alias = ? ORDER BY 1 LIMIT 1` (`anydbver.go:933`). Case-sensitive (`PG` is not `pg`). 28 aliases, all distinct.
4. **Node-list keywords** keep the whole rest as `version`, with no comma split and no option parsing: `mongos-shard`, `mongos-cfg`, `haproxy-pg`, `haproxy-patroni`, `haproxy-galera`, `pgbouncer` (`anydbver.go:988-994`).
5. Otherwise split the rest on `,`. For the **first** element: if `IsDeploymentVersion` is true it is the version, else `version="latest"`. Then **every** element, including the first, is split on the first `=`; the key goes through `subcmd_aliases` (`primary` → `master`, global, not per keyword, `anydbver.go:1006`), and is stored as `key=value` or `key=""` (flag). So the version token is also stored as a flag key (`"17"=""`), later ignored by validation (`anydbver.go:2222-2230`). Later duplicates win (`master=node0,master=node1` → `node1`).
6. `IsDeploymentVersion(s)` (`anydbver.go:836-860`): false if it contains `=`; true if it starts with `node` or equals `default`; after stripping one leading `v`, true if it starts with `main` or a digit. `latest` is **not** a version: `pg:latest` yields `version=latest` plus a flag `latest`.
7. `coroot-server` and `pmm-server` get `docker-image=""` added when absent (`anydbver.go:1027-1031`).

Probe results (selection):

| Token | Cmd | Args |
|---|---|---|
| `pg` / `pg:` | `postgresql` | `""=""`, `version=latest` |
| `pg:17.5,wal=logical,primary=node0` | `postgresql` | `17.5=""`, `master=node0`, `version=17.5`, `wal=logical` |
| `pg:master=default` | `postgresql` | `master=default`, `version=latest` |
| `ldap-master:default` | `ldap-master` | `default=""`, `version=default` |
| `os:el9` | `os` | `el9=""`, `version=latest` |
| `k3d:nodes=2` | `k3d` | `nodes=2`, `version=latest` |
| `haproxy-pg:node1,node2,node3` | `haproxy-pg` | `version=node1,node2,node3` |
| `pmm:3.3.1,port=12443` | `pmm-server` | `3.3.1=""`, `docker-image=""`, `port=12443`, `version=3.3.1` |
| `pmm:docker-image=perconalab/pmm-server:dev-latest,port=12443` | `pmm-server` | `docker-image=perconalab/pmm-server:dev-latest`, `port=12443`, `version=latest` |
| `pg:17,a=b=c` | `postgresql` | `a=b=c`, ... |
| `pg:17,,x` | `postgresql` | `""=""`, `x=""`, ... |
| `PG:17` | `PG` | (rejected by validation, exit 6) |

### 2.4 From token to Ansible or k8s arguments: `ExecuteQueries`

`anydbver.go:769-829`. Each keyword's args are inserted into a temp table `provided_subcmd(subcmd, val)`, then:

```sql
SELECT aa.arg || CASE COALESCE(NULLIF(ps.val,''),aa.arg_default) WHEN '' THEN ''
       ELSE "='" || COALESCE(NULLIF(ps.val,''),aa.arg_default) || "'" END
FROM <table> aa LEFT JOIN provided_subcmd ps ON aa.subcmd = ps.subcmd
WHERE aa.cmd=? AND (always_add OR aa.subcmd = ps.subcmd)
  AND ((ps.val is not null AND ps.val LIKE aa.version_filter) or ? LIKE aa.version_filter)
GROUP BY arg HAVING orderno = max(orderno)
```

with `?` = canonical keyword and `values["version"]`. Rules that follow:

- A row is emitted when `always_add` is set or the user passed the option. A user value beats the default; an empty value (flag) falls back to `arg_default`; if both are empty only the bare `arg` is emitted (k8s `--standby`).
- `version_filter` is a `LIKE` pattern matched against the **option's own value** or the keyword version. Consequence, verified by probe: `psmdb:8.0,role=shard` emits `extra_mongo_shardsrv='shard'`, not `'1'` (the user value wins over the `1` default). PARITY_SEED's `role [shard] → extra_mongo_shardsrv = 1` is wrong about the emitted value.
- Several rows for one `arg`: the highest `orderno` among the rows that passed wins (`pxc:5.7` → `extra_db_opts_file='mysql/pxc5657.cnf'`).
- Output order is the `GROUP BY arg` order, alphabetical in practice; joined with one space. `handleDeploymentKeywordParsed` logs the line to stdout (`anydbver.go:1128`).
- Options with no row are dropped silently by this query; that is why `validateDeployOptions` exists.
- Keywords that have no row in the table (k3d, `os`, `provider`, a non-k8s keyword on a kubectl node) produce an empty string with no error (probe: `K8S "pg" -> ""`).

### 2.5 `nodeN` references

Only on the `docker` provider path, after the inventory line is built (`anydbver.go:1345-1426`), in this order:

1. Node-list values: for `extra_mongos_shard|extra_mongos_cfg|extra_haproxy_pg|extra_haproxy_patroni|extra_pgbouncer|extra_patroni_standby`, each `node[0-9]+` inside the quotes is replaced by the container IP, one per loop iteration until nothing changes (`anydbver.go:1347-1366`). **`extra_haproxy_galera` is not in the list**, so `haproxy-galera:node1,node2` reaches Ansible with node names.
2. `extra_pmm_url='nodeN[:port]'` → `https://admin:<urlenc verysecretpassword1^>@<ip><port>`; with no port, the port is `:8443` if the PMM container publishes a port string containing `8443`, else `:443` if it contains `443`, else empty (`anydbver.go:117-137`, `1368-1386`).
3. `extra_minio_url|extra_pbm_s3_url='nodeN[/bucket]'` → `https://UIdgE4sXPBTcBB4eEawU:7UdlDzBF769dbIOMVILV@<container name>:9000/bucket` (container DNS name, not IP) (`anydbver.go:1388-1406`).
4. Any remaining value that is exactly `nodeN` or `default` → IP of that node (`default` → node0) (`anydbver.go:1408-1424`).
5. `quoteDecimalInventoryValues`: a value matching `^[0-9]+\.[0-9]+$` becomes `="'x.y'"` so Ansible keeps it a string (`anydbver.go:1649-1658`, `inventory_quote_test.go`).

IP lookup failures print `Error getting node ip: <err>` and substitute an empty string; references to non-existent nodes are never validated. `master=<self>` on the docker path prints `A master can't lead itself: <node>: <arg>` and drops `master` (`anydbver.go:1337-1340`).

### 2.6 Providers per node

- `docker` (default): inventory line appended to the namespace inventory file and later run by Ansible (`anydbver.go:1322-1433`).
- `docker-image`: each token must carry `docker-image`; `coroot-client` is skipped; any other token (including `os:...`) exits **5** with `Can't mix docker-image items with non-docker. Please keep only a single docker-image command per node.\n Problem with node <node> and definition <args>` (`anydbver.go:1281-1300`). This is checked **during the deploy, after the implicit destroy** and after earlier nodes were created, not in the validation phase. `minio:docker-image os:el9` and `pmm pmm-client` (pmm forces docker-image) pass validation and then exit 5.
- `kubectl`: every token is resolved against `k8s_arguments` twice; tokens without `--version` form the base args, then `run_k8s_operator.py` runs once with the base args and once per `--version` token (`anydbver.go:1301-1320`).
- `--cpus` becomes the default `cpus=` of docker-image keywords (`anydbver.go:1290-1294`).

### 2.7 Options read in Go, not in tables

`goDeployOptions` (`anydbver.go:2155-2159`): every keyword accepts `version` and `expose`; `k3d` accepts `nodes`, `storage-path`, `host-alias`, `ingress-type`, `ingress`, `registry-cache`, `cpus`; `coroot-client` accepts `server`, `user`, `password`, `port`. `cpus` is therefore **rejected** (exit 8) on OS-node keywords (`ps:8.4,cpus=2`, verified) and accepted anywhere `docker-image` is present (validation is skipped there).

k3d option semantics (`anydbver.go:1681-1774`): image `rancher/k3s:<version>` (`latest` when unpinned); agents = `nodes-1` if that is > 0, else 2; `host-alias` with `|` turned into `,`; `ingress-type` other than `traefik` disables traefik and maps `ingress` port on the load balancer; `registry-cache` writes `$cache/registry-mirror.yaml` (shared by all clusters); `cpus` must parse as a positive float or the deploy dies with `k3d: cpus=<v> is not a positive number of CPUs, for example cpus=2 or cpus=1.5` (exit 1, after the cluster was created).

## 3. Validation and exit codes

### 3.1 Order

All three validators run before `deleteNamespace` (`anydbver.go:3032-3036`). They print with the logger (stdout, timestamped).

1. **Keywords** (`validateDeployKeywords`, `anydbver.go:2116-2151`). Known set: `os`, `provider`, plus `keyword_aliases.keyword ∪ keyword_aliases.alias ∪ ansible_arguments.cmd ∪ k8s_arguments.cmd` (`anydbver.go:1919-1945`). Skips `node*` tokens and blank tokens. The keyword is the text before the first `:` and then before the first `,`. **All** unknown tokens are reported, in argument order:
   ```
   Error: unknown deploy keyword "<kw>" (in "<arg>") - it is not a known product, alias or option. It would be silently ignored, leaving a broken deployment.
     Hint: clustering is expressed with comma-separated options ON a product item, not as a separate token.
           e.g. cluster join: 'pxc:latest,master=node0,galera'  (not 'galera-master:node0')
   ```
   The two hint lines appear when the keyword contains `master`, `galera` or `replica`; otherwise `  Did you mean "<kw>"?` when a suggestion exists. Then `Run 'anydbver deploy help keywords' to list valid keywords.` and exit **6**.
2. **Options** (`validateDeployOptions`, `anydbver.go:2261-2285`). First every token containing `'` (not `node*`):
   `Error: "<arg>" contains a single quote ('). Option values are passed to Ansible and shell commands in single quotes, so they can't contain one.`
   Then unknown options (`anydbver.go:2203-2259`): tokens with `docker-image` are skipped; keywords not in the option map (`os`, `provider`, aliases-only keywords like `pmm-server`) are skipped; node-list keywords only carry `version`. Per token, bad options sorted, each
   `Error: unknown option "<opt>" for <canonical kw> (in "<arg>"). It would be silently ignored.` plus ` Did you mean "<opt>"?` when found, then `  Valid options for <kw>: <sorted list, without version and expose>`. Option aliases are applied before the check, so `k8s-pg:2.4.1,primary=node0` reports `unknown option "master"`. Exit **8** if any line was produced.
3. **Versions** (`validateDeployVersions`, `anydbver.go:1964-2056`), first failure only, exit **7**. Details in 4.4.

Not validated before the destroy: docker-image mixing (exit 5 later), references to missing nodes, unknown OS names, `provider:` values, non-k8s keywords on k3d nodes, `percona-proxysql`/`percona-orchestrator` versions (4.4), malformed node tokens (2.1).

### 3.2 "Did you mean"

`closestKeyword` (`anydbver.go:2099-2110`) uses byte-wise Levenshtein (`anydbver.go:2060-2095`) and keeps a candidate when its distance is strictly lower than the best so far, starting at 4 (so distance at most 3). Candidates come from a Go map, so **ties are broken by random map iteration order**. Measured: 12 runs of `deploy bar xyzzy` suggested `barman`, `k3d`, `ldap`, `nfs`, `os`, `pbm`, `pg`, `pmm`, `pxc` for `bar` across runs. The same applies to option suggestions. Exact reproduction is impossible without copying the map-iteration randomness; see Open questions.

### 3.3 Exit codes

Constants in `pkg/runtools/runner.go:19-28`.

| Code | Constant | Where it is produced |
|---|---|---|
| 0 | | Normal end; `deploy help` (`anydbver.go:3026`); `exec` when the docker command succeeds (`anydbver.go:765`). Many failures also end with 0: `update` download failure (`profile.go:150-151`), `versions` unknown software or DB error (`versions.go:251-257`, `278-281`, `334-337`), `list`/`namespace list` docker errors other than permission denied, `test` deploy failures, k8s/`exec` on a non-docker provider. |
| 1 | (none) | cobra errors (`anydbver.go:3234-3237`); every `log.Fatal*`/`logger.Fatal*` (list in 3.4); `RunFatal` on an unignored failure (`runner.go:106`); interactive base-container failure (`profile.go:341-344`). |
| 2 | `ANYDBVER_ERROR_NOT_CONFIGURED` | `HandleDockerProblem` when the docker error contains `permission denied while trying to connect`, message `The user is not allowed to run docker command, https://docs.docker.com/engine/install/linux-postinstall/` (`runner.go:63-68`); called from `listContainers` (`anydbver.go:75`), `listNamespaces` (`157`), `findK3dClusters` (`180`, so also `destroy` and `deploy`). |
| 3 | `ANYDBVER_ERROR_BACKEND_PROBLEM` | **Never used** in Go. The Ansible container's own `exit 3` for an empty inventory (`anydbver.go:1597`) surfaces as 4. |
| 4 | `ANYDBVER_ANSIBLE_PROBLEM` | `runPlaybook` (`anydbver.go:1534`), `runOperatorTool` (`1192`), `shellExec` (`711`). |
| 5 | `ANYDBVER_DOCKER_IMAGE_MIXED_WITH_ANSIBLE` | `deployHost` (`anydbver.go:1298`), after destroy. |
| 6 | `ANYDBVER_UNKNOWN_KEYWORD` | `anydbver.go:2150`. |
| 7 | `ANYDBVER_UNKNOWN_VERSION` | `anydbver.go:2029` (wrong OS), `2054` (missing or wrong arch). |
| 8 | `ANYDBVER_UNKNOWN_OPTION` | `anydbver.go:2284`. |
| n | | `exec` passes through the exit code of `docker exec` (`anydbver.go:758-761`). |

### 3.4 Exit-1 fatals in this area

`anydbver.go:472` (`Can't list anydbver containers to delete: ...`), `1125` (query error), `1465` (completion log), `1695`, `1768` (k3d create), `1782` (k3d cpus), `1816`, `1831` (everest prerequisites), `3136-3206` (chaos, `chaos: <err>`), `754`, `762` (exec start/wait), `pkg/common/profile.go:156` (`Copy anydbver_version.db to<path>`, no space because `log.Fatal` joins two strings without one), `pkg/runtools/runner.go:106` (`<errMsg> '<command line>'`). Others belong to other areas: `cacheimage.go:227,231`, `chaos_web.go:588,592,650`, `pkg/unmodified_docker/pmm.go:80`.

## 4. Version resolution

### 4.1 Release prefixes (`resolveReleasePrefixes`, `versions.go:663-732`)

Only `percona-proxysql` and `percona-orchestrator` (map at `versions.go:667-670`). For a pinned version `v` that is not an exact row of `general_version` (program = keyword), pick the newest row (`releaseLess`, `versions.go:628-661`) whose version starts with `v.` or `v-`, filtered by node OS (canonicalised; empty `os` rows match) and host arch. The token's first element is replaced and `<kw> <v> resolves to <best>` is logged. Probe: `percona-proxysql:2` → `2.7.3-1.2` (el8), `2.6.5-1.1` (el7); `percona-orchestrator:3.2` → `3.2.6-22`; unpinned or `,`-form tokens unchanged.

### 4.2 Unpinned on the node OS (`resolveUnpinnedForOS`, `versions.go:739-807`)

For a token with no version or `latest`, not docker-image, whose keyword maps to a `version_sources` row with a per-product table, and whose node OS canonicalises to a known value:

1. Default series = newest `lts` row of `version_series`, else newest `ga` (`versionLess`).
2. If the default is available on that OS/arch (`availableOn`: prefix `series.`, else `series`, `versions.go:820-826`), leave the token alone.
3. Otherwise pick the newest `lts` series available on the OS, else the newest `ga`, rewrite the token with `pinKeywordVersion` and log `<kw>: no version given, deploying <s> (newest <LTS|GA> series on <os>, <default> has no <os> build)`.

Probe on the current DB: `pg` on el8 → `pg:18`; on el7 → `pg:15`; on el9 unchanged (19 has el9).

**Bug:** `pinKeywordVersion` (`versions.go:852-863`) only understands the `:` form. A comma-form token gets the version appended after a new colon: probe `pg,clustercheck` → `pg,clustercheck:18` and `pg,master=node0` → `pg,master=node0:18`. The parser then normalises to `pg:clustercheck:18`, takes `clustercheck:18` as a flag and `latest` as the version: the option is lost (a replica becomes a standalone primary) and the version falls back to the OS-blind default (19, which has no el8 build). This only fires when the default series is missing on the node OS (today: pg/ppg on el7/el8).

### 4.3 Default series at query time (`resolveUnpinnedVersion`, `anydbver.go:1058-1117`)

Run for every keyword before `ExecuteQueries`. If version is absent or `latest`, it is replaced by the `defaultSeries` (same lts-then-ga rule, **no OS filter**, `anydbver.go:1064`); the log line `<kw>: no version given, deploying <s> (newest <LTS|GA> series)` is printed once per keyword per process. Without series rows, the `version` key is deleted so the table default applies; for `k8s_arguments` only, `<kw>: no version given, deploying <default> (default)` is printed when the `VERSION` row default looks like a version. Current DB defaults (probe): percona-server 9.7, postgresql 19, percona-postgresql 19, percona-server-mongodb 8.0, mongodb 9.0, mysql 9.7, mariadb 12.3, percona-xtradb-cluster 8.4, clickhouse 26.8, pmm-client 3, percona-backup-mongodb 2, percona-search-mongodb **1.79** (PARITY_SEED says 1.70; the DB now has a 1.79 `ga` row).

The `version_series` table and therefore every default comes from the DB, so `update` changes what an unpinned deploy installs.

### 4.4 Version validation (`validateDeployVersions`)

- Sources: `version_sources` rows indexed by `keyword` and by `ResolveAlias(keyword)` (`anydbver.go:1971-1979`). `proxysql` and `orchestrator` are not aliases of `percona-proxysql`/`percona-orchestrator`, so those keywords are **never version-checked** (verified: `percona-proxysql:9.9` passes). Keywords without a source (patroni, k3d, minio, ...) are not checked either.
- Skipped when version is `""` or `latest`, or the token has `docker-image`.
- Existence: `SELECT 1 FROM <table> WHERE version LIKE '<v>%'` (plus `program`/`name` filters for `general_version`/`k8s_operators_version`), then the same with `arch = <host arch> OR arch = '' OR arch IS NULL` when the table has an `arch` column (`versions.go:472-520`). Host arch: `aarch64` when `GOARCH=arm64`, else `x86_64` (`versions.go:460-465`). `docker_hub` sources always pass.
- Per-OS check only for per-product tables and known OSes (`canonicalDeployOS`, `versions.go:569-585`: `""`/`el8`, `el7`, `el9`, `el10`, `focal`/`20.04`/`ubuntu-20.04`/`ubuntu20.04`, `jammy`/`22.04`/..., `noble`/`24.04`/..., `bookworm`/`debian-12`; SLES and anything else return `""` and skip). OS of a node = last `os:` token of that node, wherever it appears in the node.
- Messages (verified):
  ```
  Error: PostgreSQL 19 is not available for el8/x86_64 (from "pg:19" on node0).
    Available on: bookworm, el10, el9, jammy, noble. Add os:<name> to the node, e.g. 'node0 os:el9 pg:19'.
    Run 'anydbver versions pg --os el8' for the versions el8 has.
  ```
  ```
  Error: Percona Server for MySQL 7.1 is not in the version database (from "ps:7.1").
    Available: 9.7.4, 9.7.2, 9.7.1, 8.4.13, 8.4.11, 8.4.10, 8.4.8, 8.4.7
    Run 'anydbver versions ps' for the full list, or 'anydbver update' to refresh it.
  ```
  and for an arch miss: `Error: <name> <v> has no <arch> packages in the version database (from "<arg>").`, then `  Available for <arch>: <8 newest>` or `  No <arch> build of <name> is in the database.`, then `  Run 'anydbver versions <kw> --arch <arch>' for the full list, or 'anydbver update' to refresh it.`
- The suggested OS (`suggestDeployOS`, `versions.go:614-623`) prefers el9, el10, el8, noble, jammy, bookworm, focal, el7.
- `k8s-pg:main` is rejected (no `main` row) although `IsDeploymentVersion` accepts `main`.

### 4.5 `versions` command (`versions.go:246-446`)

- Sources: `version_sources ORDER BY orderno` (24 rows). Empty table: `No version sources found. Try: anydbver update`.
- Selector `[software]`: exact case-insensitive match on `keyword`, else the first source (by `orderno`) whose keyword or display name contains the lower-cased text. `versions mongo` → psmdb, `versions sql` → pg, `versions percona-server` → `Unknown software "percona-server". Run 'anydbver versions' to see available keywords.` (logger, exit 0). Deploy aliases are not accepted here, and the `tip:` lines print `proxysql:<v>` and `orchestrator:<v>`, which are **not valid deploy keywords** (exit 6 when used).
- Rows: per-product tables `SELECT version, os, arch FROM <table>` without ORDER BY; `general_version WHERE program=?`; `k8s_operators_version WHERE name=?` (os/arch empty); `docker_hub` = live `GET https://hub.docker.com/v2/repositories/<repo>/tags/?page_size=100&ordering=last_updated`, up to 4 pages, 8 s timeout, tags starting with a digit, arch mapped `amd64`→`x86_64`, `arm64`→`aarch64` (`versions.go:133-181`). PMM Server counts therefore depend on the network and on time; on failure the overview shows `0` and `(unavailable)`.
- Filtering: `--os`/`--arch` exact string match, rows with empty os/arch always pass. `strip_build=1` sources drop everything after the first `-`. Dedupe, sort newest first with `releaseLess` (non-stable `sort.Slice`; versions such as `18~beta3` parse as 0 in their first component).
- Overview (no selector): tabwriter (minwidth 0, tabwidth 2, padding 2, space) with header `SOFTWARE  KEYWORD  VERSIONS  LATEST`, then a blank line and `Run 'anydbver versions <keyword>' for the full list (e.g. anydbver versions pg).`. `--json`: indented array of `{keyword, display_name, count, latest}`. `--latest` and `--all` are ignored in the overview.
- Detail: header `<Display> (<kw>) <U+2014> <n> versions[ os=<os>][ arch=<arch>]` (the separator is the Unicode em dash character, written here as `<U+2014>`). `strip_build` sources: one tabwritten line per major (`  <major>\t<v>  <v> ...`) then `\ntip: deploy with  <kw>:<newest major>  (anydbver picks the newest build for your OS/arch)` (or `(image tag pulled from Docker Hub: <repo>)`). Other sources: one `  <v>` per line then `\ntip: deploy with  <kw>:<newest>`. Zero versions: header only. `--latest` keeps the first version per major (`majorOf` = leading digits). `--json`: `{keyword, display_name, versions}`, `versions` is `null` when empty.
- `--all` (wins over `--latest`): raw version strings sorted with `versionLess` only, each with sorted `os/arch` platforms; text header `<Display> (<kw>) <U+2014> <n> package versions`; JSON array of `{version, platforms}` or `null`.

## 5. Host state

### 5.1 Config file (`GetConfigPath`, `pkg/common/profile.go:53-94`)

1. If `./.anydbver` exists (any type) in the **current directory**, it is the config.
2. Else `$XDG_CONFIG_HOME/anydbver/config`, with `$HOME/.config` when `XDG_CONFIG_HOME` is empty. If missing it is created with the single line `PROVIDER=docker` (directory 0777 before umask, file 0644). `PROVIDER` is never read.
3. The absolute path is returned; every other location derives from its directory.

`GetUser` (`profile.go:241-276`): first line whose key is exactly `PROFILE` or `LXD_PROFILE` (split on the first `=`), value trimmed of spaces and of `"`/`'` quotes. Empty or absent → `$USER` → literal `anydbver`. The config file is reopened and rescanned on every name computation.

### 5.2 `secret/` and SSH keys

`<config dir>/secret` (`profile.go:30`). Created on deploy (`CreateSshKeysForContainers`, `profile.go:29-51`, called at `anydbver.go:2348`) and, when `id_rsa.pub` is missing, filled by running `ssh-keygen -t rsa -f id_rsa -P ''` in a throwaway container `<ns>-<user>-keygen` of the Ansible image. Mounted at `/vagrant/secret` in every OS node, the Ansible container, `shell` and operator runs. MongoDB keyfiles `<rs>-keyfile` and `<rs>-keyfile-docker` also live there (`pkg/unmodified_docker/percona-server-mongodb.go:32`, `74-77`).

### 5.3 Version DB and `update`

- Path: `<config dir>/anydbver_version.db` (`profile.go:163-171`). With `./.anydbver`, the DB and `secret/` are in the current directory.
- Missing DB: downloaded on first use from `https://github.com/zelmario/anydbver/raw/master/anydbver_version.sql` into `os.CreateTemp("", "anydbver_version_db-*.sql")`, executed with one `db.Exec` (the dump has `BEGIN TRANSACTION ... COMMIT`), temp file removed (`profile.go:96-161`). Success logs `Database <db> created and populated successfully from <tmp>`. HTTP status is not checked: a 404 page becomes an SQL error, `logger.Fatal` exit 1, and an **empty DB file stays behind**; every later command then sees a DB with no tables (every keyword becomes unknown, exit 6). A network error only logs `Failed to download version database SQL script: ...` and leaves no DB.
- `update` with no argument: `GetDatabasePath` (from PreRun) has already ensured a DB, then the file is deleted and re-downloaded as above (`anydbver.go:2935-2938`). A download failure leaves the user with no DB and exit 0.
- `update <program>`: `VersionFetch(program, db)` reads `download_sites` rows for that program (today `postgresql` 46, `pmm-client` 6, `mariadb` 1, `percona-postgresql` 1). URLs ending in `/Packages` or `/Packages.gz` are parsed as Debian indexes, others as RPM repos (`repodata/repomd.xml` → `primary.xml.gz|zst`). Package names are filtered by the row's regex, then `REPLACE INTO` `postgresql_version`, `mariadb_version` (13 explicit columns), or `general_version` for `pmm-client` (`version_fetch.go:59-248`). Per-source failures print `Warning: skipping <url> for <program> <os>: <err>` and continue; only when all fail does it log `Error fetching versions can't fetch versions for <p>: all <n> sources failed` (exit 0 in every case). `percona-postgresql` rows are parsed but nothing is inserted (no `case`). An unknown program does nothing silently. Each processed source prints `OS: <os>, Program: <p>, Packages: <n>, Versions: <n>`.

### 5.4 Cache directory (`GetCacheDirectory`, `profile.go:173-194`)

`$XDG_CACHE_HOME/anydbver` (default `$HOME/.cache/anydbver`), created on demand. Always this path, even with `./.anydbver` (the `"."` branch only triggers when the config path could not be computed). Layout produced by code in this area or seen on a real host:

| Path | Producer |
|---|---|
| `<ns>-<user>-ansible_hosts_run` | inventory per namespace (`profile.go:237-239`); removed by destroy and at the start of `deploy --keep` |
| `<ns>-<user>-chaos_links.json` | chaos state (`chaos.go:736-739`), removed by destroy |
| `<ns>-<user>-<node>-minio/` | MinIO docker-image data (`pkg/unmodified_docker/minio.go:38`); never removed by destroy |
| `data/nfs`, `data/k8s`, `data/dnf-seed`, `data/helm` | mounted into nodes and the tools container (`anydbver.go:622`, `681`; `dnfseed.go:51`) |
| `cache-build/` | background cache-image builder (`cacheimage.go:90`) |
| `test_results/<id> - <name>[ - <case#>].log` | `test` failures (`anydbver.go:271-295`) |
| `registry-mirror.yaml` | k3d `registry-cache` (`anydbver.go:1752`) |
| `pmm-ha-port-forward.log` | PMM HA port-forward (`anydbver.go:1231`) |
| `k3d` | k3d binary installed by `install.sh` when not on PATH (`profile.go:211-228`) |
| `tools/` | tools copied out of the Ansible image when `./tools/setup_postgresql_replication_docker.sh` is missing (`profile.go:278-307`) |

k3d lookup order: `k3d` on `PATH`, then `./tools/k3d` (relative to the current directory), then `$cache/k3d`, else download with `curl ... install.sh` (requires `curl` on PATH) (`profile.go:196-235`).

### 5.5 Environment variables

| Variable | Read at | Meaning |
|---|---|---|
| `XDG_CONFIG_HOME` | `profile.go:56` | config dir base |
| `XDG_CACHE_HOME` | `profile.go:176` | cache dir base |
| `USER` | `profile.go:269` | user part of names when no PROFILE |
| `HOME` | via `os.UserHomeDir` (`profile.go:59`, `180`; `anydbver.go:671`, `1144`, `1857`) | defaults; `~/.kube`, `~/.config/gcloud` mounts |
| `ANYDBVER_NO_CACHE_IMAGES` | `cacheimage.go:82` | any non-empty value disables cache images |
| `ANYDBVER_NO_RPM_CACHE` | `rpmcache.go:75` | disables the Squid cache |
| `ANYDBVER_NO_DNF_SEED` | `dnfseed.go:47` | disables the dnf seed |
| `ANYDBVER_PROGRESS_INTERVAL` | `runner.go:40` | heartbeat seconds, `0` off, default 45 |
| `ANYDBVER_TC_IMAGE`, `ANYDBVER_PING_IMAGE` | `chaos.go:320`, `327` | chaos helper images |

The whole environment is passed to every child process (`runner.go:82`, `125`, `227`), so `DOCKER_HOST`, `DOCKER_CONTEXT` and similar Docker CLI variables apply. `user.Current()` supplies the UID for `shell`/operator runs (`anydbver.go:689-694`).

### 5.6 Naming

`MakeContainerHostName(ns, name)` = `[<ns>-]<user>-<name>` with **every `.` replaced by `-`** in the whole string (`profile.go:349-357`). Probe: `("", node0)` → `dblprobe-node0`, `(my.ns, node1)` → `my-ns-dblprobe-node1`.

| Object | Name |
|---|---|
| OS or docker-image node container | `[<ns>-]<user>-nodeN`; hostname `nodeN` (`anydbver.go:619`, `627`) |
| Namespace network | `[<ns>-]<user>-anydbver` (`anydbver.go:60-62`) |
| Ansible / tools container | `[<ns>-]<user>-ansible` (`anydbver.go:1581`, `profile.go:318`) |
| SSH key / tools copy helpers | `[<ns>-]<user>-keygen`, `[<ns>-]<user>-toolscopy` |
| k3d cluster | `K3dClusterName` = container name, shortened when longer than 32 chars to `TrimRight(full[:25], "-") + "-" + sha256(full)[:6]` (`profile.go:359-379`). Probe: `longnamespace12345-dblprobe-node0` (33 chars) → `longnamespace12345-dblpro-d7b505`. Containers `k3d-<cluster>-server-0`, etc. |
| Cache images | `<user with . → ->/anydbver-cache:<tag>` (`cacheimage.go:86`) |
| Squid cache container and volume | `anydbver-rpm-cache-<user>` (`rpmcache.go:78-84`) |
| dnf seed helper | `anydbver-dnf-seed-<user>-<key>` (`dnfseed.go:100`) |

Names are ambiguous: namespace `a-b` with user `c` and namespace `a` with user `b-c` share `a-b-c-anydbver`.

### 5.7 How commands find things

No Docker labels identify anydbver objects (the only `--label` is the Squid cache's config hash, `rpmcache.go:116`). Discovery is by **network membership** and **name**:

- `list` / `container list`: runs `docker ps -a --filter network=<ns network>` and prints Docker's default table verbatim (`anydbver.go:64-80`). On a docker error it logs `Can't list anydbver containers: <err>` and still prints the captured output; exit 0 (2 on permission denied).
- `namespace list`: `docker network ls --format={{.Name}}`; for each name ending in `<user>-anydbver`, prints `default` if it equals that suffix, else the name with `-<user>-anydbver` trimmed (`anydbver.go:82-100`, `146-162`). Bug (probe): a network of another user whose name ends with this user's name (`xdblprobe-anydbver` for user `dblprobe`) is printed whole as a namespace.
- `exec [node] [-- cmd...]` (`anydbver.go:715-767`): default node `node0`, default command `/bin/bash --login`; `docker exec -it` when stdin is a terminal, else `-i`; container `MakeContainerHostName(ns, node)`; exit code passed through. With a provider other than `docker` it does nothing and exits 0.
- `destroy` and `namespace delete <ns>` → `deleteNamespace` (`anydbver.go:447-511`), docker provider only: delete every k3d cluster whose `*-server-0` container is on the network (`k3d cluster delete <name>`, name recovered by trimming `k3d-` and `-server-0`, `anydbver.go:164-195`); disconnect the Squid cache; list container IDs on the network; lazy-unmount NFS inside each; unpause each; remove chaos helpers; `docker rm -f -v <ids>`; stop and remove survivors; `docker network rm <net>`; remove the inventory and chaos state files. Containers not attached to the network (for example docker-image sidecars on other networks) are not found. `--remove-cache` then removes images matching `<user>/anydbver-cache:*` and the Squid container and volume (`anydbver.go:367-406`, `rpmcache.go:150-155`).
- `playbook`: reruns Ansible on `$cache/<ns>-<user>-ansible_hosts_run`; with no inventory it logs `no traditional installations with systemd, skipping ansible` and exits 0 (`anydbver.go:1543-1547`).
- `shell [node]`: runs the Ansible image interactively with `bash -il`, mounting `secret`, `~/.kube`, `~/.config/gcloud`, `$cache/data`, downloading kubectl and yq if absent, and pointing kubectl at the node's k3d cluster when one exists (`anydbver.go:658-713`). From the code, after an interactive session ends successfully `RunCommandInBaseContainerWithTimeout` falls through and runs the same `docker run -i -t ...` again through `RunPipe` without a terminal (`profile.go:334-346`); docker refuses `-t` without a TTY, so `shell` likely ends with exit 4 and `Ansible failed with errors:`. Not verified (needs Docker).
- `everest`: destroys the current namespace first (no validation), then section 06.

### 5.8 `test`

`anydbver.go:197-365`.

- Selection: `SELECT test_id, test_name, REPLACE(REPLACE(cmd,'./anydbver','anydbver'), 'default', 'node0') FROM tests WHERE test_name LIKE ? ORDER BY 1`; `all` and `list` mean `%`. Any other argument is a `LIKE` pattern.
- `--registry-cache <url>`: in each test command, the last `k3d` token (greedy regex `^(.*\s*k3d)(:\S+)?(\s.*|)$`) gets `,registry-cache=<url>`, or `:latest,registry-cache=<url>` when it had no `k3d:` anywhere in the command (`anydbver.go:307-314`). Applied in `list` mode too.
- Output, one logger line per test: `<ts> Test {id:<n> name:<name> cmd:<cmd>}` (`%+v` of a struct with unexported fields, `anydbver.go:315`). `test list` stops there (59 lines today). Verified, Appendix B.
- `--skip-os a,b`: skip when the test name contains the string or the command contains `os:<value>`, logging `SKIPPED`.
- Run: `bash -c "<cmd>"` with a 600 s timeout, which calls **`anydbver` from PATH**, not the running binary, and ignores `-n` and `-p` (both parameters are discarded, `anydbver.go:297`), so tests run in the default namespace and destroy it. Logs `FAILED` (and writes `$cache/test_results/<id> - <name>.log`) or `DEPLOYED`; then each `test_cases` row (`REPLACE(... './anydbver'→'anydbver', 'default'→'node0', 'anydbver ssh'→'anydbver exec')`) runs with a 300 s timeout, logging `PASSED` or `test case FAILED`. Exit code is 0 regardless.
- Correction to PARITY_SEED: test cases 1 to 23 are **not** broken by `./anydbver ssh`. `FetchTestCases` rewrites `anydbver ssh` to `anydbver exec` (`anydbver.go:248`), and `echo "..." | anydbver exec node0` runs the piped script through `docker exec -i ... /bin/bash --login`.
- Tests without any `test_cases` row today: 8, 24, 25, 35 to 39, 42, 46, 47, 49 to 55.

## 6. `deploy help`

`helpDeployCommands` (`anydbver.go:2804-2819`) always prints the 4-line banner (note it says `anydbver help`, not `anydbver deploy help`):

```
Help on deployment commands:
anydbver help           # shows a full list of examples
anydbver help [keyword] # shows examples for specific keyword(software)
anydbver help keywords  # shows a list of keywords(software)
```

- `deploy help` alone: logs `Help for all deployment keywords`, then prints `deploy` of every row of the union "tests whose `cmd` contains the keyword or an alias as ` kw ` or ` kw:`" (with `./` trimmed) ∪ `help_examples`, ordered by `(cmd, deploy)`. Only the deploy column is printed, so a command matching several keywords repeats (131 lines today, 39 of them duplicates) (`anydbver.go:2562-2615`).
- `deploy help <tokens...>`: prints the Go slice `[help <tokens>]`, then for each token (the literal `help` included) `ParseDeploymentKeyword`'s canonical keyword and its option keys except `version` and `help`, in **map order** (random) and including the empty key as an empty line. The last token decides the rest: `keywords` → `ansible_arguments` keywords then `k8s_arguments` keywords, each sorted (`anydbver.go:2617-2653`); otherwise `Aliases for command(software) <kw>` + aliases + blank line, `Subcommands (parameters) for command <kw>` + distinct subcmds of both tables + blank line, then the examples for that keyword (`anydbver.go:2719-2802`). An unknown keyword prints the headers with empty lists, exit 0. `os`, `provider`, Go-only options (`expose`, k3d options, coroot-client options), `coroot-*` and `pmm-server` never appear as subcommands or keywords.
- Everything comes from the DB (`ansible_arguments`, `k8s_arguments`, `keyword_aliases`, `tests`, `help_examples`), so `update` changes the output.

## 7. Bugs, dead code, host and timing dependencies

1. Comma-form tokens lose their options when `resolveUnpinnedForOS` pins a version (4.2).
2. `destroy <ns>` silently ignores its argument and destroys the `-n` namespace (1.3).
3. Docker-image mixing (exit 5) is detected after the destroy and after nodes were created (2.6).
4. `proxysql`/`orchestrator` in `version_sources` are not deploy keywords: their versions are never validated and the `versions` tip suggests invalid keywords (4.4, 4.5).
5. "Did you mean" ties and `deploy help <kw>` option lists depend on Go map iteration order (3.2, 6). Container creation order, and therefore node IPs, too (2.1).
6. `extra_haproxy_galera` node names are not rewritten to IPs (2.5).
7. `node01`, `node1x`, `nodes` tokens create containers whose keywords are never deployed (2.1).
8. `os:` after a docker-image keyword can rewrite the previous node's OS; unknown OS names fall back to el8 silently (2.2).
9. `namespace create` without `--os` does nothing; its `expose` flag does not exist (1.3).
10. `update` deletes the DB before downloading; HTTP errors leave an empty DB (5.3). `update percona-postgresql` inserts nothing. `update` help names the `/blob/` URL.
11. `namespace list` shows other users' networks whose name ends with this user's name (5.7).
12. `ANYDBVER_ERROR_BACKEND_PROBLEM` (3) is never used; `printVersion` is dead; the `args[0] == "--"` branches in `containerExec` are unreachable because pflag strips `--` (`anydbver.go:719`, `728`).
13. Completion writes `/tmp/anydbver.log` (world-writable 0666) and builds SQL with `fmt.Sprintf` (1.5).
14. `shell` probably exits 4 after a normal session (5.7).
15. `IsDeploymentVersion` accepts `main` but `k8s-pg:main` fails version validation.
16. The general-version query sorts versions as text (`0.1.9` > `0.1.58`) (`anydbver.go:901`).
17. The PersistentPreRun warning can leak into `__complete` output.
18. Host dependence: every command may create `~/.config/anydbver/config` and download the DB; `./.anydbver`, `./tools/k3d`, `./roles` (for `findProjectRoot`, `anydbver.go:1511-1530`) change behaviour depending on the current directory; `versions` overview and `versions pmm` depend on Docker Hub availability; `test` depends on which `anydbver` is on PATH.
19. Performance (not contract): `ParseDeploymentKeyword` opens SQLite once per token plus once per option for alias lookups, and the same token is parsed many times per deploy (validation, resolution, `deployHosts`, `deployHost`, cache args, ClickHouse and coroot scans).

## Contract items

1. The binary exposes exactly the commands, args validators, flags (long, short, type, default, help text) and hidden commands of section 1.3 and Appendix A, with `anydbver` replaced by `dblaunch` (`anydbver.go:2836-3232`).
2. Global flags `-p/--provider`, `-n/--namespace`, `-m/--memory`, `--cpus`, `--verbose` are persistent on every command; `-v/--version` prints `<bin> version ` then `Version:`, `Build:`, `Commit:` lines (`anydbver.go:2861`, `3222-3226`).
3. `list --help` shows `Usage: <bin> container list [flags]` (shared command object, `anydbver.go:3228-3230`).
4. cobra errors print `Error: <msg>` and usage on stderr, `<msg>` on stdout, exit 1 (`anydbver.go:3234-3237`).
5. Every log line goes to stdout with a `YYYY/MM/DD HH:MM:SS ` local-time prefix (`anydbver.go:2834`).
6. PersistentPreRun creates the config, downloads a missing DB, and prints the two version-mismatch messages verbatim (`anydbver.go:2839-2860`).
7. Deploy completion completes only the first argument, from the keyword union, and `<alias>:` option completions from `ansible_arguments` (`anydbver.go:1453-1504`, `3048-3053`).
8. Node tokens are any token starting with `node`; tokens before the first one belong to `node0`; only integer-suffixed nodes are deployed, as `node%d` in ascending order (`anydbver.go:2305-2423`).
9. `default` is rejected as a token (exit 6) and accepted as a value meaning node0 (`anydbver.go:844`, `1408-1424`).
10. `deploy` with no tokens destroys the namespace and creates one empty el8 `node0` (`anydbver.go:2298`, `2351`).
11. `kw,opt...` with no earlier `:` is read as `kw:opt...` (`anydbver.go:963-972`).
12. Keyword aliases come from `keyword_aliases` (case-sensitive, `ORDER BY 1 LIMIT 1`); option aliases from `subcmd_aliases` for every keyword (`anydbver.go:926-956`, `984`, `1006`).
13. The first comma element is the version iff `IsDeploymentVersion` (no `=`; `node*`, `default`, optional `v` then digit or `main`); otherwise version is `latest` (`anydbver.go:836-860`, `996-1019`).
14. `mongos-shard`, `mongos-cfg`, `haproxy-pg`, `haproxy-patroni`, `haproxy-galera`, `pgbouncer` keep the whole rest as `version` (`anydbver.go:988-994`).
15. `pmm-server` and `coroot-server` always behave as `docker-image` (`anydbver.go:1027-1031`).
16. `os:<v>` sets the node OS raw (unknown values use the el8 image); `docker-image`, `k3d`, exact `provider:kubectl` and any `*-operator` keyword switch the node provider; `k3d` and the first `*-operator` on a node create the k3d cluster during parsing (`anydbver.go:2321-2345`, `images.go:76-79`).
17. `expose=<p>` on a non-docker-image token sets `-p <p>` on the node (last wins) (`anydbver.go:2328-2329`, `647-649`).
18. Option resolution follows the `ExecuteQueries` SQL exactly: always_add, user value over default, empty flag uses default, `version_filter` LIKE on option value or version, highest `orderno` per arg, alphabetical order, space-joined (`anydbver.go:799-806`).
19. Unpinned or `latest` keywords resolve to the newest `lts` then `ga` series of `version_series` and log `<kw>: no version given, deploying <s> (newest <LTS|GA> series)` once (`anydbver.go:1058-1099`).
20. When the default series has no build for the node OS, the token is pinned to the newest available lts/ga series with the logged message of 4.2, including the comma-form bug (`versions.go:739-863`).
21. `percona-proxysql:<prefix>` and `percona-orchestrator:<prefix>` resolve to the newest matching release for the node OS and arch, logged as `<kw> <v> resolves to <best>` (`versions.go:674-732`).
22. Node references in values are rewritten exactly as in 2.5, including the PMM URL with `admin:verysecretpassword1%5E`, the MinIO URL with container name and port 9000, and the decimal quoting (`anydbver.go:1347-1426`).
23. Validation order is keywords (all errors, exit 6), quotes then options (all errors, exit 8), versions (first error, exit 7), all before the implicit destroy, with the exact messages of 3.1 and 4.4 (`anydbver.go:2116-2285`, `1964-2056`).
24. Valid options per keyword are the table subcmds plus `goDeployOptions`; tokens with `docker-image` skip option and version validation (`anydbver.go:2155-2259`, `2007`).
25. Suggestions use Levenshtein distance at most 3 over the same candidate sets (`anydbver.go:2058-2110`).
26. Docker-image mixing exits 5 with the 2.6 message, during deployment (`anydbver.go:1281-1300`).
27. Exit codes are those of 3.3, including code 3 never being produced and `exec` passing the docker exit code through (`runner.go:19-28`).
28. `versions` overview, detail, `--latest`, `--all`, `--json`, `--os`, `--arch` produce the formats of 4.5 byte for byte, including the U+2014 separator, two spaces after `deploy with`, and `null` for empty JSON lists (`versions.go:246-446`).
29. `versions <text>` matches exact keyword first, then the first substring of keyword or display name by `orderno` (`versions.go:260-283`).
30. Config lookup: `./.anydbver`, else `$XDG_CONFIG_HOME/anydbver/config` (created with `PROVIDER=docker`); user from the first `PROFILE`/`LXD_PROFILE`, else `$USER`, else `anydbver` (`profile.go:53-94`, `241-276`).
31. DB at `<config dir>/anydbver_version.db`, `secret/` next to it, cache at `$XDG_CACHE_HOME/anydbver` with the layout of 5.4 (`profile.go:163-194`).
32. `update` deletes and re-downloads the DB from the raw GitHub URL; `update <program>` refreshes from `download_sites` with the messages of 5.3 (`anydbver.go:2926-2940`, `version_fetch.go`).
33. Names: `[<ns>-]<user>-<node>`, network `[<ns>-]<user>-anydbver`, dots to dashes, k3d names shortened to 32 chars with the 25+6 hash rule (`profile.go:349-379`).
34. `list`, `namespace list`, `destroy`, `namespace delete` find objects only by network membership and name suffix, as in 5.7 (`anydbver.go:64-511`).
35. `exec` defaults to `node0` and `/bin/bash --login`, uses `-it` only when stdin is a terminal (`anydbver.go:715-767`).
36. `destroy` accepts and ignores positional args; `--remove-cache` removes `<user>/anydbver-cache:*` images and the `anydbver-rpm-cache-<user>` container and volume (`anydbver.go:2913-2925`).
37. `test list` prints one `Test {id:<n> name:<name> cmd:<cmd>}` log line per test with the `./anydbver`→`anydbver` and `default`→`node0` rewrites; `test <pattern>` uses SQL `LIKE` and rewrites `anydbver ssh` to `anydbver exec` in cases (`anydbver.go:203-365`).
38. `deploy help` output is the banner plus DB-driven lists as in section 6, exit 0, before any validation (`anydbver.go:3024-3027`, `2562-2819`).
39. The environment variables of 5.5 keep their names and meanings.

## Open questions

1. **Random output.** "Did you mean" ties, the option-key lines of `deploy help <kw>`, and container creation order (hence node IPs) depend on Go map iteration. A harness cannot diff them. Should dbLaunch pick a deterministic order (for example the lowest distance, then alphabetical), and the harness accept any candidate at the minimal distance?
2. **Known bugs that are user-visible.** Keep or fix: comma-form option loss (4.2), `destroy <ns>` ignoring its argument, exit 5 after the destroy, `proxysql:`/`orchestrator:` tips, `haproxy-galera` node names, `node01`/`node1x` handling, `os:` after docker-image, `namespace create` without `--os`, `namespace list` suffix leak, `shell` exit 4. Rule 1 says identical; most of these silently break an environment, so "identical" here means reproducing damage.
3. **Branding inside output.** Messages say `Run 'anydbver update'`, `Run 'anydbver versions ...'`, `Run 'anydbver deploy help keywords'`, `anydbver help ...`, the GitHub releases URL, and the version-mismatch text. Normalise to `dblaunch` everywhere, or keep the anydbver URL for the DB and releases?
4. **Shared version DB and `update` URL.** dbLaunch is to share `~/.config/anydbver/anydbver_version.db`. Does `dblaunch update` keep fetching anydbver's `master` SQL (which will keep evolving with anydbver, including new `general_version` "anydbver" rows that drive the version-mismatch warnings), or a dbLaunch-owned file with the same schema?
5. **`test` runs `anydbver` from PATH.** The DB holds `./anydbver ...` commands. Should `dblaunch test` rewrite them to `dblaunch` (then the stored test text differs from what runs), or keep calling `anydbver`?
6. **Docker Hub in `versions`.** Overview and `versions pmm` output depend on a live HTTP call. The harness must either run both tools at the same moment or stub Docker Hub.
7. **`exec` and `shell` on non-docker providers** silently do nothing; `-p` values other than `docker`, `docker-image`, `kubectl` create containers but deploy nothing. Keep?
8. **Version string.** `--version` contains build date, Go version and commit, which cannot match. Confirm the harness only compares the format.
9. **Timestamps and stdout-only logging.** All diagnostics go to stdout with timestamps. dbLaunch must keep this (scripts may grep stdout); confirm the harness strips the prefix.
10. **Completion side effects.** Keep writing `/tmp/anydbver.log`? Changing the file name to `/tmp/dblaunch.log` is invisible to users but strictly a host-state change.

## Appendix A. Help output, verbatim

Captured from `./anydbver` v0.1.58 with `<cmd> --help` for every command (`--version` alone for the version line). `[rc=N]` is the exit code. Build date in `--version` is the local build time of the release binary.

```text
===== anydbver  --help
A tool for database environments automation

Usage:
  anydbver [command]

Available Commands:
  completion  Generate the autocompletion script for the specified shell
  container   Manage containers
  deploy      deploy hosts
  destroy     Delete containers and clusters for current namespace
  everest     Deploy Percona Everest on k3d cluster
  exec        exec command in the container
  help        Help about any command
  list        List containers
  namespace   Manage namespaces
  playbook    Run ansible playbook
  shell       Start a shell with ansible and kubectl
  test        Run tests
  update      Deletes current version information database and downloads latest one from https://github.com/zelmario/anydbver/blob/master/anydbver_version.sql
  versions    List software versions anydbver can deploy

Flags:
      --cpus string        Default number of CPU core per node
  -h, --help               help for anydbver
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output
  -v, --version            version for anydbver

Use "anydbver [command] --help" for more information about a command.
[rc=0]
===== anydbver --version
anydbver version 
Version: v0.1.58
Build: 2026-12-18T16:37:01-0300 using go1.22.2
Commit: 246e9646a3e16d28fcf086869a1b5f54e92d039a
[rc=0]
===== anydbver completion --help
Generate the autocompletion script for anydbver for the specified shell.
See each sub-command's help for details on how to use the generated script.

Usage:
  anydbver completion [command]

Available Commands:
  bash        Generate the autocompletion script for bash
  fish        Generate the autocompletion script for fish
  powershell  Generate the autocompletion script for powershell
  zsh         Generate the autocompletion script for zsh

Flags:
  -h, --help   help for completion

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output

Use "anydbver completion [command] --help" for more information about a command.
[rc=0]
===== anydbver completion bash --help
Generate the autocompletion script for the bash shell.

This script depends on the 'bash-completion' package.
If it is not installed already, you can install it via your OS's package manager.

To load completions in your current shell session:

	source <(anydbver completion bash)

To load completions for every new session, execute once:

#### Linux:

	anydbver completion bash > /etc/bash_completion.d/anydbver

#### macOS:

	anydbver completion bash > $(brew --prefix)/etc/bash_completion.d/anydbver

You will need to start a new shell for this setup to take effect.

Usage:
  anydbver completion bash

Flags:
  -h, --help              help for bash
      --no-descriptions   disable completion descriptions

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output
[rc=0]
===== anydbver completion zsh --help
Generate the autocompletion script for the zsh shell.

If shell completion is not already enabled in your environment you will need
to enable it.  You can execute the following once:

	echo "autoload -U compinit; compinit" >> ~/.zshrc

To load completions in your current shell session:

	source <(anydbver completion zsh)

To load completions for every new session, execute once:

#### Linux:

	anydbver completion zsh > "${fpath[1]}/_anydbver"

#### macOS:

	anydbver completion zsh > $(brew --prefix)/share/zsh/site-functions/_anydbver

You will need to start a new shell for this setup to take effect.

Usage:
  anydbver completion zsh [flags]

Flags:
  -h, --help              help for zsh
      --no-descriptions   disable completion descriptions

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output
[rc=0]
===== anydbver completion fish --help
Generate the autocompletion script for the fish shell.

To load completions in your current shell session:

	anydbver completion fish | source

To load completions for every new session, execute once:

	anydbver completion fish > ~/.config/fish/completions/anydbver.fish

You will need to start a new shell for this setup to take effect.

Usage:
  anydbver completion fish [flags]

Flags:
  -h, --help              help for fish
      --no-descriptions   disable completion descriptions

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output
[rc=0]
===== anydbver completion powershell --help
Generate the autocompletion script for powershell.

To load completions in your current shell session:

	anydbver completion powershell | Out-String | Invoke-Expression

To load completions for every new session, add the output of the above command
to your powershell profile.

Usage:
  anydbver completion powershell [flags]

Flags:
  -h, --help              help for powershell
      --no-descriptions   disable completion descriptions

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output
[rc=0]
===== anydbver container --help
Manage containers

Usage:
  anydbver container [command]

Available Commands:
  create      Create a container
  list        List containers

Flags:
  -h, --help   help for container

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output

Use "anydbver container [command] --help" for more information about a command.
[rc=0]
===== anydbver container create --help
Create a container

Usage:
  anydbver container create [name] [flags]

Flags:
      --expose string   Expose port, docker -p
  -h, --help            help for create
  -o, --os string       Operating system of the container
      --privileged      Whether the container should be privileged (default true)

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output
[rc=0]
===== anydbver container list --help
List containers

Usage:
  anydbver container list [flags]

Flags:
  -h, --help   help for list

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output
[rc=0]
===== anydbver deploy --help
deploy hosts

Usage:
  anydbver deploy [flags]

Flags:
  -h, --help   help for deploy
      --keep   do not remove existing containers and network

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output
[rc=0]
===== anydbver destroy --help
Delete containers and clusters for current namespace

Usage:
  anydbver destroy [flags]

Flags:
  -h, --help           help for destroy
      --remove-cache   Also remove anydbver-cache images and the package download cache

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output
[rc=0]
===== anydbver everest --help
Deploy a k3d Kubernetes cluster with Percona Everest installed.
This provides a local Database-as-a-Service platform for MySQL, PostgreSQL, and MongoDB.

Usage:
  anydbver everest [flags]

Flags:
  -h, --help             help for everest
      --nodes int        Number of k3d nodes (default 3)
      --version string   Percona Everest version (default "latest")

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output
[rc=0]
===== anydbver exec --help
exec command in the container

Usage:
  anydbver exec [flags]

Flags:
  -h, --help   help for exec

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output
[rc=0]
===== anydbver help --help
Help provides help for any command in the application.
Simply type anydbver help [path to command] for full details.

Usage:
  anydbver help [command] [flags]

Flags:
  -h, --help   help for help

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output
[rc=0]
===== anydbver list --help
List containers

Usage:
  anydbver container list [flags]

Flags:
  -h, --help   help for list

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output
[rc=0]
===== anydbver namespace --help
Manage namespaces

Usage:
  anydbver namespace [command]

Available Commands:
  create      Create a namespace with containers
  delete      Delete namespace
  list        List namespaces

Flags:
  -h, --help   help for namespace

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output

Use "anydbver namespace [command] --help" for more information about a command.
[rc=0]
===== anydbver namespace create --help
Create a namespace with containers

Usage:
  anydbver namespace create [name] [flags]

Flags:
  -h, --help                help for create
  -o, --os string           Operating system of containers: node0=osver,node1=osver...
      --privileged string   Whether the container should be privileged: node0=true,node1=true...

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output
[rc=0]
===== anydbver namespace delete --help
Delete namespace

Usage:
  anydbver namespace delete [flags]

Flags:
  -h, --help   help for delete

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output
[rc=0]
===== anydbver namespace list --help
List namespaces

Usage:
  anydbver namespace list [flags]

Flags:
  -h, --help   help for list

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output
[rc=0]
===== anydbver playbook --help
Run ansible playbook

Usage:
  anydbver playbook [flags]

Flags:
  -h, --help   help for playbook

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output
[rc=0]
===== anydbver shell --help
Start a shell with ansible and kubectl

Usage:
  anydbver shell [flags]

Flags:
  -h, --help   help for shell

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output
[rc=0]
===== anydbver test --help
Run tests

Usage:
  anydbver test [flags]

Flags:
  -h, --help                    help for test
      --registry-cache string   Add a docker registry mirror to all k3d calls
      --skip-os string          Skip tests with specific OS

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output
[rc=0]
===== anydbver update --help
Deletes current version information database and downloads latest one from https://github.com/zelmario/anydbver/blob/master/anydbver_version.sql

Usage:
  anydbver update [flags]

Flags:
  -h, --help   help for update

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output
[rc=0]
===== anydbver versions --help
List the versions anydbver can deploy.

  anydbver versions            # overview of every deployable software
  anydbver versions pg         # all PostgreSQL versions, grouped by major
  anydbver versions pg --latest# newest version per major series
  anydbver versions psmdb --os el9
  anydbver versions ps --all   # raw package versions with os/arch
  anydbver versions --json     # machine-readable

Usage:
  anydbver versions [software] [flags]

Flags:
      --all           Show raw package versions with os/arch availability
  -a, --arch string   Only versions available for this arch (x86_64, aarch64)
  -h, --help          help for versions
      --json          Output as JSON
      --latest        Show only the newest version per major series
  -o, --os string     Only versions available for this OS (e.g. el9, jammy)

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output
[rc=0]
===== anydbver chaos --help
Inject network faults into deployed containers (experimental)

Usage:
  anydbver chaos [command]

Available Commands:
  clear       Remove all injected network faults in the namespace
  kill        Hard-stop a node (docker kill)
  link        Degrade the network link between two nodes (symmetric)
  measure     Measure actual latency between two nodes (RTT + one-way ≈ RTT/2)
  partition   Fully sever the link between two nodes (100% packet loss both ways)
  pause       Freeze a node (docker pause)
  start       Restart a stopped node (docker start)
  status      Show current network shaping per node
  ui          Launch the interactive chaos dashboard in a browser
  unpause     Unfreeze a node (docker unpause)

Flags:
  -h, --help   help for chaos

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output

Use "anydbver chaos [command] --help" for more information about a command.
[rc=0]
===== anydbver chaos link --help
Degrade the network link between two nodes (symmetric)

Usage:
  anydbver chaos link [nodeA] [nodeB] [delay=100ms] [jitter=20ms] [loss=5%] [flags]

Flags:
  -h, --help      help for link
      --ttl int   Seconds before faults auto-clear (0 to disable) (default 3600)

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output
[rc=0]
===== anydbver chaos partition --help
Fully sever the link between two nodes (100% packet loss both ways)

Usage:
  anydbver chaos partition [nodeA] [nodeB] [flags]

Flags:
  -h, --help      help for partition
      --ttl int   Seconds before the partition auto-heals (0 to disable) (default 3600)

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output
[rc=0]
===== anydbver chaos measure --help
Measure actual latency between two nodes (RTT + one-way ≈ RTT/2)

Usage:
  anydbver chaos measure [nodeA] [nodeB] [flags]

Flags:
  -h, --help   help for measure

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output
[rc=0]
===== anydbver chaos pause --help
Freeze a node (docker pause)

Usage:
  anydbver chaos pause [node] [flags]

Flags:
  -h, --help   help for pause

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output
[rc=0]
===== anydbver chaos unpause --help
Unfreeze a node (docker unpause)

Usage:
  anydbver chaos unpause [node] [flags]

Flags:
  -h, --help   help for unpause

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output
[rc=0]
===== anydbver chaos kill --help
Hard-stop a node (docker kill)

Usage:
  anydbver chaos kill [node] [flags]

Flags:
  -h, --help   help for kill

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output
[rc=0]
===== anydbver chaos start --help
Restart a stopped node (docker start)

Usage:
  anydbver chaos start [node] [flags]

Flags:
  -h, --help   help for start

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output
[rc=0]
===== anydbver chaos ui --help
Launch the interactive chaos dashboard in a browser

Usage:
  anydbver chaos ui [flags]

Flags:
      --flux int   Re-roll ranged params every N seconds (0 = off; can also toggle in the UI)
  -h, --help       help for ui
      --port int   Port for the dashboard HTTP server (default 8080)
      --ttl int    Seconds before faults auto-clear if the dashboard exits unexpectedly (0 to disable) (default 3600)

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output
[rc=0]
===== anydbver chaos clear --help
Remove all injected network faults in the namespace

Usage:
  anydbver chaos clear [flags]

Flags:
  -h, --help   help for clear

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output
[rc=0]
===== anydbver chaos status --help
Show current network shaping per node

Usage:
  anydbver chaos status [flags]

Flags:
  -h, --help   help for status

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output
[rc=0]
===== anydbver cache-build --help
Build cache images (started by deploy in the background)

Usage:
  anydbver cache-build [flags]

Flags:
  -h, --help   help for cache-build

Global Flags:
      --cpus string        Default number of CPU core per node
  -m, --memory string      Default memory amount per node
  -n, --namespace string   Namespace
  -p, --provider string    Container provider
      --verbose            Verbose ansible output
[rc=0]
```

## Appendix B. Sample outputs

Timestamps replaced by `<ts>`, the em dash character by `<U+2014>`. Counts reflect the DB shipped with v0.1.58 and Docker Hub on 2026-12-18.

### B.1 `versions`

```text
SOFTWARE                               KEYWORD       VERSIONS  LATEST
PostgreSQL                             pg            223       19.0
Percona Distribution for PostgreSQL    ppg           128       19.0.1
Percona Server for MySQL               ps            135       9.7.4
MySQL Server                           mysql         140       26.10.0.1
MariaDB                                mariadb       220       13.1.2
Percona XtraDB Cluster                 pxc           101       9.7.4
MyDB                                   mydb          1         8.4.3
Percona Server for MongoDB             psmdb         234       8.3.18
MongoDB Community                      mongodb       172       9.0.9
ClickHouse                             clickhouse    376       26.11.24.18
Percona XtraBackup                     pxb           57        8.4.0
Percona Backup for MongoDB             pbm           42        2.17.1
Percona Search for MongoDB             mongot        4         1.79.1-4
PMM Server                             pmm           188       3.12
PMM Client                             pmm-client    100       3.12.0-1
Percona ProxySQL                       proxysql      53        2.7.3-1.2
Percona Orchestrator                   orchestrator  22        3.2.6-22
Sysbench                               sysbench      25        1.0.20-7
Percona Operator for PostgreSQL        k8s-pg        28        3.1.1
Percona Operator for MongoDB           k8s-psmdb     37        1.24.0
Percona Operator for MySQL (PS)        k8s-ps        16        1.3.0
Percona Operator for XtraDB Cluster    k8s-pxc       29        1.20.0
CloudNativePG Operator                 k8s-cnpg      28        1.31.0
Crunchy Postgres for Kubernetes (PGO)  k8s-crunchy   9         6.0.3

Run 'anydbver versions <keyword>' for the full list (e.g. anydbver versions pg).
```

### B.2 `versions pg --latest --os el8`

```text
PostgreSQL (pg) <U+2014> 10 versions os=el8
  18  18.7
  17  17.12
  16  16.16
  15  15.20
  14  14.25
  13  13.23
  12  12.22
  11  11.22
  10  10.23
  9   9.6.24

tip: deploy with  pg:18  (anydbver picks the newest build for your OS/arch)
```

### B.3 `versions proxysql` (head and tail)

```text
Percona ProxySQL (proxysql) <U+2014> 53 versions
  2.7.3-1.2
  2.7.3-1.1
  2.7.1-1.2
  ...

tip: deploy with  proxysql:2.7.3-1.2
```

### B.4 `versions ps --all --os el9 --arch aarch64` (head) and `versions pg --os nosuch --json`

```text
Percona Server for MySQL (ps) <U+2014> 29 package versions
  9.7.4-4.1    el9/aarch64
  9.7.2-3.1    el9/aarch64
  9.7.2-2.1    el9/aarch64
{
  "keyword": "pg",
  "display_name": "PostgreSQL",
  "versions": null
}
```

### B.5 `test list` (head)

```text
<ts> Test {id:1 name:single pg12 el7 cmd:anydbver deploy os:el7 pg:12.17}
<ts> Test {id:2 name:single pg12 el8 cmd:anydbver deploy os:el8 pg:12.17}
<ts> Test {id:3 name:single ppg13 el7 cmd:anydbver deploy os:el7 ppg:13.5}
<ts> Test {id:4 name:single pg14 el8 cmd:anydbver deploy os:el8 pg:14}
```

### B.6 `deploy help ps`

```text
Help on deployment commands:
anydbver help           # shows a full list of examples
anydbver help [keyword] # shows examples for specific keyword(software)
anydbver help keywords  # shows a list of keywords(software)
[help ps]
help

percona-server

Aliases for command(software) percona-server
ps
percona-server-mysql

Subcommands (parameters) for command percona-server
cluster
group-replication
kerberos-server
master
mysql-router
nogtid
opts-file
password
rocksdb
sql
start-db
user
version

anydbver deploy node0 ps:8.0,group-replication node1 ps:8.0,group-replication,master=node0 node2 ps:8.0,mysql-router,master=node0
anydbver deploy node0 ps:8.0,group-replication node1 ps:8.0,group-replication,master=node0 node2 ps:8.0,mysql-router,master=node0 node3 ps:8.0 sysbench:latest,mysql=node2,port=6446,oltprw
anydbver deploy pmm:2.42.0,docker-image,port=12443 node1 ps:latest,group-replication pmm-client:2.42.0-6,server=node0 node2 ps:latest,group-replication,master=node1 pmm-client:2.42.0-6,server=node0 node3 ps:latest,group-replication,master=node1 pmm-client:2.42.0-6,server=node0
anydbver deploy pmm:3.3.1,docker-image,port=12443 node1 ps:latest pmm-client:3.3.1-7,server=node0:8443
anydbver deploy ps node1 ps sysbench:latest,mysql=node0,oltprw
anydbver deploy ps:5.7 node1 ps:5.7,master=node0 node2 percona-proxysql:latest,master=node0
anydbver deploy ps:5.7 node1 ps:5.7,master=node0 node2 ps:5.7,master=node1 node3 percona-orchestrator:latest,master=node0
anydbver deploy ps:5.7 node1 sysbench:latest,mysql=node0
anydbver deploy ps:5.7.35 node1 ps:5.7.35,master=node0
anydbver deploy ps:8.0,nogtid node1 ps:8.0,nogtid,master=node0
anydbver deploy ps:8.0,rocksdb,sql=http://UIdgE4sXPBTcBB4eEawU:7UdlDzBF769dbIOMVILV@172.17.0.1:9000/sampledb/world.sql percona-xtrabackup:8.0
anydbver deploy ps:latest,expose=3306
```

### B.7 `deploy help` (head)

```text
Help on deployment commands:
anydbver help           # shows a full list of examples
anydbver help [keyword] # shows examples for specific keyword(software)
anydbver help keywords  # shows a list of keywords(software)
<ts> Help for all deployment keywords
anydbver deploy pg node1 barman:source=node0
anydbver deploy pg node1 barman:source=node0,method=streaming-only pg
anydbver deploy k3d cert-manager:1.7.2 k8s-pg:2.3.1
```

### B.8 Validation errors

```text
$ anydbver deploy psx:8.0
<ts> Error: unknown deploy keyword "psx" (in "psx:8.0") - it is not a known product, alias or option. It would be silently ignored, leaving a broken deployment.
<ts>   Did you mean "ps"?
<ts> Run 'anydbver deploy help keywords' to list valid keywords.
[rc=6]
$ anydbver deploy galera-master:node1
<ts> Error: unknown deploy keyword "galera-master" (in "galera-master:node1") - it is not a known product, alias or option. It would be silently ignored, leaving a broken deployment.
<ts>   Hint: clustering is expressed with comma-separated options ON a product item, not as a separate token.
<ts>         e.g. cluster join: 'pxc:latest,master=node0,galera'  (not 'galera-master:node0')
<ts> Run 'anydbver deploy help keywords' to list valid keywords.
[rc=6]
$ anydbver deploy pg:17,wall=logical
<ts> Error: unknown option "wall" for postgresql (in "pg:17,wall=logical"). It would be silently ignored. Did you mean "wal"?
<ts>   Valid options for postgresql: cluster, clustercheck, kerberos-server, logical-db, master, password, sql, start-db, user, wal
[rc=8]
$ anydbver deploy ps:8.4,password=a'b
<ts> Error: "ps:8.4,password=a'b" contains a single quote ('). Option values are passed to Ansible and shell commands in single quotes, so they can't contain one.
[rc=8]
$ anydbver deploy ps:7.1
<ts> Error: Percona Server for MySQL 7.1 is not in the version database (from "ps:7.1").
<ts>   Available: 9.7.4, 9.7.2, 9.7.1, 8.4.13, 8.4.11, 8.4.10, 8.4.8, 8.4.7
<ts>   Run 'anydbver versions ps' for the full list, or 'anydbver update' to refresh it.
[rc=7]
$ anydbver deploy pg:19
<ts> Error: PostgreSQL 19 is not available for el8/x86_64 (from "pg:19" on node0).
<ts>   Available on: bookworm, el10, el9, jammy, noble. Add os:<name> to the node, e.g. 'node0 os:el9 pg:19'.
<ts>   Run 'anydbver versions pg --os el8' for the versions el8 has.
[rc=7]
$ anydbver deploy k3d,cpus=2,foo=1
<ts> Error: unknown option "foo" for k3d (in "k3d,cpus=2,foo=1"). It would be silently ignored.
<ts>   Valid options for k3d: cpus, host-alias, ingress, ingress-type, nodes, registry-cache, storage-path
[rc=8]
```
