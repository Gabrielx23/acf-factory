## T-26: Bundled ACF, install and upgrade inside session containers

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `acf` (`[[acf]]` in `acf-project/kb/language/acf.md`)
- Repo: `acf-factory` (single-repo)

### Guardrails
- Decision records: `[[ADR-011-bundled-acf-contract]]`
- Domain terms: `Contract`
- Containers (C2): `[[c2-acf-factory]]` (`Factory Backend`, `Ephemeral Session Container`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Embed the pinned ACF `0.2.5` core bundle inside `internal/acf`, detect each repo's installed `acf/VERSION` safely, and install or upgrade ACF strictly inside a client session container via `install.sh --source-dir` (never on the host).

### Definition of Done
- [ ] `internal/acf/bundle/` embeds pinned ACF `0.2.5` (`acf/`, `acf-project/`, `AGENTS.md`, `install.sh`) via `//go:embed all:bundle` and exposes `PinnedVersion()`.
- [ ] `RepoACFVersion` reads `acf/VERSION` confined to the client repo (rejecting traversal/escaping symlinks).
- [ ] `InstallOrUpgrade` stages the bundle inside the session container and runs `install.sh --source-dir ... --yes` there, refusing upgrades unless `Upgrade: true`.
- [ ] Unit tests cover pinned version, repo version detection, refusal of unrequested upgrades, traversal rejection, and containerized install command execution.

### Constraints
- Never run `install.sh` directly on the host.
- Do not import `internal/runtime` from `internal/acf`.

### Out of scope
- Downloading ACF releases from the network inside the factory.

### Test plan
- Unit tests in `internal/acf/acf_test.go`.

### Owner
Gabriel (BP-1 approved 2026-12-26)
