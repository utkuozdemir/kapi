# Sharing the models

This page explains what happens when several people use the models at the same time, and what an admin can change.

## Why requests wait

People who share an AI server compete for two things:

- **Computing time** can be shared. Two requests to the same model run together, and each one gets slower.
- **Memory** cannot. When two models do not fit into memory together, only one of them can run.

Without `kapi`, the second request often fails with an error. With `kapi`, it waits until its model fits.

A request starts when its model fits next to the models in use. All of these models together can take at most 90% of the memory. The rest is left for the context of the requests. A model which is alone always starts. A running request is never interrupted.

To check this, `kapi` must know the memory limit and the sizes of the models:

- `omlx` reports both. There is nothing to set.
- For all others, and when several upstreams share the memory, set the limit in [`pools.<id>.memory`](CONFIGURE.md#pools). If the upstream does not report the size of a model, set [`models.<id>.memory`](CONFIGURE.md#models).

When both limits are known, the model must fit into both. When the limit or the size is unknown, the request starts, and the upstream decides.

## Turns

When the models of two users do not fit together, the users take turns. For example, Alice uses a large model, and Bob asks for another large one:

1. Bob's request waits.
2. After 30 seconds, Alice's turn is over. Her running request finishes. Her next request waits.
3. Bob's model is loaded, and his turn starts.

Turns only matter while somebody waits. A user who is alone can use everything for as long as they like.

`pools.<id>.turn_duration` changes the 30 seconds. With longer turns, less time is lost to loading models, but the others wait longer.

## How long a request waits

A request waits for 4 minutes at most (`queue_timeout`). After that, the caller gets the error `pool_busy` and can try again. A user who has waited for half of this time is next, whatever their access level is.

Some tools give up after 5 minutes without an answer, so keep `queue_timeout` below that. With less than 2 minutes, some requests fail before their turn comes.

The overview of the admin UI shows for each waiting request who and what is in the way, for example "mac/NemoChonk is in use by Alice" or "mac/Qwen4 is idle, but kept for Bob (High)". A member sees the reason for their own requests too, but not the names or the models of the others.

Up to 32 requests can wait per pool. `queue_timeout: 0s` turns the queue off.

## Requests at the same time

`max_concurrent_requests` limits how many requests run at the same time. When this number is reached, further requests wait for a free slot. Active users with the same access level get an equal share of the slots, and a user who is alone can use all of them.

Embedding requests are small, so they do not count.

## Access levels

An access level decides whose requests go first. An admin changes it on the **Users** page, with `kapi ctl user access`, or through the API.

| Level | Effect |
|---|---|
| Low | Goes last. Good for batch jobs. |
| Normal | The default. |
| High | Goes before Normal, and keeps the models in memory during short breaks. |
| Top | Goes before High. |
| Exclusive | Requests of the others do not start. Only one user can have it. |

High, Top and Exclusive end after the chosen time (2 hours by default), or 15 minutes after the last request of the user. High and Top can also stay until an admin changes them.

An admin gets no preference in the queue. If you want to go first, give yourself a higher level.

## Budgets

A budget is an amount of active time within a rolling window. Active time is the time in which the requests of a user run:

```yaml
policy:
  budgets:
    session:
      window: 5h
      max_active_time: 30m
    weekly:
      window: 7d
      max_active_time: 3h
```

When a budget is used up, new requests get the error `budget_exceeded`. Old usage leaves the window over time, and the user can continue. The UI shows when.

Budgets count the usage of everyone, but only block users with the role `member`. An admin can choose for each user and budget whether it blocks. With `enforce: false`, a budget is only shown and blocks nobody by default.

Without `storage.path`, the history is kept in memory, and the usage starts from zero after a restart.

## Pausing a user

A paused user cannot send requests, either for a set time or until an admin resumes them. The user sees the reason, if the admin wrote one.

**Maintenance** does the same for everyone. Running requests finish, and new ones are refused.

## Access to models

`policy.default_member_access` decides whether members can use a model for which you have not decided anything. On the **Models** page, you turn each model on or off for members, and can make an exception for a single user.

Members do not see models which they cannot use, also not their upstreams. A request for such a model gets the same error as a typo. In the activity, you see which one it was.

Admins can always use every model.

## Several upstreams

A **pool** is a set of upstreams which share the same memory and computing power. Each pool has its own queue, limits and access levels, and requests in different pools never wait for each other.

Every upstream has its own pool. This is right for two machines ([two-machines.yaml](../examples/two-machines.yaml)), for two GPUs in one machine ([two-gpus.yaml](../examples/two-gpus.yaml)), and for a provider ([with-provider.yaml](../examples/with-provider.yaml)).

When two upstreams run on the same machine, put them into one [pool](CONFIGURE.md#pools) and set its `memory` ([two-upstreams.yaml](../examples/two-upstreams.yaml)). Otherwise, each of them loads models as if it were alone.

Budgets, pauses and maintenance apply to all pools.

## Further reading

[ADR 0016](adr/0016-fair-turns-instead-of-auto-reserve.md) has the exact rules and the reasons for them. [ADR 0018](adr/0018-pools-upstreams-models-and-names.md) explains pools and model names.
