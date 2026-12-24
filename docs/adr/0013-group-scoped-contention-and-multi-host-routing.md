# ADR 0013: Group-scoped contention and multi-host routing

- Status: Accepted
- Date: 2026-12-21
- Amends: [0001](0001-direct-upstream-proxy.md), [0003](0003-exclusive-reservations-and-policy-precedence.md), [0004](0004-client-scoped-auto-reserve-and-drain-retry.md)

## Context

Previously, `kapi` modeled every configured upstream as sharing one global contention domain: one manual reservation, one Auto-Reserve hold, and one `max_concurrent_requests` cap. That matches a single host running multiple backend processes (for example, an LLM server and an image server on the same unified-memory machine), but breaks down when `kapi` fronts two or more independent machines. A reservation or Auto-Reserve hold on host A unnecessarily blocked users from running models on host B, and duplicate model IDs across hosts dropped the second upstream during discovery instead of keeping it as a healthy failover candidate.

## Decision

1. **Contention Groups (`groups.<id>` and `upstreams.<id>.group`):** Every upstream belongs to one contention **Group** (defaulting to the implicit `"default"` group when omitted). Non-default groups must be declared in `groups.<id>` with optional `name`, `max_concurrent_requests`, and `auto_reserve` (`*bool`, defaulting to `true`). Unused `groups.<id>` entries fail config validation. The dead per-upstream `max_concurrent_requests` copy in `ResolvedUpstreams()` is removed so each group has one authoritative cap.
2. **Utility route and kind Auto-Reserve guard:** `/v1/embeddings` remains the sole route exempt from `max_concurrent_requests`. In addition, concurrency-exempt routes and utility model kinds (`embedding`, `rerank`, `decision`) never acquire or extend Auto-Reserve. Manual Reservations and peers' Auto-Reserve holds still apply to every route.
3. **Ordered candidate routing with `models.<id>.upstream` pin:** `modelRoutes` stores an ordered slice of candidate upstreams per model ID. If `models.<id>.upstream` pins a candidate, it moves to index 0. Otherwise candidates stay in `ResolvedUpstreams()` order. Each request resolves one healthy candidate (falling back to candidate 0) once before body rewriting, and binds `(upstreamID, groupID)` to the policy lease to eliminate route/admission TOCTOU. No contention spillover is performed in v1: a request routed to a reserved or full group fails closed against that group. Discovery logs a warning when healthy duplicate upstreams disagree on `context_window` or `capabilities`.
4. **Per-group persisted reservations (`reservations`):** `PersistedState` always writes `reservations: map[string]*Reservation` to `state.yaml` (single-group and multi-group alike), while continuing to migrate any legacy singular `reservation` key on load. Multi-group admin and portal reservation mutations require an explicit `group` (`400` when omitted), except `DELETE /api/v1/me/reservation`, which cancels the caller's sole active self-reservation when `group` is omitted. A member may hold at most one active self-reservation across all groups (`409` on a second attempt), and cannot self-reserve a group with no enabled models for their account (`403`).
5. **Group Auto-Reserve and clean handover:** `groups.<id>.auto_reserve: false` disables Auto-Reserve acquisition on that group. When a user acquires Auto-Reserve on group B, any idle (`activeClients == 0`) Auto-Reserve held by that user on other groups is released immediately. Budget exhaustion also releases idle Auto-Reserve holds across all groups.
6. **Global Maintenance, group-scoped Pause exemption:** Maintenance mode remains global in v1. A manual Reservation's Pause exemption applies only to the reserved group. Admin Pause cancels a user's self-reservations and Auto-Reserve holds across all groups.
7. **Always-on group metrics and zero single-group chrome:** Existing Prometheus metric names and labels remain unchanged. Five additive `kapi_group_*` gauges (`kapi_group_reservation_state`, `kapi_group_reservation_until_timestamp_seconds`, `kapi_group_max_concurrent_requests`, `kapi_group_active_requests`, `kapi_group_user_access_state`) are emitted for every resolved group, including single-group `"default"` setups, and the shipped Grafana dashboards query `kapi_group_*`. `kapi_model_loaded{upstream,model}` is emitted per `(upstream, model)` candidate from `Snapshot.UpstreamModelRuntime` so duplicate models across hosts never collide. All new UI group chrome is gated on `(status.groups?.length ?? 0) > 1`.

## Consequences

- Single-host and single-group configurations keep existing Prometheus metric names and labels and zero extra UI chrome, while writing `reservations` as a map in `state.yaml` and emitting `kapi_group_*` gauges for `"default"`. Two deliberate behavioral improvements also apply in single-group mode: utility routes and model kinds (`embedding`, `rerank`, `decision`) no longer acquire or extend Auto-Reserve, and members with zero enabled models cannot create self-reservations.
- In multi-group deployments, existing top-level gauges (`kapi_reservation_state`, `kapi_reservation_until_timestamp_seconds`, `kapi_max_concurrent_requests`) stay emitted for backwards compatibility and reflect the first resolved group. Dashboards and alerts should use the additive `kapi_group_*` gauges.
- Multi-host deployments get isolated reservations, Auto-Reserve, and concurrency limits per physical machine, plus health-based failover for duplicate models without contention spillover.
- Fair queueing across contending users remains deferred to a future change (issue #40).

## Addendum: Stable user IDs in Prometheus labels (2026-12-21)

Decision 7 originally kept existing Prometheus labels unchanged. Because auto-provisioned and configured users can now be renamed at runtime, labeling metrics with the mutable display name splits a user's history across two series on rename. The `user` label on all `kapi_*` metrics (including `ActiveKey.User`) now carries the stable user ID instead of the display name, and `Collector.Collect` emits `kapi_user_info{user,name}` with value `1` so Grafana dashboards can join display names onto ID-keyed series. This is a one-time pre-v1.0 series break.

## Addendum: Opt-in bounded fair queueing and adaptive Retry-After (2026-12-21)

When `groups.<id>.max_queued_requests` (inheriting `upstream.max_queued_requests`, default `0`) is positive, `Engine.AdmitWait` parks overflow requests that passed all policy checks (steps 0 to 4.25) instead of returning `503 server_busy` immediately. Waiters stay outside `e.active`, acquire no Auto-Reserve, are bounded by `groups.<id>.queue_timeout` (default `30s`) and a `64 MiB` process-wide queued body guard, and dispatch fewest-active-user-first (FIFO within each user) inside `Engine.release` with full policy re-evaluation and no barging by fresh arrivals. Group binding `(upstreamID, groupID)` stays fixed, `/v1/embeddings` never queues, and `relaySSE` measures TTFT from `lease.StartedAt()` so queue wait does not inflate TTFT. `kapi_group_queued_requests{group}` exposes queue depth. When `server_busy` is returned after at least 5 counted completions in a group, `Retry-After` uses an in-memory EWMA of elapsed lease duration (`alpha = 0.2`) minus active request ages, plus 0 to 3s jitter, clamped to `[3, 59]`. Auto-Reserve status snapshots also expose `max_until` as the hard upper bound for member holds.

## Addendum (Runtime capacity controls and admin queue visibility)

`policy.Engine` reads effective group limits through a single `effectiveGroupLocked` helper that layers persisted `group_capacity_overrides` over immutable config defaults. Mutations persist with rollback before calling `dispatchLocked`, and raising `max_concurrent_requests` to `0` (unlimited) immediately drains parked waiters through full admission re-evaluation. Waiters allocate their monotonic request ID once at enqueue time and reuse it across promotion to `e.active`, allowing admin `DELETE /api/v1/requests/{id}` to cancel parked waiters with `503 request_aborted` (`NoRetry: true`) without stale-ID races while keeping portal member cancel active-only. `AbortRequestsInGroup` removes and resolves eligible waiters (respecting reservation and Auto-Reserve holder exemption outside maintenance) before canceling active requests, and enabling maintenance immediately rejects parked waiters with `503 maintenance`. Admin `GET /api/v1/status` always emits `groups` (even for a single group) with effective queue fields and `capacity_overridden`, and exposes parked waiter rows in admin-only `queue` (never on the member portal API).

## Addendum (2026-12-21, ADR 0014)

[ADR 0014](0014-auto-reserve-is-the-only-exclusive-hold.md) removes manual Reservations and self-reservations, so decision 4 and the Pause exemption in decision 6 no longer apply. **Auto-Reserve** holds stay scoped per group. The "steps 0 to 4.25" of the fair queueing addendum are steps 0 to 4 in the current numbering.

## Addendum: One queue setting and turn-taking (2026-12-21)

`max_queued_requests` is removed. A positive `queue_timeout` turns the queue on, and it now defaults to `0s` (off). How long a request may wait is a choice an operator can make, while a good queue length is hard to pick, and a short one let a single user fill every place. Each group now holds up to 32 waiters, next to the unchanged `64 MiB` process-wide body limit. A `max_queued_requests` left in a config file fails startup as an unknown key, and one left in `state.yaml` is ignored.

Dispatch still picks the user with the fewest active requests first. On a tie it now picks the user whose last request in the group started longest ago, instead of the oldest waiter. Before, a group with `max_concurrent_requests: 1` had only ties, so it served requests in arrival order and one user could queue several requests ahead of everyone else.

## Addendum (2026-12-22, ADR 0016)

[ADR 0016](0016-fair-turns-instead-of-auto-reserve.md) replaces **Auto-Reserve** and extends the queue. The queue takes memory into account, no longer needs a concurrency cap, and is on by default with a `queue_timeout` of `4m`. Active **Users** share the cap equally. `groups.<id>.auto_reserve` is removed, `groups.<id>.memory` and `groups.<id>.turn_duration` are new. `AbortRequestsInGroup` no longer cancels waiting requests, and **Users** can cancel their own waiting requests in the **Member Portal**. The `kapi_group_reservation_*` gauges and the top-level `kapi_reservation_*` gauges are replaced by `kapi_group_access_level` and `kapi_group_access_level_end_timestamp_seconds`.

## Addendum (2026-12-24, ADR 0018)

[ADR 0018](0018-pools-upstreams-models-and-names.md) replaces the **Group** with the **Pool** and removes the choice between several **Upstreams** for one **Model** (decision 3). Every **Upstream** has its own **Pool** unless `pool` is set, and there is no implicit `default` **Group** any more. The `kapi_group_*` metrics are now `kapi_pool_*`, and the metrics of only the first **Group** are removed.
