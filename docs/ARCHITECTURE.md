# kapi Architecture Specification

`kapi` is a standalone, single-binary Go reverse proxy, access control panel, and Prometheus telemetry exporter for sharing a personal or homelab OpenAI-compatible AI server (`oMLX`, `Ollama`, `vLLM`, `llama.cpp`, `LM Studio`, `SGLang`) with a small group of people.

Domain terms (**User**, **Client**, **Upstream**, **Pool**, **Model**, **Turn**, **Access Level**, **Pause**) are defined in [GLOSSARY.md](../GLOSSARY.md). Rationale for major decisions lives in [docs/adr/](adr/).

## 1. Listeners

- `--proxy-listen :8080`: API-key inference routes (`/v1/*`, `/openai/v1/*`) and `/healthz` only.
- `--trusted-proxy-listen`: Optional header-authenticated inference routes plus the member self-service portal (`/`, `/activity`, `/usage`, `/connect`) and member portal API (`/api/v1/me/*`, `/api/v1/shared/usage`, spec in `api/portal/openapi.yaml`).
- `--admin-listen 127.0.0.1:9090`: Loginless admin UI (`/`), the Control API (`/api/v1`, spec in `api/openapi.yaml`, ADR 0008), Prometheus `/metrics`, and `/healthz`.

Admin routes and `/metrics` are never mounted on proxy listeners, and `/api/v1/me/*` routes are never mounted on the admin or API-key proxy listeners.

## 2. Configuration & State

Declarative configuration uses pure `koanf/v2` layering:

1. Built-in struct defaults.
2. Repeatable `--config` YAML files (for example a non-secret ConfigMap plus a mounted secrets YAML).
3. Standard `koanf/providers/env/v2` (`KAPI_` prefix, `TransformFunc` stripping `KAPI_`, lowercasing, and replacing `__` with `.`), plus `mapstructure.StringToSliceHookFunc(",")` and `ErrorUnused: true`.
4. CLI flags (`--proxy-listen`, `--admin-listen`, `--state-file`).

`users`, `clients`, `upstreams` and `pools` are maps keyed by lowercase underscore-safe IDs (`^[a-z0-9]+(_[a-z0-9]+)*$`). All of them can be empty, because admins can add **Users**, **Clients** and **Upstreams** while `kapi` runs ([ADR 0019](adr/0019-settings-owners-and-member-view.md)). `Validate()` fails fast if any `user.name` is empty or duplicated, if any client has no `key`, if two clients have the same `key` or two users the same `identity`, if a client references an unknown user, if a `pool` is not declared or not used, or if a key in `models` does not begin with the ID of an upstream. `api_key` is optional so keyless local upstreams (`Ollama`, `llama.cpp`) work out of the box.

Runtime UI state persists atomically (temp file + rename) to `--state-file` (`state.yaml`): per-**User** **Pause** `(until, reason)` (absent `until` means indefinite), per-**Model** `member_enabled` map, `user_model_access` per-**User** per-**Model** overrides (`allow` / `deny`), per-**Pool** capacity overrides, and per-**Pool** **Access Levels** with their end time. It also contains the objects which admins created: `runtime_users`, `runtime_clients` (hashes of the API keys), `upstreams`, `default_upstreams`, `pools`, `budgets` and `models`. An object of the config files goes before one with the same ID. `Engine.Config()` returns both together, and every part of `kapi` must use it instead of the loaded config files. The queue and the **Turns** stay in memory. Normalized request events are stored separately in embedded pure-Go SQLite (ADR 0010).

## 3. Proxy & Protocol Handling

- **Client auth**: Constant-time lookup on `Authorization: Bearer <key>` or `x-api-key: <key>`. Upstream requests receive `Authorization: Bearer <api_key>` when the upstream has an `api_key` (`x-api-key` on the native paths of Anthropic), and redirects are not followed.
- **Model names** ([ADR 0018](adr/0018-pools-upstreams-models-and-names.md)): The full name is `<upstream>/<model>`. A name without an upstream leads to the first upstream in `default_upstreams` which offers the model, also when it is not healthy. For an unknown name, the upstreams which answered the last time are asked again at most once every 10 seconds, then the client gets `404`, or `502` when an upstream which could have the model never answered. Everything after the lookup uses the full name, and the upstream gets its own name for the model.
- **Strict route allowlist**: Defined in `internal/proxy/routes.go` (`GET /v1/models`, `GET /v1/models/{id}`, `GET /v1/kapi/status`, `POST /v1/chat/completions`, `/v1/responses`, `/v1/completions`, `/v1/embeddings`, `/v1/messages`, `/v1/messages/count_tokens`, `/v1/audio/transcriptions`, `/v1/audio/speech`, `/v1/rerank`, `/v1/systemone` for oMLX System One / TypeSafe decision models, `/v1/images/generations`, `/v1/images/edits`), with optional `/openai` prefix strip (`/openai/v1/*` -> `/v1/*`). All other paths return `404`.
- **Model metadata**: `GET /v1/models` and `GET /v1/models/{id}` return the model of the upstream with the known limits and capabilities added: `context_length`, `top_provider.max_completion_tokens`, `architecture.input_modalities`, `architecture.output_modalities` and `supported_parameters` (the field names of OpenRouter). The config goes before the values of the upstream. Unknown values are left out. The values are information for clients, `kapi` does not enforce them.
- **Error format**: Errors of `kapi` have the Anthropic format on `/v1/messages` and all paths below it, with the `kapi` code in `error.details.error_code`, and the OpenAI format on all other inference routes. Before a streaming queue keepalive commits a `200`, errors of the upstream about its account or its limits get a text of `kapi`, and the others are passed on unchanged. Once a keepalive has committed a `200`, later queue and upstream failures — including a header timeout — instead arrive as SSE error events with the same `kapi` error payloads, while activity and metrics keep the real status and reason. Requests to the upstreams and all responses contain only known headers ([ADR 0020](adr/0020-providers-as-upstreams.md)). When the upstream does not answer within `header_timeout`, the client gets `504` (`upstream_timeout`), unless a keepalive already committed the response.
- **Token counting**: `/v1/messages/count_tokens` needs the same access as an inference request, and an exhausted **Budget** blocks it. It is not part of the queue, takes no slot, uses no **Budget** time, and does not appear in the activity or the metrics. When the **Upstream** reports that the **Model** is not loaded, the client gets `503` with `x-should-retry: false` and can estimate the number instead.
- **Body handling**: Buffer inference POSTs up to `max_body_bytes` (`32 MiB` default) to decode `{model, stream, stream_options}` (or extract multipart `model` with pre-trim length validation). Forward the original bytes untouched except when `inject_stream_usage: true`, `"stream": true`, endpoint allows stream splicing, and `stream_options` is absent, in which case splice `,"stream_options":{"include_usage":true}` before the closing `}` without re-marshaling JSON.
- **Streaming**: Zero-buffering SSE and non-token response pass-through with `http.Flusher` per chunk, `http.Client.Timeout: 0`, `ResponseHeaderTimeout` (`5m`), per-chunk `SetWriteDeadline` (`15m`), and immediate upstream context cancellation on client disconnect.
- **Usage normalization**: `kapi_input_tokens_total` records total prompt tokens (cached + uncached) across all protocols. For `/v1/messages`, merge non-nil fields across `message_start` and `message_delta` and compute `input_tokens + cache_creation_input_tokens + cache_read_input_tokens`. For `/v1/responses`, handle both `response.completed` and `response.incomplete`. Record TTFT, decode seconds, and `kapi_stream_output_tokens_total` on streaming responses only (first to last content, reasoning, or tool-call delta).
- **Logging**: Structured JSON metadata logs via `slog` (never logging prompts, answers, or API keys).

## 4. Policy Engine

Evaluated atomically under one lock against `time.Now()` for the selected upstream's contention **Pool** (ADR 0013):
0. Global maintenance drain mode (`503`).

1. Exclusive access of another **User** to the target pool. The request waits when Exclusive ends within `queue_timeout`, otherwise it gets `503`.
2. **Pause** (timed or indefinite). Paused users get `503`.
3. **Model** member access (`admin` exempt). The lookup of the name checks it before the queue, and it is checked again here because it can change while a request waits. Denied requests get `404` (ADR 0019).
4. Rolling active-time **Budgets** which are enforced for the **User** (by default for `member` only, or for nobody with `enforce: false`). Exhausted budgets get `429`.

A request which passes these checks starts when its **Model** fits into memory and a slot is free. Otherwise it waits in the queue of the **Pool** ([ADR 0016](adr/0016-fair-turns-instead-of-auto-reserve.md)), and the checks run again before it starts:

- **Memory:** The sizes of the **Models** in use and of the requested one must add up to at most 90% of the limit. `pools.<id>.memory` applies to the whole **Pool**, and the limit which an **Upstream** reports applies to its own **Models**. **Users** take **Turns** when their **Models** do not fit together.
- **Slots:** `pools.<id>.max_concurrent_requests`, no limit by default. Active **Users** with the same **Access Level** share it equally. `/v1/embeddings` is exempt.
- **Access Level:** Requests of a higher level go first, and High and Top keep their **Models** in memory during pauses. A **User** who has waited for half of `queue_timeout` is next, whatever their level is.

A request which waits longer than `queue_timeout` gets `503` (`pool_busy`) with `Retry-After` (`< 60s`) and IETF `RateLimit` headers. The other policy `503` responses include `x-should-retry: false` and omit `Retry-After`.

A streaming request (`stream: true`) which waits in the queue gets nothing for the first 2 minutes, then a `200` SSE response with `: keepalive` comments every 10 seconds until it leaves the queue. Once that `200` is committed, later queue and upstream failures arrive as SSE error events, while activity and metrics keep the real status and reason. Non-streaming requests are unchanged.

When the upstream answers with a status from `retry_on_status` (default `[507]`), the request goes back into the queue with its original position and deadline, and starts when no other request is running in the pool. The second rejection goes to the client.

## 5. Prometheus Metrics & Monitoring Templates

A custom Prometheus collector emits fresh snapshots on every scrape (zero stale label churn):

- `kapi_pool_access_level{pool}` (the highest one, `0=normal`, `1=high`, `2=top`, `3=exclusive`)
- `kapi_pool_access_level_end_timestamp_seconds{pool}` (`0=normal, or no end`, `>0=unix seconds`)
- `kapi_model_member_enabled{model}` (`0`/`1`)
- `kapi_model_loaded{upstream, model}` (`1=loaded`, `0=loading or unloaded`)
- `kapi_active_requests{user, client, model}`
- `kapi_request_active_seconds_total{user, client, model}` (completed + elapsed in-flight)
- `kapi_pool_max_concurrent_requests{pool}`
- `kapi_pool_active_requests{pool}`
- `kapi_pool_queued_requests{pool}`
- `kapi_pool_user_access_state{pool, user}` (`0=allowed`, `5=denied_blocked`, `6=denied_blocked_indef`, `7=low`, `8=high`, `9=top`, `10=exclusive`, `11=denied_exclusive`)
- `kapi_pool_user_available_at_timestamp_seconds{pool, user}` (`0=now`, `-1=indefinite`, `>0=unix seconds`)

Inference counters and histograms (`kapi_requests_total`, `kapi_input_tokens_total`, `kapi_cache_read_input_tokens_total`, `kapi_output_tokens_total`, `kapi_stream_output_tokens_total`, `kapi_decode_seconds_total`, `kapi_ttft_seconds`, `kapi_request_duration_seconds`, `kapi_denied_requests_total`) normalize unrecognized models to `model="unknown"`.

Generic Grafana Admin and Shared dashboards, `monitoring/generate-shared.sh` (recursive fail-closed stripper), `monitoring/pricing.vmrule.yaml`, and `monitoring/power.vmrule.yaml` ship alongside the binary.
