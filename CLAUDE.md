# dbLaunch

dbLaunch builds throwaway, multi-node database environments for reproducing bugs and support tickets, fast. It is a new tool, written from scratch. It takes over from [anydbver](https://github.com/zelmario/anydbver) by speaking the same command syntax, so users and agents do not have to relearn anything. Inside it shares nothing with anydbver.

> The project is named **dbLaunch**. The binary is `dblaunch` (lowercase), and that is how it appears in commands, paths and code.

Direction decided by the maintainer on 2026-12-18. It replaces the "drop-in, byte-identical" goal of the original brief. Where `docs/BRIEF.md` disagrees with this file, this file wins.

## Non-negotiable rules

1. **Same syntax as anydbver.** Commands, subcommands, flags and the deploy DSL (`dblaunch deploy ps:8.4 node1 ps:8.4,master=node0 …`) are written exactly as with anydbver, with the same meaning. A command that works with `anydbver` works with `dblaunch`. Exit codes keep their numbers. The user-facing output of `list` and `help` (including `deploy help` with its examples) matches anydbver's, decided by the maintainer on 2026-12-20. Everything else is dbLaunch's own design: other output, config and cache paths, the version database, files on the nodes, image layout. The interface contract is `docs/CONTRACT.md`.
2. **Nothing from anydbver inside.** No code, scripts, roles, playbooks, config files, images, caches or data files are copied from anydbver or loaded from its repository at runtime. anydbver is reference material for what to support and how users call it, nothing more.
3. **Real OS by default.** Without `--fast` or `docker-image`, every node is a real OS container with systemd, and packages are installed by that OS's package manager from the vendor repositories at the exact version requested. Repeat deploys must reuse cached image layers so they take seconds.
4. **Fast mode.** `--fast`, and the per-node `docker-image` option, deploy from official or vendor images, with no package install and no systemd, wired together in seconds.
5. **Everything anydbver can deploy, dbLaunch deploys, and it works.** Every keyword, option, provider and topology, and every cross-node integration (replication, PBM and pgBackRest to MinIO, PMM, proxies, LDAP, Kerberos, Coroot, operators on k3d). anydbver's bugs are not carried over (`docs/ANYDBVER_ISSUES.md`). A missing capability is a blocker, never a known gap.
6. **Speed is the point.** Measure every deploy path, and report timings against anydbver on the same machine.
7. **Agents are first-class users.** `--json` output, `plan`, `verify`, structured errors and an MCP server are part of the design from Phase 2.
8. **Proof, not impressions.** A change is done when `verify` proves the environment works (replication running, backups reaching MinIO, PMM showing the service…) and its tests pass on every supported OS.
9. **English only** in the repository: code, comments, commits, docs and CLI output. The maintainer may write to you in Spanish.
10. **anydbver stays read-only** at `../anydbver`. Never modify it.

## Where things are

- `docs/BRIEF.md`: the original brief. Its sections on byte-identical parity, shared host state and reusing anydbver pieces are superseded by this file.
- `docs/ANALYSIS.md`: the Phase 0 analysis of anydbver, the revised architecture and the open decisions.
- `docs/CONTRACT.md`: the interface dbLaunch keeps with anydbver (syntax, meaning, exit codes) and what each deploy must deliver.
- `docs/ANYDBVER_ISSUES.md`: anydbver bugs, written for the anydbver maintainers.
- `docs/analysis/`: detailed notes per area of anydbver, with `path:line` references. Use them as a catalogue of what to support, not as code to port.
- `docs/PARITY_SEED.md`, `tools/phase0/`: the keyword, option and version inventory of anydbver, and the scripts that generate it.

## Current phase

Phase 1: CLI with anydbver's syntax, DSL parser, validation, `plan`, `--json`, the version catalogue generator and the host commands. Decisions are in `docs/ANALYSIS.md` section 7.
