# ADR 0019: Owners of settings, roles of MCP clients and what members see

- Status: Accepted
- Date: 2026-12-25
- Amends: [0002](0002-split-proxy-and-admin-listeners.md), [0006](0006-config-and-state-separation.md), [0012](0012-optional-backend-adapters.md), [0018](0018-pools-upstreams-models-and-names.md)

## Context

Most settings of `kapi` were only in config files. Adding a **User** or an **Upstream** needed a file edit and a restart. The admin UI, the Control API and MCP can do this too, while installations which keep everything in files, for example in git, must keep working. For this, it must be clear for every setting where it lives.

Providers such as OpenRouter are also possible as **Upstreams** now. This makes two older decisions a problem:

- `kapi` listened for the admin UI on all network interfaces by default, and the admin UI has no login.
- Members saw the names of **Models** and **Upstreams** which they could not use, in the portal and in error messages.

## Decision

### 1. Every object has one owner

An object, such as a **User**, a **Client**, a **Pool** or an **Upstream**, belongs either to the config files or to `kapi`, never to both. Values are not merged field by field.

- **Config files:** The UI, the API and MCP show the object, but cannot change it.
- **`kapi`:** Admins create and change the object while `kapi` runs. It is in `state.yaml`.

When both have an object with the same ID, the config file wins and `kapi` logs a warning. The object in `state.yaml` stays there without an effect. It is used again when it is removed from the config file.

Two **Users** with the same ID are the same person only when both have the same `identity`. Otherwise the clients of the one in `state.yaml` stop working, because they would get the role of the other one. `kapi` also does not give the ID of a removed **User** to a new one, because the history belongs to the ID. An admin who writes this ID wants the old **User** back.

Day-to-day switches are not part of an object. A **Pause**, an **Access Level**, maintenance and the access to **Models** can always be changed while `kapi` runs, and they are in `state.yaml` for both kinds of objects.

These settings stay in the config files only, because `kapi` needs them at the start or because they protect the admin API itself: the listeners, `admin_hosts`, the header for sign-in, `storage`, `state_file` and `mcp.role`. The UI shows them read-only.

These objects can belong to `kapi`:

- **Users**, and **Clients** for every **User**, also for one from the config files. `kapi` generates the API keys, shows them once and saves only a hash.
- **Upstreams**, see [ADR 0020](0020-providers-as-upstreams.md) for their API keys. `default_upstreams` belongs to the config files when it is set there, otherwise to `kapi`.
- **Pools**. They are not created or deleted. An **Upstream** has its own **Pool** or uses the one of another **Upstream**, and what is saved for a **Pool** without an **Upstream** is removed. When an **Upstream** is removed whose **Pool** is used by others, the **Pool** stays. The same **Upstream** can come back to it later. When an **Upstream** moves to another **Pool**, its running requests count there from then on.
- **Budgets** and the details of **Models**.

The limits of a **Pool** in the config files can also be changed while `kapi` runs. This is older than this rule and still overrides the file.

Removing an object also removes what is saved about it, and cancels its requests. The history stays. A change is checked with the same rules as a config file, and applies completely or not at all.

Settings which nearly nobody changes have no field in the UI and the API: the timeouts of an **Upstream**, `retry_on_status`, `inject_stream_usage`, `policy.max_user_api_keys`, `policy.default_member_access` and the links in `ui`. They need a config file.

`kapi` starts without any config, because the first **Upstream** and the first **User** can be added in the UI.

### 2. The default is not a decision

`policy.default_member_access` applies to every **Model** for which no admin has decided anything, also after the default changes. `state.yaml` contains only decisions of admins. Before, `kapi` saved the default for each **Model** when it saw the **Model** for the first time, so a file which looked like a decision was only an old default.

### 3. MCP clients have a role

`mcp.role` replaces `mcp.mode`. The roles are a ladder, and each one includes the ones before it:

| Role | Can do |
|---|---|
| none | MCP is off |
| `viewer` | See the status, the activity, the usage and the config |
| `operator` | Also the day-to-day switches, such as a **Pause**, an **Access Level**, the access to **Models** or the limits of a **Pool** |
| `admin` | Also create, change and remove objects, such as a **User** or an **Upstream** |

No tool accepts the API key of an **Upstream**. An agent can add a provider, and a person then enters the key in the UI. A new key of a **User** is in the answer of the tool, because it is worth nothing without it. A list of single permissions was rejected, because nobody needs a combination which the ladder does not have.

The role limits the tools of an agent. It does not protect the Control API on the same address.

### 4. The admin address is local and knows its names

`admin_listen` is `127.0.0.1:9090` by default.

The admin address also refuses host names which it does not know, with a `403`. A website can point its own domain at a private address (DNS rebinding). The browser of the admin then sends requests of this website to `kapi`, and the check for requests from other origins does not notice, because the origin is the same. These names are accepted:

- IP addresses, and names without a dot.
- Names which nobody can register on the internet: `.localhost`, `.local`, `.internal`, `.home.arpa`, `.lan` and `.svc`.
- The names in `admin_hosts`.

A check only for connections to a loopback address needs no setting, but it misses Docker, where the connection arrives on another address. It also refuses a reverse proxy on the same machine without a way to allow it.

### 5. Members see only what they can use

For a member, a **Model** which they may not use does not exist, and the same is true for an **Upstream** or a **Pool** without a **Model** which they can use. This applies to the portal, the model list and every error.

- The access is checked when the name in a request is looked up, before all other checks. The answer is the same `404` (`model_not_found`) as for a name which does not exist, also during maintenance, a **Pause** or exclusive access.
- When an **Upstream** has not answered since the start, a member gets the `502` only for a **Model** which they may use, and otherwise the `404`.
- `kapi` records these requests in the activity, with the name exactly as the client sent it and without an **Upstream**. Members see their own requests. Only admins see whether the **Model** exists. The metrics count the requests with an empty `model` label, because clients can send any name.
- A short name means the same **Model** for everyone. When it leads to a **Model** which the member may not use, the answer is a `404`, although another **Upstream** can have a **Model** with this name.
- Admins see everything, and which **Models** are turned off for members.

`TestMemberSeesOnlyWhatTheyCanUse` calls every address in the spec of the portal, so a new one is checked automatically.

Two things are not hidden. A member keeps their own history, also for a **Model** which they could use before. What clients see of the headers and errors of an **Upstream** is in [ADR 0020](0020-providers-as-upstreams.md).

And everyone sees every **Announcement**. An admin writes its text, so it can contain the name of a **Model** which some **Users** may not use. `kapi` does not search the text for names, but the form in the UI tells the admin who sees it.

## Consequences

- `mcp.mode` stops the start with a message which names `mcp.role`.
- `kapi` in a container needs `admin_listen: ":9090"`, which the Helm chart sets. Without it, the admin UI is reachable only inside the container.
- A reverse proxy in front of the admin address needs its public name in `admin_hosts`. The Helm chart adds the names of its own Ingress and HTTPRoute.
- A member gets `404` instead of `403` for a **Model** which is turned off. The code `model_disabled` remains only in old records.
- Members cannot see in the portal which **Models** they could ask for.
- **Models** which an older version saved in `state.yaml` keep their value as a decision.
