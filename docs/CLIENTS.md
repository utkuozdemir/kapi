# Connecting tools

A tool needs two things: the base URL and an API key.

- Base URL for tools which use the OpenAI API: `http://<your-machine>:8080/v1`
- Base URL for tools which use the Anthropic API, such as Claude Code: `http://<your-machine>:8080`
- API key: the key of the client. An admin adds a client on the **Users** page or in the config

The **Connect** page in the admin UI and in the portal generates configs for OpenCode, Claude Code and Codex, with the models and their limits filled in.

Give each tool its own client. You then see their usage separately, and can replace one key without touching the others. In a config file:

```yaml
clients:
  bob_opencode:
    user: bob
  bob_open_webui:
    user: bob
    model_kinds: [chat] # list only chat models
```

## Model names

A tool can use the names from `GET /v1/models`. A name such as `qwen3-30b` works when its upstream is in `default_upstreams`. The full name, such as `mac/qwen3-30b`, always works. The other models of a request to a provider, such as `models`, `fallbacks` or the model of a tool, need the name which the provider uses, without the upstream. The OpenRouter tools `openrouter:advisor` and `openrouter:image_generation` work only with a `model` in their parameters, and `openrouter:fusion` only with `analysis_models`. See [Model names](CONFIGURE.md#model-names).

## Supported endpoints

| Endpoint | Used for |
|---|---|
| `GET /v1/models`, `GET /v1/models/{id}` | List of models, with context size and capabilities when known |
| `POST /v1/chat/completions`, `/v1/completions`, `/v1/responses` | Text, OpenAI API |
| `POST /v1/messages`, `/v1/messages/count_tokens` | Text, Anthropic API |
| `POST /v1/embeddings`, `/v1/rerank` | Search |
| `POST /v1/audio/transcriptions`, `/v1/audio/speech` | Speech to text, text to speech |
| `POST /v1/images/generations`, `/v1/images/edits` | Images |
| `POST /v1/systemone` | Decision models of oMLX |
| `GET /v1/kapi/status` | Whether the caller can send requests now |

An endpoint works when the upstream supports it. All of them also work under `/openai/v1/`. Other paths return `404`.

`kapi` passes the body of a request on as it is, with two exceptions:

- For streaming requests, it asks the upstream to include the token usage. `inject_stream_usage: false` turns this off.
- It replaces the model name with the name which the upstream knows, so `mac/qwen3-30b` becomes `qwen3-30b`.

An upstream gets only the headers which the APIs need, such as `Content-Type` and `Anthropic-Beta`.

## Errors

Errors have the format of the API which the tool uses, OpenAI or Anthropic.

| Status | Code | Meaning |
|---|---|---|
| `401` | | The API key is wrong or missing. |
| `404` | `model_not_found` | No upstream has this model, or it is not enabled for this user. An admin sees which one in the activity. |
| `429` | `budget_exceeded` | The budget is used up. |
| `429` | `upstream_rate_limit` | The upstream limits the requests of `kapi`. Try again later. |
| `502` | `upstream_error` | The upstream does not answer. |
| `502` | `upstream_account_error` | The upstream does not accept the key of `kapi`, or the account has no credit. Only an admin can solve this. |
| `502` | `upstream_refused` | The upstream refused the request, for example because of its content. |
| `503` | `pool_busy` | The request waited for too long, or the queue is full. Try again. |
| `503` | `exclusive` | Another user has exclusive access. |
| `503` | `request_canceled` | An admin canceled the request. |
| `504` | `upstream_timeout` | The upstream did not answer in time, see `header_timeout`. |

Paused users and maintenance also cause a `503`, with the reason in the message. For errors where another try does not help, `kapi` adds the header `x-should-retry: false`, which many tools respect.

Other errors of the upstream are passed on unchanged.

## Timeouts

Two waits can come before the first byte of an answer. A request can wait up to 4 minutes in the queue (`queue_timeout`). After it starts, the upstream has up to 5 minutes to load the model and read the prompt (`header_timeout`). If a tool gives up earlier, raise its timeout, or lower these two.
