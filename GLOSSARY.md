# kapi

A doorway and access control proxy for sharing a personal or homelab AI server with a small group of people.

## Language

These words are the only ones for these things, in the UI, the API, the config, the metrics, the docs and the code.

**User**:
A person who sends requests through `kapi`, with the role `admin` or `member`. Access rules, **Budgets** and usage belong to the **User**, not to a tool. A **User** can have a sign-in `identity`. **Users** are in the config files, or in `state.yaml` under `runtime_users` when an admin added them in the UI or `trusted_header` added them automatically.
_Avoid_: owner, guest, customer, person

**Client**:
One tool or device of a **User**, with its own API key. **Clients** in the config files may specify `model_kinds` to filter `GET /v1/models` without affecting inference routes. **Clients** which an admin created in the UI, or a **User** in the **Member Portal**, are in `state.yaml` under `runtime_clients`. The API key is only the secret of a **Client**. In the **Member Portal**, a **User** creates API keys, because each one is a **Client** of its own. Requests with a sign-in identity count for the derived **Client** `<user>_trusted`, the only kind without a key.
_Avoid_: virtual key, token, account

**Upstream**:
One AI server or the API of a **Provider** behind `kapi`, with one address, on the same machine or anywhere else. Its ID is part of the names of its **Models** and never changes. Each **Upstream** belongs to exactly one **Pool**. Some types also report which **Models** are loaded and a memory limit, which then applies to the **Models** of this **Upstream**.
_Avoid_: server, backend, host. "AI server" is fine for the program itself, such as `Ollama`.

**Provider**:
A company which runs **Models** on the internet and bills an account, such as OpenRouter, OpenAI, Anthropic or Google. `kapi` knows the address of a **Provider**, and it always needs an API key.
_Avoid_: paid API, cloud, remote API

**Pool**:
One or more **Upstreams** which share memory and compute. The queue, **Turns**, **Access Levels** and the configured limits for memory and parallel requests belong to the **Pool**, and each limit is optional. An **Upstream** is in the **Pool** with its own ID unless another one is set. Usually a **Pool** is one machine, but it can also be one GPU or a **Provider**.
_Avoid_: group, resource group, cluster, machine

**Model**:
One AI model on one **Upstream**, with the full name `<upstream>/<model>`. The same model on two **Upstreams** is two **Models**. Access, size, context size and statistics belong to the **Model**.
_Avoid_: deployment, engine

**Short name**:
The name of a **Model** without the **Upstream**, such as `qwen3-30b`. It works only for **Upstreams** in `default_upstreams`, and the first one which offers the **Model** is used. A short name is only another way to write a **Model** in a request, no rule or statistic uses it.
_Avoid_: alias

**Request**:
One call of a **Client** for one **Model**. It waits, runs, and then ends. The queue never interrupts a running **Request**.
_Avoid_: job, task

**Turn**:
The time in which a **User**'s **Models** stay in memory while a request of another **User** waits for that memory (`pools.<id>.turn_duration`). A **Turn** never interrupts a running request, and it has no effect while no request waits for memory.
_Avoid_: slot, time slice, quantum

**Blocker**:
A **User** and their **Model** for which a waiting request does not get memory, with the reason: the **Model** is running, was used a moment ago, is kept because of a higher **Access Level**, or the request of that **User** is next. Admins see the **Blockers**. A member sees only the reason.
_Avoid_: Culprit, holder

**Access Level**:
Whose requests go first in a **Pool**: Low, Normal, High, Top, or Exclusive (requests of others do not start). Several **Users** can have the same level, except Exclusive. High, Top, and Exclusive end on their own, unless an admin sets High or Top indefinitely.
_Avoid_: priority, reservation, Auto-Reserve, lock, role

**Pause**:
A stop on one **User**'s inference, either until a set end time or indefinitely, after which the **User** is allowed again.
_Avoid_: block, ban, mute, user access

**Budget**:
An optional rolling active-time allowance (`window` and `max_active_time`) across all **Models**, set under `policy.budgets.<id>` or in the UI. The usage of every **User** is counted. A **Budget** which is enforced for a **User** blocks new requests when it is used up, otherwise the usage can go above 100%. By default it is enforced for `member` **Users**, unless its `enforce` is `false`, and not for `admin` **Users**.
_Avoid_: usage limit, quota, credit, token cap

**Member Portal**:
The self-service UI and API served on `--trusted-proxy-listen` where an authenticated **User** sees only their own running and waiting requests, activity, usage, permitted **Models**, and redacted team totals, may cancel them (`DELETE /api/v1/me/requests/{id}`), may create personal API keys for `--proxy-listen` when `policy.max_user_api_keys` is greater than `0` and the **User** is not paused, and may revoke existing ones at any time.

**Announcement**:
A message which an admin writes for all **Users**, with a title, an optional Markdown text and an optional end. It is on the first page of the **Member Portal** and of the admin UI, the newest first, and in `state.yaml` under `announcements`. A **User** can collapse an **Announcement**, but only an admin can remove it.
_Avoid_: news, banner, notice, message of the day
