# dbLaunch

dbLaunch is a drop-in successor to [anydbver](https://github.com/zelmario/anydbver): the same CLI, the same deploy DSL, the same environments, under a new binary name, and much faster inside. The full brief is in `docs/BRIEF.md`. Read it before doing anything.

> The project is named **dbLaunch**. The binary is `dblaunch` (lowercase), and that is how it appears in commands, paths and code.

## Non-negotiable rules

1. **Behaviour identical to anydbver.** Apart from the binary name, no user or agent skill may notice a difference: commands, flags, help, the DSL, exit codes, environment variables, files and names on the host, and the state of every node after a deploy. The contract is `docs/CONTRACT.md`. Never change it to make the implementation easier. If something cannot be identical, stop and ask.
   **Exception, bugs:** everything anydbver does wrong (crashes, silent no-ops, wrong defaults, broken wiring, wrong exit codes on failure) is fixed in dbLaunch, not reproduced. Each fix is a documented deviation: listed in `docs/ANYDBVER_ISSUES.md` (the report for the anydbver developer) and in the deviations section of `docs/CONTRACT.md`, and the harness treats it as an expected difference. Intentional behaviour that merely looks odd is not a bug: when in doubt, ask.
2. **100% OS and package fidelity.** Every node is a real OS container with systemd. Packages are installed by that OS's package manager from the real vendor repositories, at the exact versions the version database resolves. Never swap an OS node for an official database image unless the user asked for `docker-image` (as in anydbver) or `--fast`.
3. **Everything anydbver deploys, dbLaunch deploys.** Every keyword, option, provider and topology, including mixed providers in one deploy and all cross-node wiring (replication, PBM/pgBackRest to MinIO, PMM client to PMM server, proxies, LDAP/Kerberos, Coroot…). Each node gets its own OS, everything installed, then wired to the others, in the same order as anydbver (docker-image nodes first, then OS nodes, then post-deploy wiring). See `docs/BRIEF.md` section 4b. A missing capability is a blocker, never a known gap.
4. **Fast mode is additive.** `--fast`, and the existing per-node `docker-image` option, deploy from official or vendor images with no OS node, no package install and no systemd, then wire the nodes together, for tests where a full OS is not needed. Without them, deploys are full OS nodes, exactly as in anydbver. See `docs/BRIEF.md` section 4c.
5. **Proof, not impressions.** A change is done when the contract harness (anydbver against dbLaunch, side by side) shows no differences for it and its tests pass on every supported OS.
6. **English only** in the repository: code, comments, commits, docs and CLI output. The maintainer may write to you in Spanish.
7. **anydbver is reference material.** Keep it checked out at `../anydbver` and never modify it. When this repo's docs and the anydbver code disagree, the code wins: fix the docs.

## Where things are

- `docs/BRIEF.md`: context, goals, contract, architecture proposal, harness, phases.
- `docs/PARITY_SEED.md`: first-pass inventory of keywords, options, defaults, aliases, OS coverage and tests. Regenerate it and verify it in Phase 0.
- `docs/ANALYSIS.md`, `docs/CONTRACT.md`: the Phase 0 analysis, revised plan and contract.
- `docs/ANYDBVER_ISSUES.md`: anydbver bugs that dbLaunch fixes, written for the anydbver maintainers.
- `docs/analysis/`: detailed notes per area, with `path:line` references into anydbver.
- `tools/phase0/`: scripts that regenerate `PARITY_SEED.md` and the deploy command corpus.

## Current phase

Phase 0 is written: `docs/ANALYSIS.md`, `docs/CONTRACT.md`, `docs/ANYDBVER_ISSUES.md`, `docs/PARITY_SEED.md` and the notes in `docs/analysis/`. The open decisions are in `docs/ANALYSIS.md` section 7. Write no engine code until the maintainer answers them.
