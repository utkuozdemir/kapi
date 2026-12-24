export type WatchPhase = 'queued' | 'running'

export interface WatchTransition {
  started: number[]
  finished: number[]
  dropped: number[]
}

// watchTransition diffs the previously seen phases of watched requests
// against the current queued and running id sets. A request that was
// running and is now in neither set is finished (its terminal status is
// confirmed by the caller through the activity API, never inferred here).
// A request that was queued and is now in neither set left the queue
// without starting, which is a timeout or a cancellation.
export function watchTransition(
  previous: ReadonlyMap<number, WatchPhase>,
  queuedIds: readonly number[],
  runningIds: readonly number[],
): WatchTransition {
  const queued = new Set(queuedIds)
  const running = new Set(runningIds)
  const started: number[] = []
  const finished: number[] = []
  const dropped: number[] = []
  for (const [id, phase] of previous) {
    if (running.has(id)) {
      if (phase === 'queued') started.push(id)
    } else if (!queued.has(id)) {
      if (phase === 'running') finished.push(id)
      else dropped.push(id)
    }
  }
  return { started, finished, dropped }
}

export function watchPhases(
  watched: ReadonlySet<number>,
  queuedIds: readonly number[],
  runningIds: readonly number[],
): Map<number, WatchPhase> {
  const phases = new Map<number, WatchPhase>()
  const queued = new Set(queuedIds)
  const running = new Set(runningIds)
  for (const id of watched) {
    if (running.has(id)) phases.set(id, 'running')
    else if (queued.has(id)) phases.set(id, 'queued')
  }
  return phases
}
