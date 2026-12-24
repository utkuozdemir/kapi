import type { components } from './api.gen'

type Concurrency = components['schemas']['Concurrency']
type PoolAccess = components['schemas']['UserPoolAccess']

interface PoolRequests {
  concurrency: Concurrency
}

interface MemberAccess {
  pause?: { until?: string }
  pools: Pick<PoolAccess, 'access' | 'available_at'>[]
}

export interface RunningRequests {
  in_flight: number
  streaming: number
  streamed_tokens: number
}

// The slots are not part of the sum, because a free slot in one pool is no help in another.
export function runningRequests(pools: PoolRequests[]): RunningRequests {
  const sum: RunningRequests = { in_flight: 0, streaming: 0, streamed_tokens: 0 }
  for (const { concurrency } of pools) {
    sum.in_flight += concurrency.in_flight
    sum.streaming += concurrency.streaming ?? 0
    sum.streamed_tokens += concurrency.streamed_tokens ?? 0
  }
  return sum
}

export function slotsLabel({ counted, max, in_flight }: Concurrency): string {
  return max > 0 ? `${counted}/${max} slots` : `${in_flight} active`
}

// Whether a user can start requests in at least one pool. available_at is the earliest time when that is possible again.
export function overallAccess({ pause, pools }: MemberAccess): {
  access: 'allowed' | 'waiting' | 'paused'
  available_at?: string
} {
  if (pause) {
    return { access: 'paused', available_at: pause.until }
  }
  if (pools.length === 0 || pools.some((p) => p.access !== 'waiting')) {
    return { access: 'allowed' }
  }
  const ends = pools.flatMap((p) => (p.available_at ? [p.available_at] : []))
  return { access: 'waiting', available_at: ends.sort((a, b) => Date.parse(a) - Date.parse(b))[0] }
}
