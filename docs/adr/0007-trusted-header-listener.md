# Optional Trusted-Header Proxy Listener

`kapi` supports an optional second inference listener (`--trusted-proxy-listen`, paired with `--trusted-header`) for deployments behind an authenticating reverse proxy such as Tailscale Serve, Authelia, Authentik, oauth2-proxy, or Cloudflare Access. The trusted listener is strictly header-only: it resolves the configured identity header to a **Client** and ignores `Authorization` and `X-Api-Key` completely, while `--proxy-listen` remains strictly API-key authenticated and ignores identity headers. The trusted listener rejects cross-origin browser `POST` requests using `http.NewCrossOriginProtection()`.

## Considered Options

- **Trusting identity headers on `--proxy-listen` (`:8080`) with reverse-proxy stripping:** Rejected because in Kubernetes clusters, in-cluster callers and ingress proxies share the same dynamic pod CIDR, so any misconfigured proxy or direct caller to `:8080` could spoof identity headers. A dedicated port lets a `NetworkPolicy` (or `127.0.0.1` binding on a single host) enforce the trust boundary fail-closed.
- **Mixing API-key and identity-header precedence on the trusted listener:** Rejected because placeholder API keys sent by OpenAI SDKs, cross-user key mismatches, and partial revocations create complex precedence rules. Keeping the trusted listener strictly header-only eliminates precedence logic while letting existing clients continue sending whatever key header their SDK requires.
- **Embedding `tsnet` directly in `kapi`:** Rejected because it ties `kapi` to Tailscale, enlarges the binary and state surface, and prevents sharing a single Tailscale gateway node across multiple services.

## Addendum (Self-service API keys)

Authenticated portal **Users** may create personal inference API keys via `POST /api/v1/me/keys` when `policy.max_user_api_keys > 0` (default `0`, disabled), and may revoke their own keys via `DELETE /api/v1/me/keys/{id}` at any time. Portal-minted keys authenticate strictly on `--proxy-listen` and are ignored on `--trusted-proxy-listen`. Setting `policy.max_user_api_keys` back to `0` blocks new key creation while keeping existing keys visible, usable, and revocable until explicitly revoked. To bound Prometheus cardinality across key rotations, all portal-created runtime Clients report under the single Prometheus `client` label `_portal`, while SQLite activity records retain the real client ID.

## Consequences

- Callers that need keyless reverse-proxy auth connect to the trusted listener, isolated by a `NetworkPolicy` in Kubernetes or `127.0.0.1` binding on a single host.
- Outbound upstream requests strip the configured trusted header and `Cookie` on both listeners so proxy credentials never leak upstream.

## Addendum (Member portal surface)

`--trusted-proxy-listen` also serves the embedded SPA in member portal scope (`/`, `/activity`, `/usage`, `/connect`, and static assets) along with the dedicated OpenAPI-validated portal API (`api/portal/openapi.yaml`, mounted under `/api/v1/me/*` and `/api/v1/shared/usage`), including cancelling the caller's own in-flight request via `DELETE /api/v1/me/requests/{id}`. Portal HTML injects `<meta name="kapi-scope" content="portal">` before `</head>` as a UI mode switch only. All access boundaries are enforced server-side by the listener router, identity header authentication, and OpenAPI schema validation. Non-inference requests without a valid identity header fail closed with `401` and `Cache-Control: no-store`.

## Addendum (Opt-in auto-provisioning and display name header)

`trusted_auto_provision` defaults to `disabled` and may be set to `allow` or `paused` when `--trusted-proxy-listen` and `--trusted-header` are enabled. Switching back to `disabled` stops new onboarding while previously provisioned users remain active and deletable, matching `max_user_api_keys: 0`. Unknown identities on valid inference routes or the four portal SPA page routes (`GET /`, `/activity`, `/usage`, `/connect`, never API polling routes such as `/api/v1/me/status` or arbitrary 404/405 routes) are atomically provisioned under `policy.Engine`'s lock as `member` **Users** with 16-hex identity-hashed IDs (`<prefix>_<16hex>`) up to `64` active provisioned entries (`403 user_limit_reached` at cap, `503 provision_failed` on save error, `Cache-Control: no-store`). In `paused` mode, new users start paused indefinitely (`Preset: "indef"`, `Reason: "pending approval"`). Paused **Users** (static or auto-provisioned) cannot mint portal API keys via `POST /api/v1/me/keys` until resumed. Optional `trusted_name_header` (for example `Tailscale-User-Name`) supplies an RFC 2047 decoded display name when sent once, is validated against disallowed header names, and is stripped alongside `trusted_header` on outbound upstream requests. Auto-provisioned users can be renamed via `PATCH /api/v1/users/{user}`, `kapi ctl user rename <user> <name>`, or MCP `rename_user`, and deleted via `DELETE /api/v1/users/{user}`, `kapi ctl user delete <user>`, or MCP `delete_user`.

## Addendum (2026-12-24, ADR 0018)

The identity belongs to the **User** since [ADR 0018](0018-pools-upstreams-models-and-names.md). `clients.<id>.identity` is now `users.<id>.identity`, and the trusted listener resolves the header to a **User**. These requests count for the derived **Client** `<user>_trusted`, for **Users** in the config as well as for those who were added automatically.
