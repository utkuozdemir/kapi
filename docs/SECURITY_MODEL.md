# Security model

This page explains which parts of `kapi` you can expose, and what `kapi` stores. To report a problem, see [SECURITY.md](../.github/SECURITY.md).

## The three addresses

| Address | Default | Login | Who should reach it |
|---|---|---|---|
| `proxy_listen` | `:8080` | API key | Your users |
| `trusted_proxy_listen` | off | Header from your proxy | Only that proxy |
| `admin_listen` | `127.0.0.1:9090` | None | Only you |

- **The admin address has no login.** Whoever can open it can change everything and see the activity of all users. By default, only programs on the same machine can open it. For access from elsewhere, put a proxy with a login in front of it. It is never served on the other two addresses.
- **The admin address accepts only names it knows.** Otherwise a website could point its own domain at `kapi` and use it through your browser. IP addresses and local names such as `localhost` or `nas.local` always work. Add the public name of your proxy to `admin_hosts`. The check does not replace a login: another program which can open the address can send any name.
- **The trusted address believes the header.** Whoever can open it directly can claim to be any user. Allow only your proxy.
- **`kapi` does not do TLS.** Use a reverse proxy, a VPN such as Tailscale, or an Ingress when the traffic leaves your network.

The AI server itself should not be reachable for your users, because users could then go around `kapi`.

## What kapi stores

- **Never:** prompts, answers and the API keys of your users in plain text. They also do not appear in the log.
- **Request history:** time, user, client, model, status, duration and token counts. By default, it is only in memory. With `storage.path`, it is in a SQLite file, for 30 days by default.
- **State file:** what admins changed in the UI, and hashes of the API keys of users. When you add an upstream with an API key in the UI, the file contains this key in plain text, because `kapi` must send it. Only the user who runs `kapi` can read the file. Protect your backups of it too.

API keys in your own config are in plain text. Put them into a separate file or into environment variables, see [CONFIGURE.md](CONFIGURE.md#secrets).

## Connections to the outside

`kapi` connects only to the upstreams which you add. It sends no telemetry and does not look for updates.

Providers such as OpenRouter are on the internet, so the prompts leave your network. `kapi` sends a request there only when it names a model of this provider. It does not add the name, the address or the API key of the user. What the client itself writes into a request, such as the field `user`, goes to the provider.

The admin UI never shows the API key of an upstream again. When you change the address of an upstream, enter the key again, because `kapi` never sends a saved key to a new address.

## What users see

Members see only the models which they can use, and the upstreams and pools of these models. A request for another model gets the same answer as a request for a model which does not exist.

Users do not get answers about your account at a provider, such as an organization name, the remaining quota or a wrong key. They get a short message of `kapi`, and you see the reason in the activity. Other errors of an upstream go to the user without changes.

In the portal, the names of other users are hidden. Users see that somebody has a higher access level, and how much everyone uses together, but not who. Admins see the names in their own portal too.

The memory bar in the portal names only the models which the user can use. All other memory is shown as "Other".

## Limits of this model

- Users are trusted to a degree. `kapi` divides the models fairly between people who know each other. It is not made for a public service.
- An admin of the AI server can see the prompts there. `kapi` cannot change that.
- Budgets are checked when a request starts. A running request can go over a budget.
