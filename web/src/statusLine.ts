import { accessLevelLabel, raisedAccessLevels } from './accessLevels.ts'
import type { PoolStatus, Status, UserAccessLevel } from './api'
import { formatClockWithRemaining } from './format.ts'
import type { MemberStatus } from './portalApi'

const count = (n: number, one: string, many: string) => `${n} ${n === 1 ? one : many}`

const untilText = (until: string | undefined, nowMs: number) =>
  until ? ` until ${formatClockWithRemaining(until, nowMs)}` : ''

// "1 request running, 3 waiting on Mac Studio". The pool is named only when there are several.
export function requestsText(status: Pick<Status, 'maintenance' | 'pools' | 'requests' | 'queue'>): string {
  const running = status.requests.length
  if (status.maintenance.enabled) {
    return `Maintenance is on${running > 0 ? `, ${count(running, 'request is', 'requests are')} finishing` : ''}`
  }
  const queue = status.queue ?? []
  const parts = [running === 0 ? 'No requests running' : `${count(running, 'request', 'requests')} running`]
  if (queue.length > 0) {
    const waitingOn = status.pools.filter((p) => queue.some((q) => q.pool === p.id))
    const where = waitingOn.length > 1 ? `${waitingOn.length} pools` : waitingOn[0]?.name
    parts.push(`${queue.length} waiting${status.pools.length > 1 && where ? ` on ${where}` : ''}`)
  }
  return parts.join(', ')
}

export interface RaisedAccess {
  text: string
  held?: { pool: string; level: UserAccessLevel } // the one level which the text is about
  more: boolean // there are others, which the Users page shows
}

// Who goes before the others. Other levels of a pool have no effect while a user has exclusive access to it.
export function raisedAccess(pools: PoolStatus[], nowMs: number): RaisedAccess | undefined {
  const all = pools.flatMap((pool) => {
    const raised = raisedAccessLevels(pool)
    return (raised[0]?.level === 'exclusive' ? raised.slice(0, 1) : raised).map((level) => ({ pool, level }))
  })
  const shown = all.find((a) => a.level.level === 'exclusive') ?? (all.length === 1 ? all[0] : undefined)
  if (shown) {
    const { level, pool } = shown
    const where = pools.length > 1 ? ` on ${pool.name}` : ''
    const what =
      level.level === 'exclusive'
        ? `Only ${level.user_name} can start requests${where}`
        : `${level.user_name} has ${accessLevelLabel(level.level)} access${where}`
    return { text: `${what}${untilText(level.until, nowMs)}`, held: { pool: pool.id, level }, more: all.length > 1 }
  }
  if (all.length === 0) {
    return undefined
  }
  const users = new Set(all.map((a) => a.level.user)).size
  const inPools = new Set(all.map((a) => a.pool.id)).size
  const where = pools.length > 1 ? ` on ${count(inPools, 'pool', 'pools')}` : ''
  return { text: `${count(users, 'user has', 'users have')} raised access${where}`, more: true }
}

// For a member who can start requests: which pools are on hold, and the levels of the member. It never has a name.
export function memberAccessText(pools: MemberStatus['pools'], nowMs: number): string {
  const where = (name: string) => (pools.length > 1 ? ` on ${name}` : '')
  const held = pools
    .filter((p) => p.access === 'waiting')
    .map((p) => `Another user has Exclusive access${where(p.name)}${untilText(p.available_at, nowMs)}.`)
  const own = pools.flatMap((p) =>
    p.access_level
      ? [`You have ${accessLevelLabel(p.access_level.level)} access${where(p.name)}${untilText(p.access_level.until, nowMs)}.`]
      : [],
  )
  return [...held, ...own].join(' ') || 'All allowed models are ready to use.'
}
