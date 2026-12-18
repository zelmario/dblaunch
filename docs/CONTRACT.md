# dbLaunch compatibility contract

This is the user-visible contract dbLaunch keeps with anydbver v0.1.58 (commit `4ed34c7`). A script, a user or the anydbver agent skill must not be able to tell the two tools apart, apart from the binary name and the deviations listed in section 10.

Each item here is verifiable. The code reference for each item is in the numbered "Contract items" list of the analysis note named in brackets, for example **[01 #23]** is item 23 of `docs/analysis/01-cli-dsl.md`. Those notes cite `path:line` in anydbver for every item.

Notation:

- `<bin>` is `anydbver` for anydbver and `dblaunch` for dbLaunch.
- "Identical" means byte for byte after replacing `anydbver` with `dblaunch` in command names, and after stripping log timestamps.

## 1. CLI surface

1. The command tree, positional arguments, argument validators, flags (long, short, type, default, help text) and hidden commands are those of Appendix A of `01-cli-dsl.md` **[01 #1]**. Commands: `deploy` (`--keep`, `deploy help …`), `destroy` (`--remove-cache`), `list`, `exec`, `shell`, `namespace create|list|delete`, `container create|list`, `update [program]`, `versions` (`--os`, `--arch`, `--latest`, `--all`, `--json`), `test` (`--skip-os`, `--registry-cache`), `playbook`, `everest`, and the hidden `chaos` tree **[01 #1]**, **[06 #18]**.
2. Global persistent flags `-p/--provider`, `-n/--namespace`, `-m/--memory`, `--cpus`, `--verbose`. `-v/--version` prints `<bin> version ` then `Version:`, `Build:`, `Commit:` lines (format only, values differ) **[01 #2]**.
3. `list --help` shows the usage of `container list`, because both share one command object **[01 #3]**.
4. Cobra errors print `Error: <msg>` and the usage on stderr, `<msg>` on stdout, and exit 1 **[01 #4]**.
5. Every log line goes to stdout with a `YYYY/MM/DD HH:MM:SS ` local-time prefix **[01 #5]**.
6. Every command creates the config if missing, downloads a missing version DB, and prints the version-mismatch messages, see open decision D3 **[01 #6]**.
7. Shell completion completes the first deploy argument from the keyword union, and `<alias>:` options from `ansible_arguments` **[01 #7]**.

## 2. Deploy DSL

1. Node tokens are tokens starting with `node`. Tokens before the first node token belong to `node0`. Nodes deploy as `node<integer>` in ascending order **[01 #8]**.
2. `default` as an option value means `node0` **[01 #9]**.
3. `deploy` with no tokens destroys the namespace and creates one empty el8 `node0` **[01 #10]**.
4. `kw,opt…` with no `:` before the first comma reads as `kw:opt…` **[01 #11]**.
5. Keyword aliases come from `keyword_aliases` (case-sensitive, `ORDER BY 1 LIMIT 1`). Option aliases come from `subcmd_aliases` and apply to every keyword (`primary` to `master`) **[01 #12]**, **[07 #7]**.
6. The first comma element is the version when `IsDeploymentVersion` holds, otherwise the version is `latest` **[01 #13]**, **[07 #8]**.
7. `mongos-shard`, `mongos-cfg`, `haproxy-pg`, `haproxy-patroni`, `haproxy-galera` and `pgbouncer` keep the whole rest of the token as `version` **[01 #14]**.
8. `pmm-server` and `coroot-server` always behave as `docker-image` **[01 #15]**.
9. `os:<v>` sets the node OS. `docker-image`, `k3d`, `provider:kubectl` and any `*-operator` keyword switch the node provider **[01 #16]**.
10. `expose=<p>` on an OS keyword publishes `-p <p>` on the node, last one wins **[01 #17]**.
11. Options become parameters exactly as the `ExecuteQueries` SQL resolves them: `always_add`, user value over default, an empty flag takes the default, `version_filter` LIKE on the option value or the version, highest `orderno` per parameter **[01 #18]**, **[07 #6]**.
12. Unpinned and `latest` keywords resolve through `version_series` and log `<kw>: no version given, deploying <s> (newest <LTS|GA> series)` once per keyword **[01 #19]**, **[07 #9]**. The OS filter is a deviation, see 10.
13. `percona-proxysql:<prefix>` and `percona-orchestrator:<prefix>` resolve to the newest matching release for the node OS and arch, logged as `<kw> <v> resolves to <best>` **[01 #21]**, **[07 #10]**.
14. `nodeN` references in option values resolve to IPs and URLs as in section 2.5 of `01-cli-dsl.md`: plain IPs, the PMM URL with `admin:verysecretpassword1%5E`, the MinIO URL by container name on port 9000, node lists for mongos, haproxy and pgbouncer **[01 #22]**, **[02 #13]**.

## 3. Validation and exit codes

1. Validation order: keywords (all errors reported, exit 6), then single quotes and options (all errors, exit 8), then versions (first error, exit 7). All of it happens before the implicit destroy, with the exact messages of section 3.1 of `01-cli-dsl.md` **[01 #23]**, **[07 #11]**.
2. Valid options per keyword are the table rows plus `version` and `expose` **[01 #24]**.
3. Suggestions use byte-wise Levenshtein distance of at most 3 over the same candidate sets **[01 #25]**. Ties are broken deterministically, see 10.
4. Exit codes: 0 success, 1 cobra and fatal errors, 2 Docker permission denied (with the exact message), 4 deploy or operator failure (`ANSIBLE_PROBLEM`), 5 docker-image mixed with other keywords on one node, 6 unknown keyword, 7 unknown version, 8 unknown option. `exec` returns the remote exit code **[01 #27]**, **[02 #24]**.

## 4. Environment variables

1. Read with the same names and meanings: `ANYDBVER_NO_CACHE_IMAGES`, `ANYDBVER_NO_RPM_CACHE`, `ANYDBVER_NO_DNF_SEED`, `ANYDBVER_PROGRESS_INTERVAL`, `ANYDBVER_TC_IMAGE`, `ANYDBVER_PING_IMAGE`, `XDG_CONFIG_HOME`, `XDG_CACHE_HOME`, `USER` **[01 #39]**, **[02 #22]**. The three cache switches control dbLaunch's image cache (section 9).

## 5. Shared state on the host

1. Config lookup: `./.anydbver`, else `$XDG_CONFIG_HOME/anydbver/config`, created with `PROVIDER=docker`. The user name comes from the first `PROFILE=` or `LXD_PROFILE=`, else `$USER`, else `anydbver` **[01 #30]**.
2. Version DB `anydbver_version.db` next to the config, `secret/` next to it, cache in `$XDG_CACHE_HOME/anydbver` **[01 #31]**, **[07 #1]**. dbLaunch reads the same schema unchanged (24 tables) **[07 #2]**.
3. `update` replaces the DB from the anydbver SQL dump; `update <program>` refreshes rows from `download_sites` **[01 #32]**, **[07 #3]**, **[07 #4]**. Source URL: open decision D3.
4. Names: container `[<ns>-]<user>-<node>`, network `[<ns>-]<user>-anydbver`, dots to dashes, k3d cluster names shortened to 32 characters with the 25+6 hash rule **[01 #33]**.
5. `list`, `namespace list`, `destroy` and `namespace delete` find objects by network membership and name suffix **[01 #34]**, so each tool lists, enters and destroys the other's environments.
6. Destroy order: k3d clusters on the network, NFS lazy unmount, unpause, chaos helpers, `docker rm -f -v`, network removal, inventory and chaos state removal **[02 #2]**, **[06 #19]**.
7. The SSH key pair `secret/id_rsa{,.pub}` is created once and installed on every node; nodes SSH to each other as root with it **[02 #12]**, **[02 #28]**.
8. MongoDB keyfiles `secret/<cluster>-keyfile`, `<rs>-keyfile`, `<rs>-keyfile-docker` (uid 1001) **[02 #11]**, **[05 #7]**. Sharing one keyfile across namespaces is a deviation, see 10.

## 6. Deploy sequence

1. Validate, then destroy the namespace unless `--keep` **[02 #1]**.
2. Order as anydbver really does it: k3d clusters, OS containers, docker-image containers and operators in node order, ClickHouse wait, docker-image setup in node order, OS node configuration, Coroot registration **[06 #7]**, **[02 #15]**, **[02 #19]**. dbLaunch may overlap independent work, as long as every node's dependencies are ready before it uses them and the end state is the same.
3. A node listed without keywords gets a container and no configuration **[02 #10]**.
4. "no traditional installations with systemd, skipping ansible" is printed when no OS node has keywords **[02 #16]**.
5. Final success and failure messages, and the exit codes of 3.4. Progress lines: open decision D6.

## 7. OS node state after a deploy

1. Container: image per `os:` value, hostname `nodeN`, the `docker run` flags, mounts and capabilities of section 1.4 of `02-deploy-engine.md` (privileged, `--cgroupns=host`, tmpfs `/tmp`, `/run`, `/run/lock`, `/vagrant/secret`, `/nfs`, `/sys/fs/cgroup`), `--memory` and `--cpus` **[02 #4]**, **[02 #5]**, **[02 #7]**, **[02 #27]**. Base image source: open decision D1.
2. systemd as PID 1, sshd and `rc-local` enabled, EPEL on el8, `yq` on EL and SLES **[02 #29]**.
3. Common preamble state: `sudo`, `iproute`, newest `ca-certificates` on EL, `/vagrant/{tools,configs,Docker/tools}`, `alias ll` in `/root/.bash_profile`, `percona-release` where a Percona product is installed **[02 #17]**, **[03 #28]**, **[05 #27]**, **[05 #28]**.
4. Packages: the version row is chosen by the role query (`version LIKE`, OS, arch, numeric order, `LIMIT 1`). The package list, repository, repo file, enable string, unit and config file come from that row **[07 #12]**, **[07 #13]**. The separator in the LIKE is a deviation, see 10.
5. Per-keyword state, as listed in the contract items of the family notes:
   - MySQL family: users, grants, `/root/.my.cnf`, CNF append, `server_id` from the IP, replication, GR, router, PXC, MariaDB, ProxySQL, Orchestrator, sysbench, HAProxy **[03 #1-28]**.
   - PostgreSQL family: repos, data and config paths, units, `pg_hba.conf`, `/root/.pgpass`, streaming and logical replication, TDE, Vault, clustercheck, repmgr, pgBackRest (stanza `db`), Patroni, Barman, pgbouncer, HAProxy, PMM, Kerberos **[04 #1-29]**.
   - MongoDB and others: `mongod.conf`, user `dba`, shell rc files, keyfiles, replica sets, sharding, PBM, mongot, PMM client, LDAP, Kerberos, NFS, OS MinIO, ClickHouse **[05 #1-28]**.
6. State that the built-in checks and the skill rely on: password-less `mysql` and `psql` as root inside nodes, `/usr/local/bin/run_sysbench.sh`, HAProxy stats on 8404, pgbouncer on 6432, mongot health on 8080, `pbm status` in a login shell **[07 #17]**.

## 8. Query command output

1. `list`, `namespace list` and `container list` formats **[01 #34]**.
2. `versions`: overview, detail, `--latest`, `--all`, `--json`, `--os`, `--arch`, byte for byte, including the U+2014 character in the detail header, the two-space `tip: deploy with  <kw>:<v>` lines and `null` for empty JSON lists **[01 #28]**, **[01 #29]**, **[07 #14]**.
3. `deploy help`, `deploy help <kw>`, `deploy help keywords`, exit 0, before any validation **[01 #38]**, **[07 #15]**.
4. `test list` prints `Test {id:<n> name:<name> cmd:<cmd>}` per test. `test <pattern>` filters with SQL `LIKE`, rewrites `./anydbver` and `anydbver ssh`, and prints `SKIPPED`, `FAILED`, `DEPLOYED`, `PASSED`, `test case FAILED`, with logs in `$XDG_CACHE_HOME/anydbver/test_results/` **[01 #37]**, **[07 #16]**.
5. `exec` defaults to `node0` and `/bin/bash --login`, and uses `-it` only when stdin is a terminal **[01 #35]**.

## 9. docker-image and kubectl providers

1. docker-image keyword set, default images, tag resolution, `docker run` flags, credentials and per-keyword options and setup as in section 2 of `06-image-k8s-chaos.md` **[06 #1-6]**.
2. PMM server ports, `port=` mapping, readiness and login loop **[06 #10]**. MinIO TLS by default with the cfssl helper and bucket `backup` **[06 #11]**. ClickHouse configuration and Keeper selection **[06 #12]**. Coroot containers, sidecar names and registration **[06 #13]**.
3. Global `-m` is not applied to docker-image nodes **[06 #4]**.
4. k3d create command line, naming, agents, `cpus=`, `registry-cache=`, 600 s timeout **[06 #14]**.
5. Operators: the same sources, versions, CR contents, waits, MinIO and PMM wiring as `run_k8s_operator.py`, driven by the 79 `k8s_arguments` rows **[06 #15]**, **[06 #16]**, and `06b-k8s-operator-notes.md`.
6. PMM HA port-forward and banner, Everest flow and banner **[06 #17]**.
7. `chaos`: subcommands, flags, defaults, aliases, messages, helper names, image defaults (`gaiadocker/iproute2`, `busybox`), state file, dead-man behaviour, web UI **[06 #18]**.

## 10. Deviations from anydbver

dbLaunch fixes every anydbver bug instead of reproducing it (decision of 2026-12-18). Each fix is a deviation from the items above. The list, with locations and the fix for each, is `docs/ANYDBVER_ISSUES.md`. The harness treats a difference covered by an issue ID as expected, and only that difference.

Deviations that change items above:

| Contract item | anydbver behaviour | dbLaunch behaviour | Issue |
|---|---|---|---|
| 2.12 | Unpinned default ignores the node OS | Newest lts/ga series that exists for the node OS and arch | 1.1, 7.4 |
| 2.12 | Comma-form tokens lose options when pinned | Options kept | 1.2 |
| 3.1 | docker-image mixing exits 5 after destroy | Exits 5 in validation, before destroy | 1.4 |
| 3.1 | References to undefined nodes, unknown OS, unsupported OS or option combinations fail late or never | Fail in validation, before destroy, with exit 7 (version or OS) or 8 (option) | 1.7, 1.8, 2.1, 3.10, 3.11, 5.13, 5.14, 6.1 |
| 3.3 | Ties broken by Go map order | Lowest distance, then alphabetical | 1.5 |
| 3.4 | docker-image setup failures exit 1 or 0 | Exit 4 | 6.8 |
| 5.8 | One keyfile for every replica set on the host | Keyfile per namespace and cluster | 2.10 |
| 6.2 | Containers created sequentially, in random order | Created in parallel, IPs assigned in node order | 1.5 |
| 7.4 | `LIKE '<v>%'` matches `17.1` to `17.12` | Matches `<v>` exactly or `<v>` followed by `.` or `-` | 5.1 |
| 7.5 | Bugs in sections 3 to 6 of the issues report | Fixed | 3.x, 4.x, 5.x, 6.x |
| `destroy <ns>` | Argument ignored | Argument used as the namespace | 1.3 |
| `test` | Ignores `-n`, always exits 0 | Uses `-n`, exits non-zero on failure | 7.7, 7.8 |

## 11. Open decisions that affect this contract

These are listed with recommendations in `docs/ANALYSIS.md` section 7: base images (D1), package freshness (D2), version DB source and version nag (D3), branding inside messages (D4), `test` and the shared test tables (D5), progress output, `playbook`, `shell` and `--verbose` (D6), unreachable features (D7), the k8s path (D8), fast mode for keywords without an image (D9), and the agent skill copy (D10).
