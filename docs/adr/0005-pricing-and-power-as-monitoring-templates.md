# Pricing and Power Attribution as Monitoring Templates

In v1, reference token pricing (`$`) and smart-plug power attribution (`W`, `kWh`, `€`) live as generic Prometheus/VictoriaMetrics recording-rule templates and Grafana Owner plus Shared dashboards in `monitoring/` rather than inside the `kapi` Go binary. Keeping these outside the binary avoids outbound internet fetches (`openrouter.ai`), avoids coupling an AI proxy to home electricity tariffs, and lets `kapi` export pure inference and access metrics (`kapi_request_active_seconds_total` joins cleanly with any smart-plug energy counter).

## Consequences

- `kapi` requires zero public internet egress (LAN upstream only).
- A follow-up issue tracks bringing optional pricing/power configuration into `kapi` itself once real-world UX pain points are clear.

## Addendum (2026-12-24, ADR 0018)

The `model` label contains the full name since [ADR 0018](0018-pools-upstreams-models-and-names.md), for example `mac/qwen3-30b`. The price rules need the same names. An **Upstream** can also be a remote API, so `kapi` sends requests to the internet only when the config contains such an **Upstream**.
