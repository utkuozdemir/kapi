# Metrics and dashboards

`kapi` serves Prometheus metrics at `/metrics` on the admin address (port `9090`). In the Helm chart, `serviceMonitor.enabled: true` sets up the scraping.

## Requests and tokens

These metrics have the labels `user`, `client` and `model`:

| Metric | Meaning |
|---|---|
| `kapi_requests_total` | Finished requests. Also has `endpoint` and `status`. |
| `kapi_denied_requests_total` | Requests which `kapi` refused. Also has `reason`. |
| `kapi_active_requests` | Requests which run now. |
| `kapi_request_active_seconds_total` | Active time, including the requests which run now. |
| `kapi_request_duration_seconds` | Duration of requests (histogram). |
| `kapi_ttft_seconds` | Time to the first token of streaming requests (histogram). |
| `kapi_input_tokens_total` | Prompt tokens, cached and not cached. |
| `kapi_cache_read_input_tokens_total` | Prompt tokens which came from the cache. |
| `kapi_output_tokens_total` | Generated tokens. |
| `kapi_stream_output_tokens_total` | Generated tokens of streaming requests with a measurable speed. |
| `kapi_decode_seconds_total` | Time between the first and the last token of these requests. |

The generation speed in tokens per second:

```promql
sum by (model) (rate(kapi_stream_output_tokens_total[5m]))
  / sum by (model) (rate(kapi_decode_seconds_total[5m]))
```

The label `user` contains the ID. `kapi_user_info` maps it to the name. A model which `kapi` does not know has `model="unknown"`.

## Access and limits

| Metric | Meaning |
|---|---|
| `kapi_user_access_state` | `0` normal, `5` paused, `6` paused without an end, `7` low, `8` high, `9` top, `10` exclusive, `11` blocked by exclusive access of another user. |
| `kapi_user_available_at_timestamp_seconds` | When the user can send requests again. `0` is now, `-1` is unknown. |
| `kapi_user_budget_used_seconds`, `kapi_user_budget_limit_seconds` | Used and allowed active time, by `user` and `budget`. |
| `kapi_user_budget_available_timestamp_seconds` | When a limit stops blocking the user. `0` means that it does not block. |
| `kapi_model_member_enabled` | `1` when members can use the model. |
| `kapi_auth_rejected_total` | Requests with a wrong or missing login, by `listener` and `reason`. |

## Groups and servers

| Metric | Meaning |
|---|---|
| `kapi_group_active_requests`, `kapi_group_queued_requests` | Running and waiting requests. |
| `kapi_group_queue_wait_seconds` | Total time an admitted request waited in a group queue before admission, by `group` and scheduler `reason` (`memory`, `slot`, `exclusive`). Waits are summed over segments when a rejected attempt goes back into the queue. Only admitted requests which actually waited are observed, so the count is the number of waited admissions, not all requests, and requests which time out or are cancelled in the queue are not included. |
| `kapi_group_max_concurrent_requests` | Limit of running requests, `0` for no limit. |
| `kapi_group_access_level` | Highest access level in the group: `0` normal, `1` high, `2` top, `3` exclusive. |
| `kapi_group_access_level_end_timestamp_seconds` | When this access level ends. `0` means normal, or no end. |
| `kapi_group_user_access_state` | Like `kapi_user_access_state`, for each group. |
| `kapi_upstream_memory_used_bytes`, `kapi_upstream_memory_limit_bytes` | Memory which the AI server reports. |
| `kapi_model_loaded` | `1` when the model is in memory. |
| `kapi_max_concurrent_requests` | Limit which is set for the primary server. |
| `kapi_storage_errors_total` | Errors of the request history. |

## Grafana dashboards

Import these files from [monitoring/](../monitoring/):

- `kapi-admin.dashboard.json` shows everything.
- `kapi-shared.dashboard.json` leaves out costs, energy and the access of single users, so you can show it to your users.

`monitoring/generate-shared.sh` creates the shared dashboard from the admin one, and stops when a panel would show something that it must not.

## Costs and energy

Two rule files for VictoriaMetrics add costs and energy to the admin dashboard. Both are templates, so replace the example values:

- `pricing.vmrule.yaml` has prices per token. With them, you see what the same usage would cost at a cloud provider.
- `power.vmrule.yaml` divides the measured energy of a smart plug between the users, by their active time.
