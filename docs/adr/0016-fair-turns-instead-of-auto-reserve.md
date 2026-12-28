# ADR 0016: Fair turns instead of Auto-Reserve

- Status: Accepted
- Date: 2026-12-22
- Supersedes: [0004](0004-client-scoped-auto-reserve-and-drain-retry.md), [0014](0014-auto-reserve-is-the-only-exclusive-hold.md), [0015](0015-per-client-auto-reserve-switch.md)
- Amends: [0003](0003-exclusive-reservations-and-policy-precedence.md), [0006](0006-config-and-state-separation.md), [0011](0011-rolling-active-time-budgets.md), [0012](0012-optional-backend-adapters.md), [0013](0013-group-scoped-contention-and-multi-host-routing.md)

## Context

People who share an inference server compete for two different things.

- **Compute can be shared.** Several requests to the same **Model** run together. Each one gets slower, and none of them fails.
- **Memory cannot be shared in the same way.** When two **Models** do not fit into memory together, the **Upstream** cannot run both. `oMLX` never unloads a **Model** which is answering a request. Instead, `oMLX` rejects the request for the other **Model** with `507`.

**Auto-Reserve** treated both cases the same way. The first **User** got the whole **Group**, and everyone else got a `503` until the cooldown was over. **Auto-Reserve** had several problems:

- It rejected requests which would have caused no conflict, such as requests to the same **Model**.
- It kept the **Group** closed during the cooldown, even when the server was idle.
- It gave the server to the **User** who came first, not to the one whose work was urgent.
- The retry after a `507` worked only for the holder of **Auto-Reserve**, and only while another **User** had an active request.

The queue from [ADR 0013](0013-group-scoped-contention-and-multi-host-routing.md) did not help here. That queue was used only when the concurrency cap was reached, and it ignored memory.

The goals of the new design, in this order:

1. Requests wait instead of failing.
2. Users can use many different **Models**.
3. Fairness matters only while **Users** compete. A **User** who is alone can use everything.
4. An admin can give one **User** better access for a while, including themselves.

## Decision

**Auto-Reserve** is removed. Each **Group** gets one queue which takes both memory and the concurrency cap into account.

### 1. A request starts when its Model fits

A **Model** is *in use* while it has an active request, and for 10 seconds after its last request ends, because agents make short pauses between requests. For other requests of the same **User** the pause counts for 2 seconds, so that two agents of one **User** do not replace each other's **Model** after every request.

`kapi` adds up the memory sizes of the **Models** in use and of the requested **Model**. The request can start when the sum is at most 90% of the memory limit. The other 10% is left for the context of the requests.

- The size of a **Model** is `models.<id>.memory`, otherwise the size which the **Upstream** reports. For `oMLX` this is its own estimate, because `oMLX` decides with the same number.
- The memory limit is `groups.<id>.memory`, otherwise the limit which the **Upstream** reports.
- When no other **Model** is in use, the request always starts. A **Model** whose estimated size is above the limit can still run alone this way.
- When a size or the limit is unknown, the request starts, and the **Upstream** decides. An unknown size of another **Model** counts as zero.
- The queue keeps the last known sizes and limits when a telemetry poll fails, because an **Upstream** can miss a poll while it is busy.
- Without `groups.<id>.memory`, only **Models** on the same **Upstream** are added up, against the limit of that **Upstream**.

### 2. Users take turns when Models do not fit together

When the requested **Model** does not fit, the request waits in the queue. **Users** then take turns:

- A turn belongs to a **User**, not to a **Model**. With three **Users** on one **Model** and one **User** on another, each of the four gets a turn.
- A turn is 30 seconds long (`groups.<id>.turn_duration`). The 30 seconds are counted from the start of the turn, not from the moment when somebody starts to wait.
- The length of a turn matters only while a request waits for memory. Without such a request, a **User** can go on for as long as they want, and nothing happens after 30 seconds.
- Between **Users** with the same **Access Level**, the next turn goes to the active **User** whose last turn was the longest ago. A **User** without a previous turn comes first, and between two of them the older request decides. A **User** whose **Models** can stay beside the waiting request does not get a turn before it, because there is no conflict between them.
- A turn also ends when its **User** is no longer active.
- A **User** who waits only for a free slot keeps their place in this order, but their turn does not start before their request does. A **User** who already uses their whole share of the slots does not get the next turn.
- Requests of other **Users** can run during a turn when their **Models** fit. This does not count as their own turn.

The end of a turn never interrupts a request. When the next turn needs a different **Model**, active requests finish normally. New requests which would keep that **Model** out of memory wait in the queue. When enough memory is free, the waiting request starts.

When the next turn needs a **Model** which is already in use, nothing has to be unloaded, and the running requests continue.

### 3. Active Users share the concurrency cap

A **User** is *active* while they have a running or a waiting request, and for 10 seconds after their last request ends. Each active **User** can run up to `max_concurrent_requests` divided by the number of active **Users** with the same or a higher **Access Level**, rounded up. A **User** who is alone can use the whole cap.

A free slot goes to the active **User** with the highest **Access Level**, then to the one with the fewest running requests, then to the one whose last request started the longest ago.

`/v1/embeddings` requests do not count for the cap or for the number of active **Users**, but their **Models** need memory like all others.

### 4. A memory error puts the request back into the queue

When the **Upstream** has no memory left for a request, the request goes back into the queue with its original position and deadline. It then starts only when no **Model** is in use in the **Group**, and no other request starts beside it. The rejected attempt does not count for the **Budget**. The request goes before the other requests of the same **Access Level**, so the **User** does not lose their turn. If the **Upstream** rejects it again, the client gets the error. The same rule applies to every **User**, also when their own requests compete with each other.

Two kinds of answers mean that there is no memory left:

- A status from `retry_on_status`, by default `507`. `oMLX` sends it when the **Model** does not fit.
- An error with the code `prefill_memory_exceeded`, `prefill_memory_aborted` or `decode_memory_exceeded`. `oMLX` sends these with a `400` or `503` when the **Model** fits, but the conversation does not. The status alone is not enough, because a `400` can also mean that the request is wrong. Clients do not try again after a `400`.

The other known **Upstreams** have no such rule. They wait or make room themselves, or their error has no code which says that the memory is full. An error inside an answer which has started goes to the client.

`kapi` waits 3 seconds before the second attempt. `oMLX` unloads the other **Model** only after it has saved the cache of the last request.

### 5. Waiting has a limit

`queue_timeout` is now `4m` by default, and it no longer needs a concurrency cap. A value of `0` turns the queue off. Only the concurrency cap applies then, and the **Upstream** decides about memory.

After this time the client gets a `503` (`pool_busy`) with a `Retry-After` header and the reason. A retry does not lose the **User**'s place in the order of turns. The limits of 32 waiting requests per **Group** and `64 MiB` of queued request bodies stay.

The policy checks run in this order: maintenance, Exclusive of another **User**, **Pause**, **Model** member access, **Budgets**. They run again whenever a waiting request could start, so a **User** who is paused in the meantime gets the denial at that moment.

When a client disconnects, its request leaves the queue. If no other request waits for memory, the running **Models** continue.

### 6. Access levels decide who goes first

An admin sets an **Access Level** for a **User** in a **Group**. Any number of **Users** can have the same level, except Exclusive, which only one **User** per **Group** can have.

| Level | Effect | Ends |
|---|---|---|
| Low | Requests of everyone else go first | when an admin changes it |
| Normal | The default for everyone, also for an `admin` | |
| High | Goes before Normal and Low | after the duration, or 15 minutes after the last request. With `indefinite`, when an admin changes it |
| Top | Goes before High, Normal, and Low | like High |
| Exclusive | Requests of other **Users** do not start | after the duration, or 15 minutes after the last request |

- **A higher level goes first**, for the next turn and for a free slot. It does not wait for the end of the turn of a lower level. **Users** with the same level take turns.
- **High and Top keep their Models.** Requests of lower levels cannot replace the **Models** which such a **User** has used, also during a longer pause. This ends with the level, or 15 minutes after the last request for the **Model**. When not all of these **Models** fit into memory together, the ones used last stay.
- **Nobody waits forever.** A **User** whose request has waited for half of `queue_timeout` gets the next turn, whatever their level is. The time starts again when the **User** gets a turn, so a **User** with many waiting requests gets one turn after another. Such a turn holds against higher levels too, for `turn_duration`. Slots follow the same rule.
- **Exclusive:** Requests of other **Users** wait when Exclusive ends within `queue_timeout`. Otherwise they get a `503` with the latest possible end time and `x-should-retry: false`. When an admin gives Exclusive to another **User**, the first one goes back to Normal, and all other levels stay as they are.

The duration is 2 hours by default, so that a forgotten level does not hold others back for weeks. An admin can set High and Top indefinitely, for a **User** who should always go first. Exclusive always has an end, because nobody else can use the **Group** during that time.

Active requests of others always finish. A separate action (`DELETE /api/v1/requests`) cancels them. It does not touch waiting requests. Except during maintenance, it keeps the requests of **Users** with High and Top, or only those of the **User** with Exclusive if there is one.

Pausing a **User** ends High, Top, and Exclusive. This also applies to a level without an end. The levels and their end times are stored in `state.yaml`, so they survive a restart of `kapi`. The 15 minutes start again after a restart.

### 7. Users see why they wait

The **Member Portal** shows a **User** their own waiting requests, how long they have waited, and the reason. The **User** can cancel them. Other **Users** stay anonymous.

### 8. Counting tokens is not part of the queue

A client can send many `/v1/messages/count_tokens` requests at once, and it can estimate the number when they fail. They pass the policy checks, but they do not take a slot, do not start or use **Turns**, and do not count as activity of the **User**. They also use no **Budget** time and are not recorded.

The **Upstream** would load a **Model** to count tokens, and this could take the memory which other **Users** need. When the **Upstream** reports that the **Model** is not loaded, the client therefore gets a `503` with `x-should-retry: false`. Without this information the request goes to the **Upstream**.

## Consequences

- Requests which failed before now wait. A **User** who is in the middle of a long session waits sometimes too, because others get their turn.
- Changing the **Model** takes time. While **Users** always want **Models** which do not fit together, a part of every turn is lost to loading. A longer `turn_duration` loses less time and makes the others wait longer.
- The longest wait grows with the number of **Users** who compete. With many of them, some requests can reach `queue_timeout`. A short `queue_timeout` makes this much more likely, and it also shortens the time in which a higher level goes first.
- A **User** with High or Top who pauses keeps memory which nobody uses, for up to 15 minutes. **Users** with a lower level get past it only after half of `queue_timeout`.
- Active requests are never interrupted, so one very long answer can delay everyone who waits for memory.
- Memory sizes are estimates. The memory for a long conversation is not known before the request, so `oMLX` can still reject it, which is why decision 4 is needed.
- Backend telemetry now affects when a request starts, which [ADR 0012](0012-optional-backend-adapters.md) excluded before. The telemetry stays read-only.
- Only `oMLX` reports a memory limit. With other **Upstreams**, no request waits for memory until `groups.<id>.memory` is set and the sizes are known.
- In `PUT /api/v1/groups/{group}/capacity`, `queue_timeout: 0s` turns the queue off, and leaving it out keeps the current value.
- A config file which still sets an **Auto-Reserve** key or `policy.drain_retry_timeout` fails to load, like any unknown key. The same keys in `state.yaml` are ignored.
- The `kapi_reservation_*` and `kapi_group_reservation_*` metrics are replaced by `kapi_group_access_level` and `kapi_group_access_level_end_timestamp_seconds`. The first one is the highest level in the **Group**. The access state gauges use new values for Low, High, Top, Exclusive, and requests denied by Exclusive.
- `DELETE /api/v1/auto-reserve` and the other **Auto-Reserve** endpoints, commands, and MCP tools are removed. `PUT /api/v1/users/{user}/access-level`, `kapi ctl user access`, and the `set_access_level` tool control the **Access Level**.

## Not part of this decision

- Unloading idle **Models** through the API of the **Upstream**.
- Several **Upstreams** which share the memory of one host. An idle **Model** of one **Upstream** still takes memory which another **Upstream** needs.
- Sending a signal to streaming clients while they wait. `kapi` would have to answer with `200` before it knows whether the request can run.
- Choosing between several **Groups** for the same **Model**. The existing routing stays.

## Addendum (2026-12-24, ADR 0018)

[ADR 0018](0018-pools-upstreams-models-and-names.md) replaces the **Group** with the **Pool**, so `groups.<id>` in this document is now `pools.<id>`. Both memory limits apply when both are known: `pools.<id>.memory` to all **Models** of the **Pool**, and the reported one to the **Models** of the **Upstream**. `kapi_user_access_state` is removed, `kapi_pool_user_access_state` has the values for each **Pool**.

## Addendum (2026-12-27): what a waiting request waits for

"Waiting for memory" alone did not explain a wait, above all when an idle **Model** stays in memory because its **User** has a higher **Access Level**. The scheduler now also records the **Blockers** of each request which waits for memory: the **Users** and their **Models** which are in the way, and why.

| State | Meaning |
|---|---|
| `running` | A request for the **Model** is running |
| `recent` | The last request ended less than 10 seconds ago |
| `kept` | The **Model** is idle, but its **User** has a higher **Access Level** |
| `next` | The request of the **User** goes first |

The Control API returns the **Blockers** in `queue[].blockers`. The **Member Portal** gets only one word in `blocked_by`: `own` for the other requests of the caller, or one of the states above. It never gets the names, the **Models** or the number of the other **Users**. Both APIs also return `goes_first_at`, when half of `queue_timeout` is over.

This changes nothing about the order of the requests.
