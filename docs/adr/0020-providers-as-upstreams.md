# ADR 0020: Providers as upstreams

- Status: Accepted
- Date: 2026-12-25
- Amends: [0001](0001-direct-upstream-proxy.md), [0018](0018-pools-upstreams-models-and-names.md), [0019](0019-settings-owners-and-member-view.md)

## Context

An **Upstream** can also be the API of a **Provider**, such as OpenRouter, OpenAI, Anthropic or Google. The rules of `kapi` come from AI servers at home, and some of them do not fit:

- `kapi` added `/v1` to every address. The API of OpenRouter is below `/api/v1`, and the one of Google below `/v1beta/openai`.
- Requests went to the **Upstream** with nearly all headers of the client. They can contain the identity of the **User** and addresses in the local network.
- Headers and errors of the **Upstream** went to the client. They can contain the name of the organization, the remaining quota, or a part of the API key.
- When the API key of `kapi` is wrong, the client got a `401`, so the **User** looked for the problem in their own key.
- OpenRouter offers hundreds of **Models**. Nobody wants all of them in `kapi`.

## Decision

### 1. Four types with a known address

`type` can also be `openrouter`, `openai`, `anthropic` or `google`. The address is known, so `url` is optional for them in a config file, and the UI and the API do not accept one. They need an `api_key`. `kapi` uses the OpenAI-compatible API of each provider and does not translate between APIs. An endpoint which the provider does not have does not work, for example `/v1/responses` at Anthropic. Anthropic gets the key as `X-Api-Key` on its own endpoints, and as a `Bearer` token on `/v1/chat/completions`.

A provider gets no special treatment in the queue. Like every other **Upstream**, it has its own **Pool**, which has no limits unless an admin sets them.

### 2. An address with a path is complete

`http://mac:8000` still means `http://mac:8000/v1`. An address with a path is used as it is written. An address which has another path and relied on the added `/v1` must now include it.

`kapi` does not follow redirects of an **Upstream**, because a redirect can send the request and the API key to another host.

### 3. An upstream can offer only some of its models

`models` is a list of names. `*` matches any text, so `anthropic/*` also covers the **Models** which appear later. An empty list means all. A **Model** which does not match does not exist in `kapi`, for admins too.

A request can name more **Models** than the one in `model`. OpenRouter runs a **Model** from `models` when the first one fails, and Anthropic does the same with `fallbacks`. Tools and plugins which run at the provider can have a **Model** of their own. `kapi` checks each of these names like the main one, and answers `404` when the user cannot use it. The activity shows the main **Model**. The tools `openrouter:fusion`, `openrouter:advisor` and `openrouter:image_generation` can run any **Model** when their parameters name none, so `kapi` answers `400` then, for admins too. For other cases in which the request names no **Model**, for example `"fallbacks": "default"`, `kapi` does not know which one the provider takes. Only the settings of the API key at the provider can limit that.

`default_member_access` of an **Upstream** decides about its **Models** as long as no admin decided anything, and goes before `policy.default_member_access`. So an AI server at home can be open to everyone while the provider is not.

### 4. Only known headers pass

- Every **Upstream** gets only the headers which the supported APIs need, such as `Content-Type` and `Anthropic-Beta`. This does not depend on the type, because a provider without a type of its own, such as Groq, is added as `generic`.
- Clients get only a fixed list of headers from every **Upstream**, such as `Content-Type`, `Retry-After` and `X-Request-Id`.

Both lists are in `internal/proxy/headers.go`. A list of forbidden headers was rejected, because a provider or a tool can add a new one at any time.

### 5. Errors about the account are for the admin

| The upstream answers | The client gets |
|---|---|
| `401`, `402`, a redirect, a `400` or `404` about the key or the credit, or a `429` because the credit is used up | `502` (`upstream_account_error`) |
| `403` | `502` (`upstream_refused`) |
| `429`, or a `402` with `Retry-After` | `429` (`upstream_rate_limit`), with `Retry-After` when the upstream sent it, and `X-Should-Retry: false` when the upstream sent that |

The message is always a text of `kapi`, because the text of the **Upstream** can repeat a part of the API key. An admin sees the reason in the activity, and members do not. All other errors are about the request, so the client gets them unchanged, only without the ID of the account (`user_id`).

The same is true for an error inside a stream which started with `200`, because `kapi` does not hold back or change streams. OpenAI reports missing credit this way on `/v1/responses`, so there a member sees the text of OpenAI.

### 6. The API key stays where it is

- No API returns the key of an **Upstream**, only whether there is one. No MCP tool accepts one, because the key would then be in the history of the agent.
- The key belongs to one address. When an admin changes the address without a new key, `kapi` removes the saved one. Otherwise, everyone who can open the admin UI could send the key to their own machine.
- `state.yaml` contains the key in plain text, readable only for the user who runs `kapi`. `kapi` must send the key, so a hash is not possible, and encryption would only move the problem to another key next to it.

### 7. An upstream is tested before it is added

`POST /upstreams/test` asks for the **Models** without saving anything, and says in plain words what is wrong. It also recognizes the type of an AI server at home. The UI does this before it shows the other settings. The API can still add an **Upstream** which does not answer, because an AI server at home can be off.

Whoever adds an **Upstream** through the API must set `default_member_access`. There is no default, and the UI preselects only admins.

## Alternatives

- **Costs and spending limits.** Prices change and differ between providers. A **Budget** counts time, which says little about costs. Providers have spending limits for each API key, and these also work when `kapi` has an error. This can come later as its own decision.
- **Falling back to a provider** when an AI server at home is busy. Rejected in ADR 0018, because a prompt must not leave the network without a decision.

## Consequences

- An **Upstream** with a path in its address which is not the complete one needs a change in the config.
- An **Upstream** does not get unusual headers of a tool anymore, and a tool does not get the ones of an **Upstream**. When one is needed, it must be added to the list.
- The model lists of providers are read every 15 minutes instead of every minute. A provider which did not answer is asked again every minute, so that it is back soon.
