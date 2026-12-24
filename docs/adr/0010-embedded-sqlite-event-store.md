# Embedded SQLite Request-Event Store

Request events (normalized metadata, timings, tokens, and denial reasons, never prompts, responses, or raw API keys) are stored in a single embedded pure-Go SQLite database (`modernc.org/sqlite`, WAL mode on disk). By default `kapi` opens `:memory:` bounded by `policy.activity_buffer_size` so stateless deployments require zero writable storage. Setting `storage.path` persists raw request events to disk bounded by `storage.retention` (default `30d`).

This supersedes the no-SQLite consequence in [ADR 0001](0001-direct-upstream-proxy.md).

## Rationale

Built-in activity exploration and upcoming Usage panels need multi-day filtering, sorting, and aggregation without requiring Prometheus, VictoriaMetrics, or Grafana. Keeping a single pure-Go SQLite driver preserves `CGO_ENABLED=0` static builds and one small binary.

## Design Invariants

- **Separate from `state.yaml`:** Runtime policy state remains in `--state-file` (`state.yaml`). If the history database is missing, corrupt, or fails to open, `kapi` logs the error, increments `kapi_storage_errors_total`, and falls back to an in-memory event store without affecting inference or policy enforcement.
- **Off the inference path:** `Record()` enqueues events onto a bounded channel and never blocks on disk I/O. A background writer batches inserts inside a single transaction, drops failed batches after reporting `kapi_storage_errors_total`, and checkpoints WAL on clean shutdown (`SIGTERM` / `SIGINT`) so external backup tools such as Litestream can replicate the database cleanly.
- **Raw events only:** The schema starts at `PRAGMA user_version = 1` with ordered migrations (`v2` adds optional `reason_detail` for denial context such as the blocking **Auto-Reserve** holder, `v3` adds optional `runtime_state` capturing the model's ADR 0012 residency state at admission time, and `v4` adds `lease_duration_ns` recording billable admitted lease time separately from end-to-end `duration_ns`) and stores an `upstream` column (`TEXT NOT NULL DEFAULT 'default'`) on every row so multi-upstream attribution survives upgrades. When `policy.budgets` is configured, startup reads retained events from SQLite (filtering per-user reset watermarks by exact timestamp before bucketing) to warm the in-memory budget ledger before listeners open, never on the inference hot path.

## Considered Options

- **In-memory ring buffer only:** rejected because restarts wipe activity history and multi-day usage panels cannot work without an external TSDB.
- **Dual ring-buffer + SQLite implementations:** rejected because maintaining two query engines invites subtle behavior drift when `:memory:` SQLite already serves stateless setups with the same code path.

## Addendum (2026-12-22, ADR 0016)

[ADR 0016](0016-fair-turns-instead-of-auto-reserve.md) removes **Auto-Reserve**. New events never have the reason `auto_reserve`, but stored events of older versions keep it.

## Addendum (2026-12-23, ADR 0017)

The browser demo uses `github.com/ncruces/go-sqlite3`, because `modernc.org/sqlite` does not support `js/wasm`. All other builds keep `modernc.org/sqlite`.

## Addendum (2026-12-24, ADR 0018)

Schema version 5 replaces the names of **Models** in stored events with the full names of [ADR 0018](0018-pools-upstreams-models-and-names.md), once. `policy.activity_buffer_size` is now `storage.activity_buffer_size`.
