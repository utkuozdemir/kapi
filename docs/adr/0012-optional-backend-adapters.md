# Optional Upstream Runtime Telemetry

`kapi` supports optional, read-only runtime telemetry keyed off the existing `upstream.type` field (`omlx`, `ollama`, `lmstudio`, and `llamacpp`). No new configuration keys are added, and `generic`, `vllm`, `sglang`, or unset types make zero extra HTTP calls.

## Rationale

Local shared-hardware inference servers know which models are currently resident in memory versus cold on disk and (for `oMLX` and `Ollama`) how much memory is in use. Consistent with [ADR 0001](0001-direct-upstream-proxy.md), this telemetry is strictly read-only and never sends vendor control mutations (load, unload, or evict), so admins can spot memory pressure and members can pick warm models without coupling `kapi` to a single server API.

## Design Invariants

- **Read-only and best-effort:** Telemetry never mutates backend state, never blocks inference or client `GET /v1/models`, and never marks an upstream unhealthy when `/v1/models` succeeded.
- **One endpoint per polled upstream:**
  - `omlx`: `GET /v1/models/status` (joined on `model_alias` when present, otherwise `id`). Models absent from the status list or missing an explicit `loaded`/`is_loading` state have unknown residency rather than `unloaded`. During `/v1/models` discovery, `model_type: "vlm"` auto-detects `capabilities.vision`.
  - `ollama`: `GET /api/ps` (requiring a `models` array and using `size_vram` strictly, preserving explicit `0` for CPU-only models without falling back to `size`, and filling missing `context_window` from `context_length`). Models absent from `/api/ps` are `unloaded`. Inside the background `10s` runtime poll loop (never on `GET /v1/models`), `GET /api/ps` is published immediately before fetching missing or expired `POST /api/show` entries under one shared `5s` batch timeout (round-robin capped at `8` per tick, `10m` refresh TTL, `1m` error retry backoff, pruned when removed from routed models) to populate missing `kind`, unloaded Modelfile `num_ctx` (overridden by live `/api/ps` `context_length` when loaded), and `capabilities`.
  - `lmstudio`: `GET /api/v0/models` (`state: "loaded"` or `"not-loaded"`, plus filling missing `kind` from `type`, missing `context_window` from `loaded_context_length` only, and missing `capabilities` from `vlm` and `capabilities` entries such as `tool_use`, `vision`, and `reasoning`/`thinking`).
  - `llamacpp`: parses `data[].status.value`, served context length (`context_length` or `meta.n_ctx`), and `architecture.input_modalities` containing `"image"` (`capabilities.vision`) best-effort via `json.RawMessage` during the existing `/v1/models` discovery refresh (`60s` interval, zero extra HTTP calls, never failing discovery on unfamiliar shapes). No `/slots` probe is sent because it can trigger wake-up or autoload in `llama.cpp`, and because `--embedding` does not advertise a distinct kind in `/v1/models` or `/props`, non-chat `llama.cpp` models use `default_model_kind` or per-model `kind` in config.
- **Metadata precedence and served-only context limits:** Training or maximum context limits (`model_info.*.context_length`, `max_context_length`, `n_ctx_train`) are ignored so client configs never exceed the serving cap. Model kind resolves as `models.<id>.kind` > `/v1/models` `model_type`/`type` > backend adapter kind > `default_model_kind` > `chat`. Explicit config capability values (including `false`) always override auto-detected flags.
- **Independent polling loop:** One sequential `10s` background ticker (`5s` per-poll timeout, `4 MiB` body cap) runs per polled upstream (`omlx`, `ollama`, `lmstudio`) in both normal and `--demo` modes. No post-inference hook triggers polling. `llamacpp` refreshes with model discovery and clears cached residency on discovery failure.
- **Ephemeral state and clear-on-error:** `policy.Engine` stores runtime snapshots in a separate ephemeral map from `upstreamHealth`, never persisted to `state.yaml`, keyed by `(upstreamID, advertisedModelID)` and joined through `ModelUpstreams` at snapshot time so duplicate model IDs across upstreams never collide. On poll failure, previous memory and model residency readings are replaced immediately with `{Error: msg}`, causing Prometheus `MustNewConstMetric` series to disappear until the next successful poll.
- **Portal privacy boundary:** `/api/v1/me/status` includes disabled models with `enabled: false`, `runtime` omitted, and every `context_window` omitted that can change when the model is loaded (keeping `max_model_len` from the model list and explicit config `context_window` visible, plus `admin_only: true` for admin callers when turned off for members). `runtime.state` (`loaded`, `loading`, or `unloaded`) is exposed only on enabled `MemberModel` rows, with no `MemberUpstream.runtime` aggregate memory or raw loaded count, preventing disabled model residency from leaking. Admitted requests may copy the model's last polled in-memory residency label into SQLite `request_events.runtime_state` (migration v3) strictly for approximate warm vs cold TTFT reporting on models the caller was already allowed to invoke, without extra backend calls or mutations. `GET /v1/models`, `MemberUpstream.model_count`, and `/api/v1/shared/usage` stay filtered to enabled models only.
- **Minimal UI:** Inline residency badges appear next to model names and a neutral memory bar appears on the admin Overview only when an upstream reports memory or a telemetry error. `generic` upstreams render zero extra chrome.

## Addendum (2026-12-22, ADR 0016)

With [ADR 0016](0016-fair-turns-instead-of-auto-reserve.md) the reported **Model** sizes and memory limits decide when a request starts. The queue keeps the last known values after a failed poll, while the UI and the metrics still drop them. Telemetry stays read-only, never marks an **Upstream** as unhealthy, and an **Upstream** without it works as before. For `omlx`, the size comes from `estimated_size`, which is known before the **Model** is loaded.

## Addendum: Metadata in the public model list (2026-12-22)

`GET /v1/models` and `GET /v1/models/{id}` also return the known context window, output limit, and capabilities of a **Model**, with the field names of OpenRouter, because clients such as opencode read them. The values come from the config, then from discovery, then from the telemetry of the **Upstream** which serves the **Model**. A failed poll can therefore remove a value until the next successful one. Unknown values are left out instead of guessed. The list still contains only the **Models** which the caller may use, so the portal privacy boundary above does not change.

## Addendum: Context window of models turned off for members (2026-12-22)

The portal shows the context window of a **Model** that is turned off for members when the **Upstream** reports it as `max_model_len`, because this limit is normally the same whether the model is loaded or not. It stays hidden when it comes from runtime polling, or from `context_window`, `context_length` or `meta.n_ctx` in the model list. In router mode, llama.cpp can report a different `context_length` after a model is loaded, and `meta.n_ctx` is known only for a loaded model.

There is one known exception. When oMLX runs a model with its Splash engine and the full context does not fit into memory, it lowers `max_model_len` while the model is loaded. A member can then see the size of a turned off model change. oMLX does not mark such models while they are unloaded, so `kapi` cannot recognize them, and the exception is accepted.

## Addendum (2026-12-24, ADR 0018)

Since [ADR 0018](0018-pools-upstreams-models-and-names.md), a **Model** belongs to exactly one **Upstream**, so telemetry is joined by its full name. The memory limit which an **Upstream** reports applies to its own **Models**, also when `pools.<id>.memory` is set.

The memory bar uses `pools.<id>.memory` for an **Upstream** which reports its memory use but no limit, such as Ollama, when it is the only one in its **Pool**. With more of them, each bar would show the memory of the others as free, so there is none.

## Addendum (2026-12-25, ADR 0019)

Since [ADR 0019](0019-settings-owners-and-member-view.md), `/api/v1/me/status` contains only the **Models** which the caller can use, and the field `enabled` is gone. This replaces the parts of the portal privacy boundary about disabled models, and the addendum about their context window with its exception for oMLX.

Members see the memory bar in the portal since 2026-12-26. `/api/v1/me/status` contains the memory in use and the limit of each **Upstream** which the caller can use, and the size of each of their **Models** in memory. This replaces the rule of the portal privacy boundary that the portal gets no memory numbers.

The memory in use also counts **Models** which the member may not use. The bar shows them together with the KV cache as "Other", with the same label whether there are such **Models** or not, because a member must not learn that they exist. A member can see that "Other" grows, but not why. The telemetry error of an **Upstream** stays out of the portal, because it can contain an internal address.
