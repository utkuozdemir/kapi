# Embedded Preact Admin UI

The admin UI is built as a small Vite, Preact, and TypeScript single-page application in `web/` and embedded into the Go binary with `go:embed all:dist`. All reads and writes go through the `/api/v1` Control API defined in `api/openapi.yaml`. `openapi-typescript` generates `web/src/api.gen.ts` from the same spec and is checked into git with a CI drift check alongside `api/api.gen.go`.

This decision supersedes the server-rendered htmx read path from ADR 0008. The spec-first Control API and runtime OpenAPI request validation in ADR 0008 remain unchanged.

## Considered Options

- **Keep server-rendered htmx and Idiomorph fragments:** Rejected because adding tabbed views, dense filterable tables, live activity exploration with paused updates, detail drawers, and built-in charts pushes fragment morphing past what stays simple and debuggable.
- **React with a full component/router/state stack:** Rejected because Preact gives the same programming model in a fraction of the bundle size, and the UI needs only a small History API router and local component state.
- **Separate frontend deployment:** Rejected because `kapi` ships as a single binary and a single container image.

## Consequences

- `web/dist/.keep` is committed while generated build artifacts under `web/dist/*` are gitignored, so plain `go build`, `go test`, and `golangci-lint` work without Node.
- `Dockerfile`, `.goreleaser.yml`, `Taskfile.yml`, and CI workflows build `web/dist` before compiling the Go binary.
- When the UI assets are not built into the binary, the admin listener serves a clear message instructing the builder to run `task web`.
- The UI includes a web app manifest and 192px and 512px icons so browsers can offer installation. It does not use a service worker or cache API responses, because the UI shows live data.
- Changing `api/openapi.yaml` requires running `task generate` to keep both `api/api.gen.go` and `web/src/api.gen.ts` in sync.

## Addendum (2026-12-23, ADR 0017)

The browser demo serves the same UI as a static website, with `kapi` as WebAssembly behind it. It is not another way to deploy `kapi`.
