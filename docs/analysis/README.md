# Phase 0 analysis notes

Detailed notes behind `docs/ANALYSIS.md` and `docs/CONTRACT.md`, one file per area of anydbver v0.1.58 (commit `4ed34c7`). Every claim cites `path:line` in the anydbver checkout at `../anydbver`.

| File | Area |
|---|---|
| `01-cli-dsl.md` | CLI surface, DSL parser, validation, version resolution, naming, host state, exit codes |
| `02-deploy-engine.md` | Deploy flow, containers, base images, Ansible runner, inventory, caches, where the time goes |
| `03-mysql-family.md` | MySQL, Percona Server, PXC, MariaDB, router, ProxySQL, Orchestrator, XtraBackup, sysbench, HAProxy |
| `04-postgresql-family.md` | PostgreSQL, Percona PG, Patroni, etcd, repmgr, pgBackRest, Barman, pgbouncer, HAProxy for PG |
| `05-mongodb-and-others.md` | MongoDB, PSMDB, PBM, mongot, sharding, ClickHouse, LDAP, Kerberos, PMM client, MinIO client, NFS, Valkey, unreachable roles |
| `06-image-k8s-chaos.md` | docker-image provider, k3d and operators, chaos, Everest, fast-mode coverage |
| `07-version-db-tests.md` | Version database, built-in tests, help examples, agent skill dependencies |
