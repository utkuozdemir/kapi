# Config and State Separation with Layered koanf

Declarative configuration (upstream URL, **Users**, **Clients**, roles, `auto_reserve`, timeouts, `budgets`, and `default_member_access`) is loaded via standard `koanf/v2` provider layering: built-in defaults, repeatable `--config` YAML files (allowing a non-secret ConfigMap plus an optional mounted secrets YAML), `KAPI_*` environment variables with `__` nesting (using map-keyed `users` and `clients` with underscore-safe IDs), and CLI flags. Runtime UI controls (**Pauses**, per-**Model** toggles, per-**Client** **Auto-Reserve** switches and per-**User** cooldowns, and per-user budget reset watermarks) persist atomically to `--state-file` (`state.yaml`).

## Considered Options

- **Custom `env:` / `file:` secret parser inside YAML lists**: rejected to avoid inventing a custom secret DSL when map-keyed `users` and `clients` let standard `koanf/v2` handle env and overlay-file secrets natively.
- **Whole-file `os.ExpandEnv` before YAML parsing**: rejected because secrets containing `:`, `#`, quotes, or newlines corrupt YAML syntax.

## Addendum (Runtime-created API key Clients)

When `policy.max_user_api_keys` is greater than `0`, authenticated portal **Users** can mint runtime-created **Clients** (`runtime_clients` in `state.yaml`, never in SQLite so clearing disposable request history never locks out keys). Each entry stores its owner User ID, label, display prefix, SHA-256 hex digest, and creation timestamp. The plaintext secret is returned once and never stored, and `state.yaml` is written atomically via `os.CreateTemp` (`0o600`). At startup, `policy.Engine` skips (and warns about) any runtime Client whose owner no longer exists in config, whose ID collides with a static Client, or whose digest is malformed, without deleting persisted entries from `state.yaml` so a temporary config mistake cannot wipe member keys.

## Addendum (Auto-provisioned Users and `kapi config print`)

When `trusted_auto_provision` is set to `allow` or `paused`, first-time trusted-header visitors are persisted in `state.yaml` under `runtime_users` (separate from `runtime_clients`, which remains strictly for portal API keys). Each entry stores the display name, raw identity, and creation timestamp, and its `<id>_trusted` client is derived in memory with `auto_reserve: false`. At startup, `policy.Engine` skips and warns on ID or identity collisions with static config (without deleting entries from `state.yaml`), suppresses any `runtime_clients` owned by a collided static user ID, treats matching `(id, identity)` as a valid promotion where static config wins, and disambiguates display-name collisions in memory.

`kapi config print [server flags]` prints a redacted configuration summary as indented JSON using the same `admin.BuildConfigSummary` helper as `GET /api/v1/config`, without starting listeners or opening `state.yaml` or SQLite. Upstream URLs and transport errors replace any userinfo (including username-only tokens) with `redacted` and strip queries and fragments. UI and model URLs replace userinfo with `redacted` while keeping query parameters and fragments so links like Grafana dashboard URLs stay intact (never place secrets in UI or model URL queries).

## Addendum (Runtime group capacity overrides)

Administrators can adjust each contention group's `max_concurrent_requests` and `queue_timeout` at runtime through `PUT /api/v1/groups/{group}/capacity` and restore configured defaults through `DELETE /api/v1/groups/{group}/capacity`. Overrides persist in `state.yaml` under `group_capacity_overrides` (removed automatically when submitted values match the configured defaults). At startup, `policy.Engine` drops and warns on entries referencing unknown groups or invalid tuples so malformed state cannot silently make a group unlimited, and warns when an active override differs from `config.yaml`.

## Addendum (2026-12-22, ADR 0016)

[ADR 0016](0016-fair-turns-instead-of-auto-reserve.md) removes the **Auto-Reserve** settings from the config file and from `state.yaml`. The **Access Levels** of **Users** persist in `state.yaml` under `access_levels`, for each **Group**, together with their end time.

## Addendum (2026-12-22, Budget enforcement per User)

`policy.budgets.<id>.enforce` in the config file is the default. Changes for one **User** persist in `state.yaml` under `budget_enforced` ([ADR 0011](0011-rolling-active-time-budgets.md)).

## Addendum (2026-12-24, ADR 0018)

[ADR 0018](0018-pools-upstreams-models-and-names.md) changes the shape of the config and adds a `version` to `state.yaml`. A file without the expected version stops the startup. `group_capacity_overrides` is now `pool_capacity_overrides`, and the API path is `/api/v1/pools/{pool}/capacity`. The keys in `state.yaml` which contain a **Model** use its full name.

## Addendum (2026-12-25, ADR 0019)

[ADR 0019](0019-settings-owners-and-member-view.md) defines which settings belong to the config files and which to `kapi`. `state.yaml` no longer contains a copy of `default_member_access` for each **Model**, only the decisions of admins.
