# TODO

Work decided but not done yet. Each item says what a user would deploy.

## Windows nodes

PostgreSQL runs on `os:win2022` (see "Windows nodes" in `instructions.md`). Next:

1. **MySQL and Percona Server on Windows.** `os:win2022 mysql:8.4`, from Oracle's MSI or ZIP, with `master=` replication between Windows nodes and from Linux (MySQL replicates across operating systems).
2. **MongoDB on Windows.** `os:win2022 mongodb:8.0,replica-set=rs0`, from MongoDB's MSI. Percona Server for MongoDB has no Windows build.
3. **Windows Server 2025.** `os:win2025`: it ships OpenSSH, so the base disk skips the MSI.
4. **Logical replication between Windows and Linux.** `pg:17 node1 os:win2022 pg:17,master=node0,wal=logical`, a common path off Windows.
5. **Cached disks in `dblaunch images`.** List and remove the `dblaunch-windows-*` volumes the way node images are.
6. **Faster Windows replicas.** A Windows primary takes about 25 s to serve a base backup of an empty cluster (10 s for the checkpoint, though a manual `CHECKPOINT` takes 0.15 s, and 13 s to send 40 MB), from Linux too. Find out why before blaming Windows.
