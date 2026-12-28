## T-29a: Contract-enforced ACF status flips

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md) (split from `T-29` for single bounded context)
- Bounded context: `acf` (`[[acf]]` in `acf-project/kb/language/acf.md`)
- Repo: `acf-factory` (single-repo)

### Guardrails
- Decision records: `[[ADR-011-bundled-acf-contract]]`
- Domain terms: `Contract`, `Status flip`, `Audit log`
- Containers (C2): `[[c2-acf-factory]]` (`Factory Backend`, `State & Audit DB`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Implement `FlipStatus` in `internal/acf/flip.go` to perform minimal, atomic, audited single-field status flips strictly allowed by `acf/CONTRACT.md` with stale-file conflict detection (`S-23`).

### Definition of Done
- [ ] Allows only contract-permitted ADR status flips (`Accepted`, `Rejected`, `Superseded`, `Superseded by [[ADR-YYY]]`) and language term/file confirmations (`confirmed`), updating only `status`, `approver`, `updated`, or term `- **Status:**`.
- [ ] Refuses and logs to `audit.Store` (`acf.status_flip`) any attempt targeting outside-ACF paths, another client's repo, `../` traversal, escaping symlinks, disallowed fields/statuses, or unknown newer ACF versions (`S-23`).
- [ ] Checks `ExpectedHash` before writing and returns `ErrConflict` with the freshly reloaded note on mismatch.
- [ ] Unit tests cover applied flips, minimal diffs, stale-hash conflict, read-only version refusal, traversal/symlink refusal, and audit logging.

### Constraints
- Split cleanly from `T-29b` (`ui`).

### Out of scope
- Decisions UI (`T-29b`).

### Test plan
- Unit tests in `internal/acf/flip_test.go` and security test `S-23` in `tests/security/acf_contract_test.go`.

### Owner
Gabriel (BP-1 approved 2026-12-26)
