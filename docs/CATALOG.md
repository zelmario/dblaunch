<p align="center"><img src="images/logo.png" alt="dbLaunch" width="320"></p>

# Version catalogue

A deploy such as `ps:8.4 node1 psmdb` must turn each keyword and version into one exact set of packages for the node's OS and architecture. anydbver reads that from its SQLite database. dbLaunch builds its own catalogue from the vendors' repository metadata, so it never depends on anydbver's data, and it can be rebuilt at any time to pick up new releases.

The code is in `internal/catalog` (file format, loader, resolver) and `cmd/dblaunch-catalog` (generator).

## 1. File format

One JSON document, usually gzip compressed (`catalog.json.gz`). `catalog.Load` reads both forms and rejects a file whose `schema_version` is not the one the binary knows (`catalog.SchemaVersion`, currently 1).

```json
{
 "schema_version": 1,
 "generated": "2026-12-18T21:40:00Z",
 "products": {
  "percona-server": {
   "keyword": "percona-server",
   "display": "Percona Server for MySQL",
   "series": [{"name": "9.7", "status": "lts"}, {"name": "8.4", "status": "lts"}, {"name": "8.0", "status": "eol"}],
   "releases": [{
    "version": "8.4.13-13",
    "series": "8.4",
    "os": "el9",
    "arch": "x86_64",
    "repo": {
     "kind": "rpm",
     "name": "ps-84-lts-release",
     "base_url": "https://repo.percona.com/ps-84-lts/yum/release/9/RPMS/x86_64/",
     "gpg_key": "https://repo.percona.com/yum/PERCONA-PACKAGING-KEY"
    },
    "packages": ["percona-server-server-8.4.13-13.1.el9.x86_64", "percona-server-client-8.4.13-13.1.el9.x86_64", "..."],
    "package_version": "8.4.13-13.1.el9",
    "extras": {"rocksdb": ["percona-server-rocksdb-8.4.13-13.1.el9.x86_64"], "mysql-router": ["..."]}
   }]
  }
 }
}
```

Fields of a release:

| Field | Meaning |
|---|---|
| `version` | The version users type and `versions` lists. Upstream version plus the vendor build (`8.4.13-13`, `17.2-1`, `8.0.40-17`). ClickHouse keeps its four-part version without a build (`26.8.2.29`). |
| `series` | The release line (`8.4`, `17`, `2`) that `series` gives a status to. |
| `os`, `arch` | `el7`, `el8`, `el9`, `el10`, `sles15`, `focal`, `jammy`, `noble`, `bookworm`; `x86_64` or `aarch64`. |
| `repo` | How to enable the vendor repository. `kind` is `rpm`, `deb` or `tarball` (a vendor with no repository, where `base_url` is the download URL); `rpm` covers dnf and yum on EL and zypper on `sles15` (the same rpm-md metadata, written to `/etc/zypp/repos.d` instead of `/etc/yum.repos.d`). For rpm, `base_url` is resolved for the OS and arch and `module` names the el8 AppStream module to disable first (`mysql`, `postgresql`, `mariadb`). For deb, `base_url`, `suite` and `comps` make the `deb` line. `name` is the repo id (`ps-84-lts-release` is what `percona-release enable ps-84-lts release` creates). `gpg_key` is the signing key URL. For rpm it may hold several URLs separated by spaces, which `gpgkey=` accepts in dnf, yum and zypper, when a vendor signed one repository's builds with different keys (PGDG on aarch64, MariaDB before 2021). An rpm repository with an empty `gpg_key` has unsigned packages and is installed with `gpgcheck=0` (PGDG 10 and older). deb always has exactly one key. |
| `packages` | Exact package specs, main package first. rpm: `name-[epoch:]version-release.arch`, which dnf installs as that exact build. deb: `name=[epoch:]version`. |
| `package_version` | The main package's version as `rpm -q` or `dpkg-query` prints it, so a node can be checked after install. Added to the original type for `verify`. |
| `extras` | Optional packages per DSL feature (`rocksdb`, `mysql-router`, `mysql-shell`, `garbd`), pinned the same way, installed only when the deploy asks for the feature. Added to the original type because several options install packages of the same release. |

Releases are sorted newest first, then by OS and arch, so two runs over the same metadata produce the same file.

## 2. Resolving a version

`(*Catalog).Resolve(keyword, spec, os, arch)` returns the release a spec means on one platform. The keyword is canonical: the DSL resolves aliases (`ps`, `pg`, `psmdb`) before it asks.

1. `""` or `latest`: the newest release of the newest **lts** series that has a release for this OS and arch. When no lts series has one, the newest **ga** series. `preview` and `eol` series are never picked. So on el8 an unpinned `postgresql` is 18 (PGDG builds no 19 for el8), and an unpinned `percona-xtradb-cluster` is 8.4 (9.7 is marked preview).
2. Anything else: the release whose version equals the spec, else the newest release whose version starts with `spec.` or `spec-`. `8.4` matches `8.4.13-13`, `8.0.40` matches `8.0.40-31` before `8.0.40-3`, and `8.4.1` never matches `8.4.13`. Explicit specs reach eol and preview series too.

Ordering is natural: digit runs compare as numbers (`8.4.10` > `8.4.9`, `8.0.40-31` > `8.0.40-3`, `26.10` > `26.9`).

Errors are typed, and match sentinels with `errors.Is`:

| Error | Sentinel | When | Extra data |
|---|---|---|---|
| `*UnknownProductError` | `ErrUnknownProduct` | the keyword is not in the catalogue | `Known`: every keyword |
| `*NoPlatformError` | `ErrNoPlatform` | the product has nothing for this OS and arch | `Available`: the `os/arch` pairs that do |
| `*NoVersionError` | `ErrNoVersion` | nothing matches the spec here | `Nearest`: closest release on this platform; `Elsewhere`: `os/arch` pairs where the spec does match |

`(*Catalog).Versions(keyword, os, arch)` lists releases newest first; an empty OS or arch lists every platform.

## 3. Series status

`internal/catalog/series.json` is curated by hand and embedded in the binary. It says which series are `lts`, `ga`, `preview` or `eol`, from vendor lifecycle pages, reviewed against the series list in `docs/PARITY_SEED.md` so an unpinned keyword deploys the same series as anydbver. A series found in the repositories but missing from the file is marked `eol` when it is older than the newest listed series and `ga` when newer, and the generator prints a warning so the file gets updated. Products with no entry (`percona-proxysql`, `percona-orchestrator`, `percona-haproxy`, `sysbench`) mark every series `ga`, so `latest` is simply the newest release.

## 4. Sources per product

The generator reads dnf metadata (`repodata/repomd.xml`, then the `primary.xml` it points to) and apt indexes (`dists/<suite>/<comps>/binary-<arch>/Packages.gz`, `.bz2` or plain). Each repository is tried for every OS and arch; a 403, 404 or 410 means the vendor does not publish that combination, and it is skipped.

| Product | RPM repositories | DEB repositories | Main package and pinned companions |
|---|---|---|---|
| `percona-server` | repo.percona.com `ps-97-lts`, `ps-84-lts`, `ps-8x-innovation`, `ps-80`, `ps-57`, `ps-56`, then the original `percona` repository for 5.5 | same names, `/apt` | `percona-server-server`, `-client`, `-shared` (`Percona-Server-*-57` for 5.x), icu data and shared-compat when built; extras rocksdb, mysql-router, mysql-shell |
| `percona-xtradb-cluster` | `pxc-97-lts`, `pxc-84-lts`, `pxc-80`, `pxc-57`, `pxc-56` | same | `percona-xtradb-cluster-server`, `-client`, `-shared`; extras garbd, mysql-router |
| `percona-server-mongodb` | `psmdb-83`, `-80`, `-70`, `-60`, `-50`, `-44`, `-42`, `-40`; for 3.6 and older `psmdb-36` and the original `percona` repository | `psmdb-83` to `psmdb-40` | `percona-server-mongodb-server`, `-mongos`, meta package and shell when built, tools at the same or the newest older build, newest `percona-mongodb-mongosh`. 3.6 and older: `Percona-Server-MongoDB-NN-server`, `-mongos`, `-shell`, `-tools` (no `-NN` for 3.0) |
| `percona-backup-mongodb` | `pbm` | `pbm` | `percona-backup-mongodb` |
| `postgresql` | download.postgresql.org `yum/<major>/redhat/rhel-<N>-<arch>`, then yum-archive.postgresql.org `<major>/redhat/rhel-<N>-<arch>`, majors 9.5 to 19. sles15: download.postgresql.org `zypp/<major>/suse/sles-15-<arch>` (x86_64 only, majors 14 to 18 today) | apt.postgresql.org `<codename>-pgdg`, then apt-archive.postgresql.org `<codename>-pgdg-archive` (8.2 and later) | `postgresqlNN-server`, `postgresqlNN`, `-libs`, `-contrib`; deb `postgresql-NN` (`postgresql-9.6` before 10), `postgresql-client-NN`, newest `postgresql-common` |
| `percona-postgresql` | `ppg-19` to `ppg-11` | same | `percona-postgresqlNN-server`, `percona-postgresqlNN`, `-libs`, `-contrib`; deb `percona-postgresql-NN`, `-client-NN` |
| `mysql` | repo.mysql.com `mysql-9.7-community`, `mysql-innovation-community`, `mysql-8.4-community`, `mysql-8.0-community`, `mysql-5.7-community`, `mysql-5.6-community` | repo.mysql.com `/apt/<debian or ubuntu>`, components `mysql-9.7-lts`, `mysql-innovation`, `mysql-8.4-lts`, `mysql-8.0` | `mysql-community-server`, `-client`, `-common`, `-libs`, plugins and icu data when built; extra mysql-router |
| `mongodb` | repo.mongodb.org `yum/redhat/<N>/mongodb-org/<series>/<arch>` for 9.0, 8.3, 8.2, 8.0, 7.0, 6.0, 5.0, 4.4 | `apt/ubuntu` (multiverse), `apt/debian` (main) | `mongodb-org-server`, `-mongos`, the meta and tools packages of the same build, newest `mongodb-mongosh` and `mongodb-database-tools` |
| `mariadb` | archive.mariadb.org `mariadb-<version>/yum/rhel<N>-<amd64 or aarch64>`, one repository per version, every version from 10.1 on | `mariadb-<version>/repo/<debian or ubuntu>` | `MariaDB-server`, `-client`, `-common`, `-shared`, newest `galera-4`, or `galera` (3) when the repository has no `galera-4` (10.3 and older) |
| `alisql` | GitHub releases of alibaba/AliSQL, read from the GitHub API: one generic Linux tarball (glibc 2.17) per arch. The tarballs link OpenSSL 1.0 and ncurses 5, so the catalogue lists them for el7 and el8 only (EL8 has both in compat packages). The release's `repo.kind` is `tarball`, `base_url` the tarball URL and `packages` the directory it unpacks to | same | the tarball |
| `clickhouse` | packages.clickhouse.com `rpm/stable` (one repository for every EL and arch) | `deb` suite `stable` | `clickhouse-server`, `-client`, `-common-static` |
| `percona-xtrabackup` | `pxb-97-lts`, `pxb-84-lts`, `pxb-8x-innovation`, `pxb-80`, `pxb-24`, then `percona` for 2.2 and 2.3 | same, without `percona` | `percona-xtrabackup-NN`, or `percona-xtrabackup` for 2.2 and 2.3 |
| `pmm-client` | `pmm3-client`, `pmm2-client`, then `percona` for PMM 1 | same, without `percona` | `pmm-client` or `pmm2-client` |
| `percona-proxysql` | `proxysql`, then `percona` for 1.x | same, without `percona` | `proxysql`, `proxysql2` or `proxysql3` |
| `percona-orchestrator` | `pdps-8.0`, `pdps-84-lts`, `pdps-97-lts` | same | `percona-orchestrator`, `-cli`, `-client` |
| `percona-haproxy` | `pdpxc-97-lts`, `pdpxc-84-lts`, `pdpxc-8.0` | same | `percona-haproxy` |
| `percona-search-mongodb` | `ps4m` | same | `percona-search-mongodb` |
| `sysbench` | `sysbench`, then `percona` for 0.5 | same, without `percona` | `sysbench` |
| `patroni`, `pgbackrest`, `pgbouncer` | `ppg-19` down to `ppg-11` | same | `percona-patroni`, `percona-pgbackrest`, `percona-pgbouncer` |
| `barman` | PGDG `common` | PGDG and its archive | `barman` (with `barman-cli`, `python3-barman`) |

How a release is assembled:

- One release per vendor version of the main package; when a vendor rebuilt it (`3.1.el9` and `3.2.el9`), the highest build wins. When two repositories hold the same version for one platform, the first one in the table wins.
- Required companions must exist at exactly the main package's version and release, or the release is dropped.
- On deb, every dependency written as `pkg (= version)` that the same index holds is pinned too, recursively. apt does not backtrack, so a pinned server whose client is left unpinned fails to install.
- Debian pre-releases (`19~beta1`, `~rc`) are skipped. Packaging suffixes such as `+maria~ubu2204` are not part of `version`, only of the package specs.
- **PGDG archives.** PGDG removes a major from download.postgresql.org once it is end of life (the URL answers 410) and keeps it, with every older build, on yum-archive.postgresql.org. Each major is read from the live repository first, then from the archive, so `os:el8 pg:12` resolves to `12.22-1` in `pgdg12-archive`. PGDG signs el7 and aarch64 builds with their own keys, so `gpg_key` depends on the OS and arch. Builds of 10 and older are unsigned on x86_64 and signed with a key PGDG no longer publishes on aarch64, so their repositories have no `gpg_key`.
- **MariaDB.** archive.mariadb.org keeps one repository per version. Before reading one, the generator reads the version's `yum/` and `repo/<distro>/dists/` directory listings, which name the platforms it was built for, and skips the others without a request.
- **New series.** Each run reads the vendors' indexes: the top-level listing of repo.percona.com (one repository per series: `psmdb-90`, `ppg-20`, `ps-108-lts`), download.postgresql.org's majors, MongoDB's series (through the S3 API behind repo.mongodb.org) and repo.mysql.com's LTS streams. A Percona repository that matches a product's naming pattern, or a PGDG, MongoDB or MySQL series newer than the newest known one, is read too, and the run logs `new ... series`. So a new series reaches the nightly catalogue the day the vendor publishes it, with the status `series.json` gives unlisted series and a warning to classify it. When an index cannot be read, the run uses the series the generator knows.
- **Legacy Percona repository.** PS 5.5, PSMDB 3.0 to 3.6, XtraBackup 2.2 and 2.3, PMM 1, ProxySQL 1.x and sysbench 0.5 live only in the original `percona` repository (`repo.percona.com/percona/yum/release/<N>/RPMS/<arch>/`), which percona-release names `percona-release`. It is read last for those products.

## 5. Regenerating

Run from the repository root:

```
$ go run ./cmd/dblaunch-catalog -o catalog.json.gz
```

Flags: `-products percona-server,postgresql` limits the products, `-base catalog.json.gz` keeps the other products of an existing file (to refresh one product without reading every repository), `-os el9,jammy` and `-arch x86_64` limit the platforms, `-min-series percona-server=8.0,postgresql=15` drops older series, `-v` logs every repository. The summary line gives the release count, file size, requests and time.

The sample used by the tests:

```
$ go run ./cmd/dblaunch-catalog -o internal/catalog/testdata/catalog-sample.json.gz \
    -products percona-server,percona-server-mongodb,postgresql,percona-xtradb-cluster -os el8,el9 -arch x86_64
```

To check a new file against the combinations the generator once missed (PGDG end-of-life majors, sles15, MariaDB 10.1 to 10.4, PSMDB 3.0 to 4.2):

```
$ DBLAUNCH_CATALOG_CHECK=$PWD/catalog.json.gz go test ./internal/catalog -run Parity -v
```

HTTP cache: responses are kept under `-cache`. The default is `$DBLAUNCH_CATALOG_CACHE` when set, else `dblaunch/catalog-http` under the user cache directory (`$XDG_CACHE_HOME`, else `~/.cache` on Linux; `~/Library/Caches` on macOS), else under the system temporary directory. Every run without `-cache` shares it, so a second run reuses the first one's downloads; the summary line ends with the cache directory it used. A run with another `-cache` starts cold: that is why one regeneration reported 3784 requests and 0 served from cache. Checksum-named repodata files and everything under archive.mariadb.org (repositories and directory listings of released versions) never change, so they are reused forever, 404 answers included. Everything else is reused without a request while it is younger than `-max-age` (default 6h), then revalidated with `If-None-Match` and `If-Modified-Since`. Requests run concurrently, at most `-per-host` (default 4) per host, with retries on network errors and 5xx answers.

Measured on 2026-12-18 on the maintainer's workstation (WSL2), every product, all nine OSes, both arches:

| Run | Time | Requests | Downloaded |
|---|---|---|---|
| Cold, empty cache | 10 min 6 s | 6336 | 158 MB |
| Warm, within `-max-age` | 12 s (parsing only) | 0 (6336 from cache) | 0 |
| Revalidate everything (`-max-age 0`) | 51 s | 1394 (773 not modified) | 5.7 MB |
| Default cache, after an earlier run | 22 s | 33 | 0.1 MB |

The cold and warm outputs are identical apart from `generated`. The full output holds 23,655 releases: 14.3 MB of JSON, 0.32 MB gzip compressed. ClickHouse accounts for 12,384 of them (about 790 builds on every platform), PostgreSQL for 2,795 and MariaDB for 2,043. The cache takes 187 MB. In the cold run, most of the time goes to archive.mariadb.org, which serves slowly and needs one request per MariaDB version and platform, plus three directory listings per version (about 380 versions from 10.1 on).

## 6. Known gaps

Checked on 2026-12-18 against every (series, OS, arch) combination in anydbver's version tables (631 combinations, read from a copy of its SQLite database with a throwaway script that is not part of the repository): the catalogue covers all of them. The previous catalogue missed 107.

1. **Not in the catalogue yet:** docker-image tags (`pmm-server`, `minio`, the `docker-image` option), Kubernetes operator versions, `mydb`, and the PostgreSQL ecosystem tools that anydbver installs unversioned (`patroni`, `pgbackrest`, `pgbouncer`, `barman`, `repmgr`, `etcd`). Image tags need a registry source, not package metadata.
2. **Valkey on OS nodes:** anydbver installs Valkey only with `docker-image`; without it the playbook pre-check fails (`docs/analysis/05-mongodb-and-others.md` section 4.5). No vendor repository of Valkey packages exists; EPEL and the distributions carry it, unversioned per release. It stays a docker-image product.
3. **PGDG el10** publishes `primary.xml` compressed with zstd only, which the Go standard library cannot read. For those repositories the generator reads the RPM file names from the directory listing instead. File names carry no epoch, so those package specs have none (PGDG packages use epoch 0, and dnf matches a spec without epoch).
4. **PGDG deb archive:** a release found only in `<codename>-pgdg-archive` has that repository in `repo`. Its unpinned dependencies (`postgresql-common`, `libpq5`) may need the live `<codename>-pgdg` repository too, so the installer should enable both, as anydbver does.
5. **Unsigned PGDG 10 and older:** those rpm repositories have no `gpg_key`, so the installer must turn the signature check off for them. They are still fetched over HTTPS from PGDG.
6. **sles15** has PostgreSQL only. anydbver accepts `os:sles15` but fails in the playbook for every product, so it offers nothing else there. PGDG builds sles15 for x86_64 only. MySQL, MongoDB, MariaDB and ClickHouse publish SUSE repositories and can be added the same way (`suseToo` on the rpm source) when needed. PGDG's SUSE release numbers start with `42` (`17.12-420001PGDG.sles15.7`), so the sles15 version is `17.12-420001`, not `17.12-1`; `pg:17` and `pg:17.12` resolve on every OS.
7. **Percona deb GPG key:** `gpg_key` points at the same `PERCONA-PACKAGING-KEY` file as rpm. On deb nodes the key must be stored as an apt keyring.
8. **Version strings differ between rpm and deb for some vendors.** MongoDB deb has no build (`9.0.9` against `9.0.9-1` on rpm), and Percona Distribution for PostgreSQL deb puts the Percona build after a `+` (`19.0.1-1` against `19.0.1-11`). A spec such as `9.0.9` or `19.0` resolves on both.
9. **PSMDB on deb:** `percona-server-mongodb-tools` is versioned `100.x` on deb, unrelated to the server, so it is pinned only when a pinned package depends on it with `=`.
10. **MySQL apt** repositories keep only the newest build of each stream, so deb nodes have a handful of MySQL versions, not the history.
11. **ClickHouse on el7:** the rpm repository is not OS specific, so el7 gets every ClickHouse release, although anydbver lists none for el7. Whether those binaries run on el7 is not verified.
12. **Unpinned helpers:** `mongosh`, `mongodb-database-tools`, `galera-4` and `postgresql-common` are pinned to the newest build at generation time, not to a build that belongs to the release.
13. xz-compressed metadata is not supported. No vendor in the table uses it today.

Gap 1 blocks parity with anydbver (CLAUDE.md rule 5) and is tracked for Phase 2.

## 7. How a deploy gets the catalogue

The binary embeds a snapshot (`internal/catalog/builtin/catalog.json.gz`, 0.32 MB, 23,655 releases), so a fresh install deploys with no setup. `dblaunch update`, with no arguments, downloads the newest published catalogue into `~/.local/share/dblaunch/catalog.json.gz` (`$DBLAUNCH_HOME` or `$XDG_DATA_HOME` move it). Deploys use whichever of the two was generated last. `DBLAUNCH_CATALOG_URL` points `update` at another URL or a local file, for testing the generator.

The default URL is a rolling `catalog` release of the dbLaunch repository. It is not published yet, so until then `update` reports the download error and deploys keep using the built-in snapshot.
