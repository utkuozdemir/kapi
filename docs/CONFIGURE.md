# Configuration

You can set up `kapi` in the admin UI, in config files, or in both:

- **In the UI:** Start `kapi` without a config and open the admin UI. You can add upstreams, users, clients and budgets there, and the changes apply at once. They are in the [state file](#state-file).
- **In files:** `kapi` reads them once at startup. This suits setups which are kept in git. The UI shows what comes from a file with a lock, and does not change it.

Each upstream, user, pool, budget and model entry comes completely from one of the two. When both have one with the same ID, the file wins and the log contains a warning. Pauses, access levels and the access to models can always be changed in the UI.

The rest of this page is about the files. Complete examples for common setups are in [examples/](../examples/):

| File | Setup |
|---|---|
| [minimal.yaml](../examples/minimal.yaml) | One machine, only the necessary settings |
| [single-host.yaml](../examples/single-host.yaml) | One machine, users have API keys |
| [secrets.yaml](../examples/secrets.yaml) | The API keys for it, in a second file |
| [trusted-header.yaml](../examples/trusted-header.yaml) | Sign-in through Tailscale Serve |
| [two-upstreams.yaml](../examples/two-upstreams.yaml) | Two AI servers on one machine |
| [two-machines.yaml](../examples/two-machines.yaml) | Two machines with the same model |
| [two-gpus.yaml](../examples/two-gpus.yaml) | One machine with two GPUs |
| [with-provider.yaml](../examples/with-provider.yaml) | An AI server at home and a provider |
| [helm-values.yaml](../examples/helm-values.yaml) | Values for the Helm chart |

## Where settings come from

A later source wins over an earlier one:

1. Defaults, listed in the tables below.
2. YAML files given with `--config`. You can use the flag several times, and the files are merged in this order.
3. Environment variables which start with `KAPI_`.
4. Command line flags.

Files are merged key by key, so one file can contain `clients.bob_laptop.user` and another one `clients.bob_laptop.key`. A list replaces the earlier list.

An unknown key stops `kapi` at startup with an error, so a typo does not go unnoticed. `kapi config print` shows the result of all sources, without the secrets.

Editors which support JSON Schema can complete and check the file. For the YAML language server, put this in the first line:

```yaml
# yaml-language-server: $schema=https://raw.githubusercontent.com/utkuozdemir/kapi/main/docs/config.schema.json
```

### Environment variables

The name is `KAPI_` and the path of the key in upper case, with two underscores between the parts:

| Key | Environment variable |
|---|---|
| `admin_listen` | `KAPI_ADMIN_LISTEN` |
| `upstreams.mac.api_key` | `KAPI_UPSTREAMS__MAC__API_KEY` |
| `clients.bob_laptop.key` | `KAPI_CLIENTS__BOB_LAPTOP__KEY` |

Lists are separated by commas: `KAPI_UPSTREAMS__MAC__RETRY_ON_STATUS=507,503`. Set the keys under `models` in a file, because model names usually contain characters which a variable name cannot.

The variables which Kubernetes creates for a Service named `kapi`, such as `KAPI_SERVICE_HOST`, are ignored.

### Flags

| Flag | Key |
|---|---|
| `--config` | A YAML file, can be repeated |
| `--proxy-listen` | `proxy_listen` |
| `--trusted-proxy-listen` | `trusted_proxy_listen` |
| `--trusted-header` | `trusted_header` |
| `--admin-listen` | `admin_listen` |
| `--state-file` | `state_file` |
| `--demo` | Starts the [demo](DEMO.md) and ignores the config |

### Secrets

Keep API keys out of the main file. Put them into environment variables, or into a second file:

```sh
kapi --config config.yaml --config secrets.yaml
```

### Values

- Durations: `90s`, `10m`, `1h30m`, `7d`.
- Memory sizes: `96GiB` or `104GB`. A number without a unit means bytes.
- IDs of users, clients, upstreams and pools: lowercase letters and digits, with single underscores between words, such as `bob_laptop`.

## Addresses

| Key | Default | Meaning |
|---|---|---|
| `proxy_listen` | `:8080` | Address for tools with an API key. The key is sent as `Authorization: Bearer <key>` or `x-api-key: <key>`. |
| `admin_listen` | `127.0.0.1:9090` | Address of the admin UI, the API and the metrics. It has no login. In a container, it must be `:9090`. |
| `admin_hosts` | `[]` | Public host names of the admin address, such as `kapi.example.com` when a reverse proxy is in front of it. IP addresses, names without a dot and names which end with `.localhost`, `.local`, `.internal`, `.home.arpa`, `.lan` or `.svc` always work. The Helm chart adds the names of its own Ingress. |
| `trusted_proxy_listen` | empty | Address for users who are signed in by another proxy. Needs `trusted_header`. |
| `trusted_header` | empty | Header which contains the identity of the user, such as `Tailscale-User-Login`. `Authorization`, `Cookie` and `x-api-key` are not allowed. |
| `trusted_name_header` | empty | Header with the display name for users who are added automatically, such as `Tailscale-User-Name`. |
| `trusted_auto_provision` | `disabled` | What happens with unknown users: `disabled`, `allow` or `paused`. See [PORTAL.md](PORTAL.md#adding-users-automatically). |

`max_body_bytes` (default `33554432`, 32 MiB) is the size of the largest request which `kapi` accepts.

The addresses must differ. Read [SECURITY_MODEL.md](SECURITY_MODEL.md) before you expose one of them.

## `users`

A map from ID to user.

| Key | Default | Meaning |
|---|---|---|
| `name` | required | Display name, different for each user. |
| `role` | required | `admin` or `member`. Admins can use every model, and budgets do not block them by default. |
| `identity` | empty | Value of `trusted_header` for this user, different for each user. Upper and lower case do not matter. Needs `trusted_proxy_listen`. See [PORTAL.md](PORTAL.md). |

The role does not give access to the admin UI. Everyone who can reach `admin_listen` can use it.

## `clients`

A map from ID to client. A client is one tool or device of a user, with its own key. Admins can also add clients in the UI, for the users in a file too. `kapi` then creates the key and saves only a hash of it.

| Key | Default | Meaning |
|---|---|---|
| `user` | required | ID of the user. |
| `key` | required | API key for `proxy_listen`, different for each client. |
| `model_kinds` | all | Kinds of models which appear in the model list of this client, such as `[chat]`. See [Kinds](#kinds). It does not block requests. |

Requests of a user who signed in with an identity count for the client `<user>_trusted`. `kapi` creates it, so no client in the config can have this ID.

## `upstreams`

A map from ID to upstream. An upstream is an AI server or the API of a provider.

```yaml
upstreams:
  mac:
    type: omlx
    url: http://127.0.0.1:8000

default_upstreams: [mac]
```

The ID is part of the [names of the models](#model-names), so name the place or the purpose, such as `mac` or `mac_images`. Do not change it later. An upstream with another ID is a new one for `kapi`, without the access rules and the history of the old one. To change what the UI shows, set `name`.

| Key | Default | Meaning |
|---|---|---|
| `url` | required, except for providers | Address, such as `http://127.0.0.1:8000`. `kapi` adds `/v1` when the address has no path, and otherwise uses it as it is, such as `https://ai.example.com/api/v1`. It cannot have a query. |
| `type` | empty | `omlx`, `ollama`, `lmstudio`, `llamacpp`, `vllm`, `sglang` or `generic`, or a provider: `openrouter`, `openai`, `anthropic` or `google`. See [Types](#types). |
| `api_key` | empty | API key, if the upstream needs one. Providers always need one. |
| `models` | all | Which models of the upstream appear in `kapi`, such as `[qwen3-30b, "openai/*"]`. `*` stands for any text. |
| `default_member_access` | see `policy` | Whether members can use its models while no admin decided anything, `allow` or `deny`. |
| `name` | ID | Name in the UI. |
| `pool` | ID of the upstream | [Pool](#pools) of the upstream. |
| `default_model_kind` | empty | [Kind](#kinds) of the models when the upstream does not report it. |
| `header_timeout` | `5m` | How long the upstream can take until it starts to answer. This includes loading the model and reading the prompt. |
| `stream_write_timeout` | `15m` | How long `kapi` waits for a caller who does not read the answer. After that, the request is canceled. |
| `retry_on_status` | `[507]` | Errors which mean that the memory is full. The request goes back into the queue and runs again alone. After a second error, the caller gets it. The memory errors which oMLX sends with a `400` or `503` are always recognized by their code, so do not add these two here. |
| `inject_stream_usage` | `true` | Asks the upstream to include the token usage in streaming answers. Without it, tokens may be missing in the statistics. |

### Types

With some types, `kapi` asks the upstream which models are in memory:

| Type | What `kapi` reads |
|---|---|
| `omlx` | Loaded models, their sizes, the memory limit |
| `ollama` | Loaded models, their sizes, context size, capabilities |
| `lmstudio` | Loaded models, context size, capabilities |
| `llamacpp` | Loaded models, context size, image input |
| `vllm`, `sglang`, `generic` | Only the model list |

`kapi` only reads. It never loads or unloads a model itself.

`openrouter`, `openai`, `anthropic` and `google` are providers, so their models run on the internet. `kapi` knows the addresses, so they need only an `api_key`:

```yaml
upstreams:
  openrouter:
    type: openrouter
    # the key is in KAPI_UPSTREAMS__OPENROUTER__API_KEY
    models: ["anthropic/*", "openai/*"]
    default_member_access: deny
```

`kapi` does not know what a request costs. Set a spending limit for the key at the provider.

## Model names

The full name of a model is the ID of its upstream, a slash, and the name on this upstream, such as `mac/qwen3-30b`. The same model on two upstreams is two models, each with its own access and statistics. The UI, `models` in the config, and the metrics use the full name.

Full names always work in a request. Short names such as `qwen3-30b` work for the upstreams in `default_upstreams`:

| Key | Default | Meaning |
|---|---|---|
| `default_upstreams` | `[]` | Upstreams for short names. The first one which has the model gets the request. |
| `strip_model_prefixes` | `[]` | Prefixes which are removed from a name which `kapi` does not know, such as `openai/`. |

A request goes to this upstream also when it is busy or does not answer. `kapi` never sends it to another one. The model list of the API contains the short name when it leads to the model, and the full name otherwise.

There is one exception. After a restart, `kapi` does not know the models of an upstream which is off. Until it is back, a short name can lead to the next upstream in the list which has a model with this name.

`kapi` reads the model lists of your AI servers once a minute, and the ones of providers every 15 minutes. When a request has a name which `kapi` does not know, it asks again, so a new model works at once. It asks a provider at most once a minute. The models of an upstream which does not answer stay in the list.

## `pools`

A pool is a set of upstreams which share the same memory and computing power. Requests in different pools never wait for each other. [SHARING.md](SHARING.md) explains how requests share a pool.

Every upstream has its own pool, with the ID of the upstream. Set `pool` when upstreams run on the same machine:

```yaml
upstreams:
  mac:
    url: http://127.0.0.1:8000
  mac_images:
    url: http://127.0.0.1:8188
    pool: mac

pools:
  mac:
    memory: 96GiB
```

| Key | Default | Meaning |
|---|---|---|
| `name` | see below | Name in the UI. |
| `memory` | none | Memory which all models of the pool can use together, such as `96GiB`. |
| `turn_duration` | `30s` | How long a user keeps their models in memory while another user waits. |
| `max_concurrent_requests` | `0` | How many requests can run at the same time, `0` for no limit. |
| `queue_timeout` | `4m` | How long a request can wait. `0s` turns the queue off. |

You need an entry here to change one of these settings, or when an upstream uses the pool of another upstream or a new one. An empty entry such as `mac: {}` is enough. Without `name`, a pool has the name of its upstream when this is the only upstream and has the same ID. Otherwise, it has its ID as the name.

An upstream of the type `omlx` also reports a limit, which applies to its own models. When both limits are known, a model must fit into both. When none is known, no request waits for memory. The memory bar on the overview shows the limit of the upstream, or `memory` when the upstream reports none and is the only one in its pool.

## `policy`

| Key | Default | Meaning |
|---|---|---|
| `default_member_access` | `deny` | Whether members can use a model for which an admin has not decided anything, `allow` or `deny`. An upstream can have its own value. Members do not see models which they cannot use. |
| `budgets` | none | How long the requests of a user can run within a time window, see below. |
| `max_user_api_keys` | `0` | How many API keys each user can create in the portal. |

Each entry of `budgets` has:

| Key | Default | Meaning |
|---|---|---|
| `window` | required | Length of the rolling window, in whole minutes, such as `5h` or `7d`. |
| `max_active_time` | required | Active time which a user can have within the window. |
| `enforce` | `true` | Whether the budget blocks members. An admin can change this for each user in the UI. |

If the history is on disk, `storage.retention` must be at least as long as the longest window.

## `storage`

The history of requests for the **Activity** and **Usage** pages.

| Key | Default | Meaning |
|---|---|---|
| `path` | in memory | SQLite file, such as `/var/lib/kapi/events.db`. |
| `retention` | `30d` | Older requests are deleted. `0s` keeps everything. |
| `activity_buffer_size` | `1000` | How many requests are kept when the history is only in memory, up to `10000`. |

`kapi` works without the file. If the file is damaged, the history is kept in memory until the next start. [Litestream](https://litestream.io/) can back it up while `kapi` runs.

## `models`

Extra information about models. The key is the [full name](#model-names). This section does not decide which models exist or who can use them.

```yaml
models:
  mac/qwen3-coder-30b:
    tags: [coding, fast]
    context_window: 131072
    max_output_tokens: 32768
    capabilities:
      tools: true
    scores:
      overall: 72
      source: Example leaderboard, May 2026
      url: https://example.com/benchmarks/qwen3-coder
```

| Key | Default | Meaning |
|---|---|---|
| `memory` | reported by the upstream | Memory which the model needs, such as `38GiB`. |
| `kind` | detected | [Kind](#kinds) of the model. |
| `context_window` | detected | Context size in tokens. |
| `max_output_tokens` | detected | Longest answer in tokens. |
| `capabilities.tools`, `.reasoning`, `.vision` | detected | `true` or `false`. |
| `url` | see `ui.model_url_template` | Link of the model name. A name such as `org/model` links to Hugging Face. |
| `tags` | `[]` | Up to 6 labels, at most 24 characters each. |
| `scores.overall`, `.coding`, `.general` | none | Scores from 0 to 100. |
| `scores.source`, `scores.url` | empty | Where the scores come from (at most 60 characters), and a link. |

`context_window`, `max_output_tokens` and `capabilities` are used for the configs on the **Connect** page and in `/v1/models`. `kapi` does not check requests against them. A detected context size is the one which the upstream uses now, not the largest one which the model supports.

### Kinds

The kind of a model is `chat`, `embedding`, `image`, `audio`, `rerank` or `decision`. `kapi` uses the first one it finds: `models.<id>.kind`, the model list of the upstream, the details which `ollama` and `lmstudio` report, `default_model_kind`, and then `chat`.

`ollama` and `lmstudio` report the kind a bit later than the model list. Set `kind` for models which must never appear as `chat`.

## `mcp`

| Key | Default | Meaning |
|---|---|---|
| `role` | empty | What MCP clients can do, `viewer`, `operator` or `admin`. MCP is off without a role. See [API.md](API.md#mcp). |

## `ui`

| Key | Default | Meaning |
|---|---|---|
| `proxy_url` | empty | Base URL for users, shown with a copy button. |
| `dashboard_url` | empty | Adds a button which opens your Grafana dashboard. |
| `model_url_template` | empty | Link for models without a `url`, such as `https://ollama.com/library/{id}`. `{id}` is the name without the upstream. |

Everyone who can open the UI sees these addresses, so do not put secrets into them.

## State file

`state_file` (default `state.yaml`) contains everything which was changed at runtime:

- maintenance, pauses and access levels
- announcements
- access to models, and changes to a budget for single users
- changed limits of pools
- users, upstreams, pools, budgets and model details which were added in the UI, and users who were added automatically
- clients which were added in the UI or the portal, with a hash of the API key
- API keys of upstreams which were entered in the UI, in plain text

Only the user who runs `kapi` can read the file. `kapi` writes it after each change and reads it at startup. The directory must be writable. Use the UI or the API to change it, and do not edit the file while `kapi` runs. The queue is not saved.

The file has a `version`. If `kapi` does not know the version, it stops at startup, and the error names the keys to remove from a file of an older release. The keys of your users can stay.
