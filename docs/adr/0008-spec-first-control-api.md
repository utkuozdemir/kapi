# Spec-First Control API With the UI as a Client

> Note: The server-rendered htmx read path described below is superseded by [ADR 0009](0009-embedded-preact-ui.md). The spec-first Control API and runtime OpenAPI validation remain unchanged.

Every admin action is a JSON endpoint under `/api/v1` on `--admin-listen`, described by a hand-written OpenAPI document (`api/openapi.yaml`). `oapi-codegen` generates the types and a strict server interface from it into `api/api.gen.go`, which is checked in and kept in sync by `task generate` and a CI drift check. `github.com/oapi-codegen/nethttp-middleware` validates every request against the embedded document, and request schemas set `additionalProperties: false`, so a misspelled field is a `400` instead of a silent no-op. The admin UI makes every change through this API: buttons carry `data-api-method`, `data-api-url` and a JSON body, and one small `fetch()` helper sends them and refreshes the status section. Reads stay server-rendered htmx (`GET /` and the polled `GET /status` fragment).

## Considered Options

- **Content negotiation on the existing form endpoints:** Rejected because form values and HTML fragments give scripts and agents no real contract, and errors were `200` responses with an error banner.
- **Keeping the form handlers next to the API:** Rejected because two parsers for the same actions drift apart. With one write path, every UI action is also exercised as an API call.
- **A fully client-side JavaScript UI:** Rejected because it rewrites about 700 lines of templates for no visible gain. Rendering reads on the server keeps the page as it is.
- **htmx `json-enc`:** Rejected because it sends every value as a string and cannot pick a method per button.
- **Code first (Huma) or no code generation:** Rejected because a reviewable spec file that the server is generated from is the contract, and the generated strict interface makes a missing or misnamed operation a compile error.

## Consequences

- Changing the API means editing `api/openapi.yaml` first and running `task generate`. CI fails when the generated code is stale.
- Model IDs never appear in a path, because they contain `/` and some reverse proxies reject `%2F`.
- The API has no login, like the rest of the admin listener (ADR 0002). Every successful change is logged once with `slog.Info`.

## Addendum (`kapi ctl` and `/mcp` as clients of the same contract)

`api/oapi-codegen.yaml` enables `client: true` (with `client-type-name: ControlClient` and `response-type-suffix: HTTPResponse` to avoid colliding with existing schema names). Both the `kapi ctl` CLI subcommand (`internal/ctl/`) and the optional stateless Streamable HTTP `/mcp` endpoint (`internal/mcpserver/`, backed by `github.com/modelcontextprotocol/go-sdk`) invoke the Control API through this generated client. In-process MCP calls route through `s.api` so OpenAPI request validation, unknown-query rejection, and `logAPIWrite` audit logging apply identically to the UI, CLI, and AI agents.
