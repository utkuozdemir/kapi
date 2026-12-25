// Keep this module free of runtime imports: `node --test` imports it directly
// and cannot resolve extensionless imports. Mirror the small label/tone rules
// of accessLevels.ts instead of importing them.
import type { PoolStatus, UserAccessLevel } from './api'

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

export function isMultiPool(pools: readonly unknown[]): boolean {
  return pools.length > 1
}

// The badge of one pool in the status strip and on the Pools page. Maintenance
// wins over access levels, and only the highest raised level is named.
export function poolBadge(
  pool: Pick<PoolStatus, 'access_levels'> | undefined,
  maintenanceEnabled: boolean,
): { tone: string; label: string } {
  if (maintenanceEnabled) {
    return { tone: 'fail', label: 'MAINTENANCE' }
  }
  const raised = raisedLevels(pool)
  const [first] = raised
  if (!first) {
    return { tone: 'ok', label: 'OPEN' }
  }
  const more = first.level === 'exclusive' || raised.length === 1 ? '' : ` +${raised.length - 1}`
  return { tone: levelTone(first.level), label: `${levelLabel(first.level)} · ${first.user_name}${more}` }
}

// Only for several raised users where the highest is not exclusive. A single
// holder (or an exclusive one) is shown with its end time by the caller.
export function poolAccessDetail(raised: UserAccessLevel[]): string {
  const [first] = raised
  if (!first || first.level === 'exclusive' || raised.length === 1) {
    return ''
  }
  return `${raised.map((l) => `${l.user_name}: ${levelLabel(l.level)}`).join(', ')}.`
}

export function openPoolCount(pools: Pick<PoolStatus, 'access_levels'>[], maintenanceEnabled: boolean): number {
  if (maintenanceEnabled) {
    return 0
  }
  return pools.filter((g) => raisedLevels(g)[0]?.level !== 'exclusive').length
}

function raisedLevels(pool: Pick<PoolStatus, 'access_levels'> | undefined): UserAccessLevel[] {
  return (pool?.access_levels ?? []).filter((l) => l.level === 'high' || l.level === 'top' || l.level === 'exclusive')
}

function levelLabel(level: UserAccessLevel['level']): string {
  return level.charAt(0).toUpperCase() + level.slice(1)
}

function levelTone(level: UserAccessLevel['level']): string {
  return level === 'high' ? 'info' : level === 'top' ? 'top' : level === 'exclusive' ? 'exclusive' : 'muted'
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
