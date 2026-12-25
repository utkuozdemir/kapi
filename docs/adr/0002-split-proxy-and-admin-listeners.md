# Split Proxy and Admin Listeners

`kapi` binds two separate HTTP listeners by default: `--proxy-listen :8080` for inference routes (`/v1/*`, `/openai/v1/*`, `/healthz`) and `--admin-listen :9090` for the loginless admin UI (`/`), the Control API (`/api/v1`, ADR 0008), Prometheus `/metrics`, and `/healthz`. Separating the ports guarantees that exposing the inference proxy to friends over Tailscale Serve or a reverse proxy can never accidentally expose the loginless admin UI or metrics.

## Consequences

- The admin UI needs no built-in login in v1 and stays protected by network isolation (LAN-only ingress plus `http.NewCrossOriginProtection()`), matching `gh-pr-lander`.
- Future trusted-header auth (such as `Tailscale-User-Login`) can follow the same port-isolation pattern so LAN callers cannot spoof identity headers.

## Addendum (Member self-service portal)

The member self-service portal and its API (`api/portal/openapi.yaml`, mounted under `/api/v1/me/*` and `/api/v1/shared/usage`) are served exclusively on `--trusted-proxy-listen`. Admin endpoints, `/metrics`, and admin SPA routes remain strictly unreachable from proxy listeners, even when the authenticated caller has role `admin`, and `/api/v1/me/*` routes are never mounted on `--admin-listen` or `--proxy-listen`.

## Addendum (Optional MCP endpoint)

When `mcp.mode` is `read_only` or `read_write`, `--admin-listen` mounts a stateless Streamable HTTP MCP endpoint at `/mcp`. It is never mounted on `--proxy-listen` or `--trusted-proxy-listen`, and rejects any request carrying an `Origin` header with `403 Forbidden`. Setting `mcp.mode` to `read_only` limits the exposed MCP tools to read operations, but it does not restrict direct access to the loginless `/api/v1` endpoints on `--admin-listen`. Operators exposing read-only MCP to a remote caller should route only `/mcp` through their reverse proxy and keep direct admin listener access isolated. When proxying `/mcp` to a loopback listener, send a loopback upstream `Host` header so the SDK DNS-rebinding protection allows the request.

## Addendum (2026-12-25, ADR 0019)

[ADR 0019](0019-settings-owners-and-member-view.md) replaces `mcp.mode` with `mcp.role` (`viewer` instead of `read_only`, `operator` instead of `read_write`, no role instead of `disabled`). `--admin-listen` is `127.0.0.1:9090` by default, and refuses host names which it does not know (`admin_hosts`).

## Addendum (2026-12-26, View as)

"View as" in the admin UI shows the portal of a **User** to an admin. `GET /api/v1/users/{user}/portal/...` on `--admin-listen` passes the request to the portal API as this **User**, for example `/api/v1/users/bob/portal/me/status` to `/api/v1/me/status`. The UI uses the same portal pages for both, and only the address, the links and the disabled controls differ. Before, "View as" had its own endpoint and read the rest from the admin API, so each page had two implementations which could differ.

Only `GET` is mounted, so an admin cannot change anything in the name of a **User**. `/api/v1/me/*` is still never mounted on `--admin-listen`. An admin can see all of this data anyway, so the address gives them nothing new.
