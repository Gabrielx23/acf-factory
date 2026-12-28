## Summary
What does this PR change and why?

## Type of change
- [ ] Bug fix
- [ ] Feature
- [ ] Documentation
- [ ] Refactor / chore
- [ ] Security-critical change (`internal/runtime`, `internal/egress`, `internal/gitbroker`, `container/`, `tests/security`)

## Verification
Describe the commands or manual steps you ran to verify this change:
- [ ] `go vet ./...`
- [ ] `go test ./...`
- [ ] `cd ui && npm run lint && npm run typecheck && npm test -- --run && npm run build` (if UI changed)
- [ ] Tested manually with `factory serve` (if runtime/UI behavior changed)

## Checklist
- [ ] Tests added or updated for the changed behavior
- [ ] No tokens, secrets, `/data/` artifacts, or personal paths included
- [ ] Fails closed and preserves container/network/credential isolation boundaries
