# ADR 0018: Pools, upstreams, models and their names

- Status: Accepted
- Date: 2026-12-24
- Amends: [0001](0001-direct-upstream-proxy.md), [0005](0005-pricing-and-power-as-monitoring-templates.md), [0006](0006-config-and-state-separation.md), [0007](0007-trusted-header-listener.md), [0010](0010-embedded-sqlite-event-store.md), [0012](0012-optional-backend-adapters.md), [0013](0013-group-scoped-contention-and-multi-host-routing.md), [0016](0016-fair-turns-instead-of-auto-reserve.md)

## Context

`kapi` started with one AI server. Support for several servers came later, and the old shape is still visible:

- `upstream` is a server, but it also holds default values for the other servers, limits for every **Group**, and settings of `kapi` itself. A **Group** without limits gets the limits of `upstream`.
- A server without a `group` joins the `default` **Group**. A second machine or a provider then shares a queue with the first machine, although they share nothing.
- When two servers have a **Model** with the same name, `kapi` treats them as one **Model** and uses the first healthy server. A prompt can go to another server, and to a paid one, without anyone deciding that.
- Without `groups.<id>.memory`, each server is checked alone. With it, the limit which the server reports is ignored.
- "Group" does not say what is grouped. It also takes the word which a group of **Users** needs later.

`kapi` has very few installations today, so this is the cheapest time to change it.

## Decision

### 1. The concepts

```mermaid
erDiagram
    POOL ||--|{ UPSTREAM : contains
    UPSTREAM ||--o{ MODEL : offers
    USER ||--o{ CLIENT : owns
    CLIENT ||--o{ REQUEST : sends
    MODEL ||--o{ REQUEST : answers
    POOL ||--o{ ACCESS_LEVEL : "applies in"
    USER ||--o{ ACCESS_LEVEL : has
    USER }o--o{ MODEL : "may use"
    USER ||--o{ BUDGET_USAGE : has
    BUDGET ||--o{ BUDGET_USAGE : limits
```

| Relation | Rule |
|---|---|
| **Pool** to **Upstream** | A **Pool** has one or more **Upstreams**. An **Upstream** is in exactly one **Pool**. |
| **Upstream** to **Model** | An **Upstream** offers any number of **Models**. A **Model** is on exactly one **Upstream**. |
| **User** to **Client** | A **User** has any number of **Clients**. A **Client** belongs to exactly one **User**. |
| **Request** | Comes from one **Client** and uses one **Model**. The **Model** decides the **Upstream** and the **Pool**. |
| **Access Level** | One for each **User** in each **Pool**. |
| Access to a **Model** | A default for all members, and exceptions for each **User** and **Model**. |
| **Budget** | Applies to all **Pools**. The usage is counted for each **User**. |
| **Pause** | Belongs to a **User** and applies everywhere. |
| Maintenance | Applies to the whole instance. |

### 2. Pools instead of Groups

A **Pool** is a set of **Upstreams** which share memory and compute. Requests in different **Pools** never wait for each other.

- `groups.<id>` becomes `pools.<id>`, and `upstreams.<id>.group` becomes `upstreams.<id>.pool`.
- `pool` is the ID of the **Upstream** when it is not set. So every **Upstream** has its own **Pool**, and sharing has to be declared. `pools.mac` sets the limits of the **Upstream** `mac` without another key.
- Limits are set only on the **Pool**. `memory` and `max_concurrent_requests` are optional, and a missing limit is not checked. `queue_timeout` (`4m`) and `turn_duration` (`30s`) keep their defaults. No value comes from an **Upstream** or from another **Pool**.
- A `pool` which is the ID of another **Upstream** or a new name, but is not declared in `pools`, and a declared **Pool** without an **Upstream**, stop the startup. This finds typing errors.

A **Pool** is not a machine. A machine with two GPUs can have two **Pools**, and a provider is a **Pool** without limits.

### 3. Every known memory limit applies

- `pools.<id>.memory` limits all **Models** of the **Pool** together.
- The limit which an **Upstream** reports applies to the **Models** of this **Upstream**.

The second limit is used without any config. Both are checked when both are known, each with the rules of [ADR 0016](0016-fair-turns-instead-of-auto-reserve.md): the **Models** in use fill at most 90% of the limit, a **Model** which is alone always starts, and an unknown size is not checked. "Alone" means alone in the **Pool** for the first limit, and alone on the **Upstream** for the second one.

For example, `pools.mac.memory` is 96 GiB, `oMLX` reports 60 GiB, and a 40 GiB **Model** is in use there. A 30 GiB **Model** on `oMLX` waits, because 70 GiB do not fit into 60 GiB. The same **Model** on an image upstream in this **Pool** starts, because 70 GiB fit into 96 GiB.

With `queue_timeout: 0s`, `kapi` still leaves memory to the **Upstream**, as before.

### 4. One map of Upstreams

The singular `upstream` is removed. Every upstream is an entry in `upstreams`, and no entry is special. `max_body_bytes` and `strip_model_prefixes` move to the top level, because they apply before an upstream is chosen. The timeouts, `retry_on_status` and `inject_stream_usage` stay on each **Upstream**, with the built-in defaults. `policy.activity_buffer_size` moves to `storage.activity_buffer_size`, because it is a setting of the history.

### 5. The name of a Model contains its Upstream

The full name is `<upstream>/<model>`, for example `mac/qwen3-30b`. The same **Model** on two upstreams is two **Models**, each with its own size, context size, access and statistics.

`default_upstreams` is an ordered list of **Upstreams** for names without an upstream. It is optional. Without it, only full names work, also with one upstream. The examples set it, and the UI preselects it for the first upstream.

```yaml
default_upstreams: [mac, mac_images]
```

`kapi` looks up a name in this order:

1. When the name begins with the ID of an **Upstream** and a slash, it is a full name. Only this **Upstream** is used, and the lookup ends here.
2. Otherwise it is a short name. The first **Upstream** in `default_upstreams` which offers it is used, also when it is not healthy.
3. When a short name is not found, the first matching prefix from `strip_model_prefixes` is removed once, and the lookup runs again.

On an `Ollama` upstream, a name without a tag also matches `<name>:latest`.

A full name never leads to another upstream. Without this rule, `mac/qwen` could go to a provider which offers its own model `mac/qwen`, just because `mac` is off. The price: when `openai` is the ID of an **Upstream**, a model `openai/gpt-oss-20b` on another upstream needs its full name, such as `mac/openai/gpt-oss-20b`.

When the name is not found, `kapi` asks the upstreams for their models again, at most once every 10 seconds, and repeats the lookup. It leaves out the upstreams which did not answer the last time, because a request must not wait for an upstream which is off. Then the answer is `404`. When an upstream which could have the **Model** did not answer since the start, it is `502`, so that tools try again. For a full name this is its own upstream, and for a short name any upstream in `default_upstreams`. `kapi` never switches to another **Upstream** because one is busy or off.

There is one accepted gap. `kapi` does not know the **Models** of an upstream which is off since the start. Until it is back, a short name can lead to the same **Model** on the next **Upstream** of the list. For this reason, only upstreams which are fine as a replacement belong in `default_upstreams`.

The lookup comes first, and it gives the **Upstream** and the name of the **Model** on this upstream. Access, **Budgets**, the queue, `count_tokens`, statistics and metrics use only the full name which it found. They never see the name in the request. The upstream always gets its own name for the **Model**, so `kapi` replaces the name in the request body when they differ. The response is not changed.

`/v1/models` lists each **Model** once: with the short name when this name leads to it, otherwise with the full name. This is decided before the access rules and filters are applied. When a member can use a **Model** only on the second upstream, they see its full name, because the short name leads to the first one. `/v1/models/{id}` and `/v1/kapi/status` use the same names, and the Connect page too. For this, both APIs return the full name as `id`, and `short_name` when there is one.

The UI, the APIs, `models.<id>` in the config, `state.yaml`, the history and the metrics use the full name. A key in `models` which does not begin with the ID of an **Upstream** stops the startup. `models.<id>.upstream` is removed.

An **Upstream** ID is now part of what **Users** type. It should name the place or the purpose (`mac`, `mac_images`), not the software. The ID is permanent. Another ID means another **Upstream**: access rules, **Access Levels** and history stay with the old one, and tools with full names need the new one. For another label, change `name`.

### 6. The list of Models refreshes itself

`kapi` asks every upstream for its **Models** once a minute, and every 5 seconds until all have answered once. This is the same for all upstreams. A new **Model** works at once, because an unknown name asks again (section 5). The button "Refresh models", its API endpoint, the `kapi ctl` command and the MCP tool are removed.

When an upstream does not answer, its last known **Models** and their data stay in the list. They are never filled from another upstream.

### 7. The sign-in identity belongs to the User

`clients.<id>.identity` becomes `users.<id>.identity`. The header names a person, not a tool. Requests with this identity count for the **Client** `<id>_trusted`, as they already do for **Users** who are added automatically. A **Client** in the config or from the portal is now always one tool with one API key. Only the derived one has no key.

A config without `clients` is valid when people can sign in with an identity. A **Client** in the config cannot have the ID of a derived one.

### 8. Saved data

- `state.yaml` gets a `version`. A file without the expected version stops the startup. `kapi` does not convert it. The message lists the keys to remove, which contain names of **Groups** or **Models**: `group_capacity_overrides`, `access_levels`, `model_member_enabled`, `model_member_changed_at` and `user_model_access`. Everything else can stay, above all the API keys from the portal and the **Users** who were added automatically. A missing or empty file is a new start.
- The request history is converted once: `model` becomes the full name, from the `upstream` column. Rows without a known model stay as they are. The old singular `upstream` is saved as `default`. When no **Upstream** has this ID now, these rows get the first one in `default_upstreams`.

### 9. APIs and metrics

- Both APIs, `/v1/kapi/status` and the UI always use lists of **Pools** and **Upstreams**, also when there is only one. The fields which show a single one or merge several are removed: `upstream`, `concurrency` and `access_level` of the status, the `access` and `available_at` of a **User** without a **Pool**, `upstream` of the config summary, and `upstreams` of a **Model**.
- `kapi_group_*` metrics become `kapi_pool_*`, with the label `pool`. The `model` label contains the full name.
- `kapi_max_concurrent_requests` and `kapi_user_access_state` are removed, because one value cannot describe several **Pools**. For the same reason, `kapi_user_available_at_timestamp_seconds` becomes `kapi_pool_user_available_at_timestamp_seconds`.
- Setting an **Access Level** always needs the `pool`, also when there is only one. Otherwise, a script stops working on the day when a second **Pool** is added.

### 10. How the model stays consistent

- `GLOSSARY.md` defines the words, and this ADR defines the relations.
- A JSON Schema of the config is generated from the Go structs and checked in. CI fails when it is out of date. Editors can use it to complete and check a config.
- The HTTP APIs stay spec-first ([ADR 0008](0008-spec-first-control-api.md)).
- `examples/` has a config for each typical setup: one upstream, two upstreams on one machine, two machines with the same **Model**, two GPUs, and a provider. The tests load them and check the **Pools** and names.
- The table in section 1 is the checklist for a review of the config, saved data, APIs, metrics, UI, docs and demo. No place can assume one **Upstream** or one **Pool**.

## Alternatives

- **Merge equal names into one Model** (as before). `kapi` cannot know whether two upstreams mean the same thing by a name, and the numbers for size and context differ.
- **Reject a short name when two upstreams have it.** Downloading a **Model** on a second machine would break the tools of everyone who uses the first one.
- **Mark upstreams as local or remote.** The border is not clear. A local `Ollama` can offer **Models** which run in a cloud, and a rented GPU is neither.
- **One shared Pool by default.** This is right for two upstreams on one machine, but wrong for every other setup with several upstreams.
- **A schema language such as CUE** for config, API and state. It is a second source of truth, and it cannot describe the rules of the queue.

## Consequences

- Old configs do not start. The error names the new key.
- With one upstream, the config is two lines longer than before: the ID of the upstream and `default_upstreams`.
- Two upstreams on one machine need a declared **Pool**. Without it, each one loads **Models** as if it were alone.
- With one upstream, `kapi` no longer forwards a name which the upstream does not list.
- Tools with short names keep working when the upstream is in `default_upstreams`.
- No other upstream takes over when one is off, except for the gap in section 5. A later feature can give a name to a list of **Models**, which also helps to replace a **Model** or to use the free machine.
- Groups of **Users**, limits for one **Pool** in a **Budget**, and maintenance for one **Pool** can be added without breaking a config.

## Addendum (2026-12-25, ADR 0019)

Since [ADR 0019](0019-settings-owners-and-member-view.md), the lookup of a name also checks whether the **User** may use the **Model**. For a member, a **Model** which they may not use gives the same `404` as an unknown name. The meaning of a name does not depend on the **User**.
