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

- Requests with a body need `Content-Type: application/json`.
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
```

`kapi ctl --help` lists all commands. Set `--admin-url` or `KAPI_ADMIN_URL` when `kapi` runs on another machine. `--json` prints the raw answer.

`kapi config print` shows the config which results from all files, variables and flags, without the secrets. The command does not start the proxy.

## MCP

AI agents can use `kapi` through MCP. It is off by default:

```yaml
mcp:
  role: viewer # or operator
```

The endpoint is `/mcp` on the admin address, for example `http://localhost:9090/mcp`.

- `viewer` offers status, activity, usage and config.
- `operator` adds tools which change something, such as pausing a user or turning a model on for members.

`viewer` protects against mistakes of an agent. It is not a security boundary, because an agent which can reach `/mcp` can also reach the API on the same address.
