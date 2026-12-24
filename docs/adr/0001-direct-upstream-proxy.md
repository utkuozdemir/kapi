# Direct Upstream Proxy Over Gateway Chaining

`kapi` proxies directly to an OpenAI-compatible **Upstream** and parses SSE and JSON usage, prompt-cache tokens, time-to-first-token, and decode seconds itself, rather than wrapping another gateway's admin API or sitting in front of a second proxy. This keeps a single source of truth for keys, models, and metrics, avoids fighting another gateway's declarative config reconciliation, and makes `kapi` a self-contained generic tool for any OpenAI-compatible server (`oMLX`, `Ollama`, `vLLM`, `llama.cpp`, `LM Studio`, `SGLang`).

## Considered Options

- **Off-path controller mutating an existing gateway's API**: rejected because it cannot observe in-flight requests per **User**, cannot return timed denial messages, fights declarative config on restart, and couples `kapi` to one vendor API.
- **Thin proxy in front of another gateway**: rejected because it duplicates user/key configuration, splits metrics across two schemas, and keeps a second stateful gateway running for a single local upstream.

## Consequences

- `kapi` owns SSE/JSON usage parsing across `/v1/chat/completions`, `/v1/responses`, `/v1/completions`, `/v1/embeddings`, and `/v1/messages`, backed by golden stream fixtures and Go fuzz tests.
  - _Addendum:_ `kapi` now supports multiple shared-hardware **Upstreams** (`upstreams.<id>`) routed by discovered model ID under one shared policy lock, preserving each failed upstream's last-known routes during partial discovery outages. The route allowlist (`internal/proxy/routes.go`) also covers `/v1/audio/transcriptions`, `/v1/audio/speech`, `/v1/rerank`, `/v1/systemone`, `/v1/images/generations`, and `/v1/images/edits`, streaming non-token responses straight through without buffering.
- Structured JSON metadata logs (`slog`, never logging prompts or answers) replace an embedded SQLite request-log database.
  - _Superseded in part by [ADR 0010](0010-embedded-sqlite-event-store.md):_ `kapi` now stores normalized request-event metadata in embedded pure-Go SQLite (`:memory:` by default, optional disk persistence via `storage.path`). Prompts, responses, and raw API keys are still never stored or logged.

## Addendum (2026-12-21, ADR 0013)

Duplicate model IDs across healthy upstreams are now retained as ordered candidate slices (`modelRoutes[model]`) rather than dropping later upstreams. Requests pick the first healthy candidate (honoring an optional `models.<id>.upstream` pin) once before body rewriting and admission, and bind both upstream and contention group to the request lease. Contention spillover is not performed.

## Addendum (2026-12-24, ADR 0018)

[ADR 0018](0018-pools-upstreams-models-and-names.md) replaces the failover between **Upstreams** with the same **Model**. The **Upstream** is now part of the name of a **Model**, and a request never moves to another **Upstream**. `models.<id>.upstream` is removed. The known **Models** of an **Upstream** which does not answer still stay in the list.
