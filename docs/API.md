# API, command line and MCP

Everything the admin UI does goes through an API. Scripts, Home Assistant or an AI agent can use it too.

The API is on the admin address (`admin_listen`, port `9090`) and has no login, like the UI. Keep the admin address on a trusted network.

## Control API

The OpenAPI document is at `/api/v1/openapi.yaml`, and in the repository as [api/openapi.yaml](../api/openapi.yaml).

```sh
# what is going on now
curl -s localhost:9090/api/v1/status

# pause Bob for 4 hours, and resume him
curl -X PUT localhost:9090/api/v1/users/bob/pause \
  -H 'Content-Type: application/json' -d '{"duration":"4h"}'
curl -X DELETE localhost:9090/api/v1/users/bob/pause

# let Alice go first for 2 hours
curl -X PUT localhost:9090/api/v1/users/alice/access-level \
  -H 'Content-Type: application/json' -d '{"level":"high","pool":"mac","duration":"2h"}'
```

You can also set up `kapi` through the API:

```sh
# add an upstream, only admins can use its models at first
curl -X POST localhost:9090/api/v1/upstreams \
  -H 'Content-Type: application/json' \
  -d '{"type":"ollama","url":"http://127.0.0.1:11434","name":"Mac","default_member_access":"deny"}'

# add a user and a client, whose API key is only in this answer
curl -X POST localhost:9090/api/v1/users \
  -H 'Content-Type: application/json' -d '{"name":"Bob","role":"member"}'
curl -X POST localhost:9090/api/v1/users/bob/clients \
  -H 'Content-Type: application/json' -d '{"name":"laptop"}'
```

- Requests with a body need `Content-Type: application/json`.
- Objects in a config file can only be changed there. The API answers with `409`.
- Durations look like `30m` or `2h`.
- A pause without `duration` has no end. A high, top or exclusive access level without `duration` lasts 2 hours. `"indefinite": true` keeps high or top until an admin changes it.
- Errors have the format of the OpenAI API: `{"error": {"code", "message", "type"}}`.

## kapi ctl

The binary is also a client for this API:

```sh
kapi ctl status
kapi ctl user pause bob --duration 4h --reason "Back on Monday"
kapi ctl user access alice high --pool mac --duration 2h
kapi ctl usage --range 7d --group-by model
kapi ctl maintenance on --reason "Updating models"
kapi ctl announcement add "Update on Saturday" --text "The Mac is off from **10:00 to 12:00**." --duration 3d
```

`kapi ctl --help` lists all commands. Set `--admin-url` or `KAPI_ADMIN_URL` when `kapi` runs on another machine. `--json` prints the raw answer.

`kapi config print` shows the config which results from all files, variables and flags, without the secrets. The command does not start the proxy.

## MCP

AI agents can use `kapi` through MCP. It is off by default:

```yaml
mcp:
  role: viewer # or operator, admin
```

The endpoint is `/mcp` on the admin address, for example `http://localhost:9090/mcp`.

- `viewer` offers status, activity, usage and config.
- `operator` adds tools for daily work, such as pausing a user or turning a model on for members.
- `admin` adds tools which create, change and remove users, clients, upstreams, budgets, announcements and the settings of pools. No tool accepts the API key of an upstream. Enter it in the UI.

`viewer` protects against mistakes of an agent. It is not a security boundary, because an agent which can reach `/mcp` can also reach the API on the same address.
