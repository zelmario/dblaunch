# Windows nodes

A customer runs PostgreSQL on Windows Server, and the problem does not show up on Linux: a service that does not start after an upgrade, a path with spaces in `archive_command`, a permission on the data directory. To reproduce it you need Windows, and installing a Windows VM by hand takes an afternoon.

dbLaunch deploys Windows Server 2022 nodes with the same command as any other node. This page covers PostgreSQL, the only database Windows nodes run for now (dbLaunch 0.3.11 and later).

```
$ dblaunch deploy os:win2022 pg:17 node1 os:win2022 pg:17,master=node0
$ dblaunch verify
node0              Windows answers over SSH              ok  3.1s
node0  postgresql  PostgreSQL 17.12 for Windows answers  ok  3.2s
node1              Windows answers over SSH              ok  3.1s
node1  postgresql  PostgreSQL 17.12 for Windows answers  ok  3.2s
node1  postgresql  node1 streams from node0              ok  2.7s
All 5 checks passed.
```

## How it works

Windows cannot run as a container on a Linux host, so each node is a virtual machine. The [dockur/windows](https://github.com/dockur/windows) image runs it with QEMU and KVM inside a container, which keeps everything else the same: the node sits on the namespace network, has its container name, and `destroy` removes it.

Installing Windows takes minutes, so dbLaunch installs it once and copies the disk:

1. **The base disk.** dockur downloads Microsoft's Windows Server 2022 evaluation ISO and installs it unattended. At the first logon, dbLaunch installs OpenSSH with a key of your host (`~/.local/share/dblaunch/windows/id_ed25519`), turns off Windows Update and the firewall, and sets the time zone to UTC.
2. **The product disk.** A copy of the base disk boots, and dbLaunch installs PostgreSQL from the EDB installer, the one Windows users download. PostgreSQL listens on every address and accepts password logins from the network, as on the Linux nodes.
3. **The node disk.** Every node gets its own copy of the product disk and boots from it.

The disks are Docker volumes named `dblaunch-windows-*`. They are sparse: a 64 GB disk takes about 10 GB on the host. A copy takes seconds.

Timings on our test box (Intel i9-12900H, 32 GB):

| Deploy | Time |
|---|---|
| First deploy on a host: ISO download (5 GB), Windows install, PostgreSQL install | 4 + 5 + 4 minutes |
| A bare Windows node, disks cached | 23 s |
| Two PostgreSQL nodes, the second a streaming replica, disks cached | 65 s |

A new PostgreSQL version builds its own product disk (4 minutes) on the cached base disk.

## Before you start

Check these once per host:

- **KVM on the Docker host.** The virtual machines need `/dev/kvm`. On Linux it exists when virtualization is on in the BIOS. Docker Desktop with WSL 2 passes it to containers. Docker Desktop on a Mac has none, so Windows nodes do not run there. `dblaunch doctor` reports it on Linux:

  ```
  ok    KVM                   /dev/kvm exists, Windows nodes (os:win2022) work
  ```

- **An x86_64 host.** `plan` refuses Windows nodes on arm64.
- **The OpenSSH client** (`ssh` and `ssh-keygen`) on the machine you run dblaunch from. dbLaunch runs every command on Windows over SSH.
- **4 GB of RAM per node.** `--memory 8g` gives each node 8 GB.
- **Disk:** about 20 GB for the cached disks, 10 GB per node, and 1 GB for the dockur image. `docker system df` lists each disk at 64 GB, which is its size inside Windows, not what it takes on the host.
- **Internet access** from the host and from Windows: the ISO comes from Microsoft, OpenSSH from GitHub, and PostgreSQL from `get.enterprisedb.com`.

## Deploy

PostgreSQL takes three options on Windows:

| Option | What it does |
|---|---|
| `master=nodeN` | Streaming replica of nodeN, with `pg_basebackup`. The source must be a Windows node too. |
| `password=` | Password of the `postgres` user. The default is `secret`. |
| `sql=` | An SQL file to run on the primary, from an http or https URL. |

Some examples:

```
# One node, the newest PostgreSQL 17
dblaunch deploy os:win2022 pg:17

# A pinned version, with your password and an SQL file
dblaunch deploy os:win2022 pg:16.11,password=abc,sql=https://example.com/schema.sql

# A primary and two replicas
dblaunch deploy os:win2022 pg:17 node1 os:win2022 pg:17,master=node0 node2 os:win2022 pg:17,master=node0

# Windows next to Linux: a Linux node with tools that reach the Windows server
dblaunch deploy os:win2022 pg:17 node1 pg:17

# Windows alone, to install something yourself
dblaunch deploy os:win2022
```

`os:windows-server-2022`, `os:windows2022` and `os:ws2022` are the same as `os:win2022`.

`plan` refuses what Windows nodes do not run yet, before anything is downloaded, with exit code 8:

```
$ dblaunch plan os:win2022 pg:17,wal=logical
Error: node0: postgresql,wal is not supported on Windows yet
  On Windows, postgresql takes version, master, password, sql.
```

## Get into a node

`dblaunch info` prints the ways in for each Windows node:

```
node0 (win2022, 172.19.0.2): postgresql 17.12
  To connect to PostgreSQL:        dblaunch exec node0 -- psql
  PostgreSQL:                      172.19.0.2:5432, user postgres, password secret
  To open PowerShell on the node:  dblaunch exec node0
  Remote Desktop:                  localhost:32781 from this host, user dba, password secret
  Screen in a browser:             http://localhost:32782/
```

### PowerShell

`dblaunch exec node0` opens a PowerShell session as `dba`, an administrator. With a command, it runs it and returns its exit code:

```
$ dblaunch exec node0 -- Get-Service postgresql*

Status   Name               DisplayName
------   ----               -----------
Running  postgresql-x64-17  postgresql-x64-17 - PostgreSQL Serv...
```

Several arguments are a program and its arguments, each passed as one, so SQL with spaces works:

```
$ dblaunch exec node1 -- psql -c "insert into t values (1)"
ERROR:  cannot execute INSERT in a read-only transaction
$ echo $?
1
```

One argument is a PowerShell line as you would type it, pipes included. Put it in single quotes in bash so the backslashes reach Windows:

```
$ dblaunch exec node0 -- '(Get-CimInstance Win32_OperatingSystem).Caption'
Microsoft Windows Server 2022 Standard Evaluation
```

### psql

`psql` is on the PATH, and `PGUSER` and `PGPASSWORD` are set for every session, so `dblaunch exec node0 -- psql` logs in without a prompt. From a Linux node, or from this host on Linux, connect to the node address on port 5432:

```
$ dblaunch exec node1 -- psql -h 172.19.0.2 -U postgres -tAc 'select version()'
PostgreSQL 17.12 on x86_64-windows, compiled by msvc-19.44.35230, 64-bit
```

The Linux node has to run PostgreSQL itself, or another keyword that brings `psql`, as in `os:win2022 pg:17 node1 pg:17`.

### Remote Desktop and the screen

Use Remote Desktop when you need the Windows tools: Event Viewer, the Services console, pgAdmin, or what the customer did by hand. Connect `mstsc` on Windows, or the Windows App on a Mac, to the `localhost` port `info` shows, as `dba` with password `secret`.

The screen in a browser needs no client. Open the URL `info` shows.

Both ports listen on 127.0.0.1 only. When Docker runs on another machine, open a tunnel to it first, with the ports from `info`:

```
ssh -L 32781:127.0.0.1:32781 -L 32782:127.0.0.1:32782 user@docker-host
```

## Troubleshoot PostgreSQL on Windows

The EDB installer puts PostgreSQL in `C:\Program Files\PostgreSQL\<major>`, with the data directory in `data` below it, and runs it as the service `postgresql-x64-<major>` under the `NetworkService` account.

Read the server log. EDB turns on the logging collector, so the log lives in `data\log`:

```
$ dblaunch exec node0 -- "Get-ChildItem 'C:\Program Files\PostgreSQL\17\data\log' | Sort-Object LastWriteTime | Select-Object -Last 1 | Get-Content -Tail 5"
2026-12-28 17:46:39 UTC LOG:  database system was shut down at 2026-12-28 17:15:54 UTC
Output omitted
```

When the service does not start, the log may stay empty. The Windows event log has what the service wrote before that:

```
$ dblaunch exec node0 -- "Get-WinEvent -LogName Application -MaxEvents 200 | Where-Object ProviderName -like 'PostgreSQL*' | Select-Object -First 3 TimeCreated, LevelDisplayName, Message | Format-List"

TimeCreated      : 12/28/2026 5:46:39 PM
LevelDisplayName : Information
Message          : Server started and accepting connections
Output omitted
```

Change a setting and restart the service:

```
$ dblaunch exec node0 -- psql -c "alter system set log_min_duration_statement = 0"
ALTER SYSTEM
$ dblaunch exec node0 -- Restart-Service postgresql-x64-17
$ dblaunch exec node0 -- psql -tAc "show log_min_duration_statement"
0
```

Copy a file out of the node, and a file into it:

```
$ dblaunch exec node0 -- "Get-Content 'C:\Program Files\PostgreSQL\17\data\postgresql.auto.conf'" > postgresql.auto.conf
$ dblaunch exec node0 -- '[Console]::In.ReadToEnd() | Set-Content C:\repro.sql' < repro.sql
$ dblaunch exec node0 -- psql -f 'C:\repro.sql'
```

Check a replica:

```
$ dblaunch exec node1 -- psql -tAc "select status, sender_host from pg_stat_wal_receiver"
streaming|172.19.0.2
```

## The evaluation license

Windows Server evaluation is free for 180 days from the install of the base disk. Check what is left:

```
$ dblaunch exec node0 -- 'cscript //nologo C:\Windows\System32\slmgr.vbs /dli'
Name: Windows(R), ServerStandardEval edition
Output omitted
Timebased activation expiration: 259155 minute(s) (180 day(s))
```

Microsoft does not allow redistributing the evaluation, so dbLaunch publishes no Windows images: every host builds its own disks from Microsoft's ISO. When the base disk expires, remove the cached disks and the next deploy builds them again.

## Manage the cached disks

List them:

```
$ docker volume ls --filter label=dblaunch.cache=windows
DRIVER    VOLUME NAME
local     dblaunch-windows-win2022-base-27c832a60b
local     dblaunch-windows-win2022-postgresql-17.12-4-57e69437ab
```

The name of a product disk carries the PostgreSQL version and EDB build it holds. Remove a disk with `docker volume rm` while no deploy runs. Remove the base disk and the next deploy downloads the ISO again.

A build that stops half way, for example when you press Ctrl-C, leaves its disk unfinished. The next deploy finds it, keeps the ISO it downloaded, and builds the rest again.

## What is not there yet

- MySQL, Percona Server and MongoDB on Windows.
- Windows Server 2025.
- Logical replication between Windows and Linux. Physical replication across operating systems does not exist in PostgreSQL: the data files of one cannot be read by the other.
- Patroni, pgBackRest, PgBouncer and PMM client on a Windows node.
- A replica takes about 30 s to copy even an empty primary: the Windows server is slow to serve the base backup. We have not found why yet.

The list, with the commands each item will take, is in [TODO.md](TODO.md). If you need one of them for a ticket, open an issue at [github.com/zelmario/dblaunch](https://github.com/zelmario/dblaunch/issues), or ping me on Slack.
