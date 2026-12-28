# Contributing

Thanks for helping improve ACF Factory.

## Local Setup

Requirements for development:
- Go 1.26+
- Node.js 20+ and npm (for editing `ui/`)
- Docker Desktop (for runtime/integration testing and building images)
- `git`

(End users installing via `./install.sh` only need Docker Desktop and `git`.)

## Running Checks

Before opening a pull request, run:

```sh
go vet ./...
go test ./...

cd ui
npm ci
npm run lint
npm run typecheck
npm test -- --run
npm run build
```

Or run the combined check script from the repository root:

```sh
./acf-project/local-checks.sh
```

Note that `ui/dist/` is embedded into the Go binary via `//go:embed all:dist` in `ui/embed.go`. Rebuild `ui/dist/` if you modify anything under `ui/src/`.

## Security-Critical Changes

Changes to the following areas require extra care and explicit maintainer review:
- `internal/runtime/` (Docker API, engine discovery, container hardening, mounts, volumes)
- `internal/egress/` and `cmd/factory-egress/` (allowlists, DNS resolution, forwarding)
- `internal/gitbroker/` and `cmd/factory-helper/` (host-side `git`/`gh` execution and approvals)
- `container/` Dockerfiles
- `tests/security/`

If you're reporting a security vulnerability rather than submitting a patch, see [SECURITY.md](SECURITY.md).

## Pull Requests

- Keep changes focused and include tests for behavior changes and bug fixes.
- Do not commit runtime state (`/data/`, `auth.token`, `factory.db`), secrets, or client-specific paths.
- Use the PR template checklist to summarize what you changed and how you verified it.

## License

By contributing, you agree that your contributions will be licensed under the [Apache License, Version 2.0](LICENSE).
