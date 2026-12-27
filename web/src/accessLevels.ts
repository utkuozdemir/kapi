import type { ActiveRequest, PoolStatus, QueuedRequest, Status, UserAccessLevel } from './api'

export type AccessLevel = UserAccessLevel['level']

export const ACCESS_LEVELS: AccessLevel[] = ['low', 'normal', 'high', 'top', 'exclusive']

export function accessLevelLabel(level: AccessLevel): string {
  return level.charAt(0).toUpperCase() + level.slice(1)
}

export function accessLevelTone(level: AccessLevel): string {
  switch (level) {
    case 'high':
      return 'info'
    case 'top':
      return 'top'
    case 'exclusive':
      return 'exclusive'
    default:
      return 'muted'
  }
}

export function accessLevelHint(level: AccessLevel): string {
  switch (level) {
    case 'low':
      return 'For background jobs. Requests can wait longer while others use kapi.'
    case 'high':
      return 'For work which should not wait long. The model stays loaded, even when memory is short.'
    case 'top':
      return 'For urgent work. Requests start as soon as resources are free. The model stays loaded, even when memory is short.'
    case 'exclusive':
      return 'Blocks all other users. Their running requests can finish, new ones wait or are rejected.'
    default:
      return 'The default. The pool is shared equally when memory is short.'
  }
}

export function isRaised(level: AccessLevel): boolean {
  return level === 'high' || level === 'top' || level === 'exclusive'
}

export function accessLevelOf(pool: PoolStatus | undefined, userId: string): UserAccessLevel | undefined {
  return pool?.access_levels?.find((l) => l.user === userId)
}

// Highest level first, as the API returns them.
export function raisedAccessLevels(pool: PoolStatus | undefined): UserAccessLevel[] {
  return (pool?.access_levels ?? []).filter((l) => isRaised(l.level))
}

// One line for each user and model for which a request waits. Only for admins, as it has the names of the users.
export function waitBlockers(q: QueuedRequest, pool: PoolStatus | undefined): string[] {
  if (q.reason === 'exclusive') {
    const holder = pool?.access_levels?.find((l) => l.level === 'exclusive')
    return holder ? [`${holder.user_name} has exclusive access`] : []
  }
  return (q.blockers ?? []).map((b) => {
    const who = b.user === q.user ? 'the same user' : b.user_name
    const level = accessLevelOf(pool, b.user)?.level
    switch (b.state) {
      case 'running':
        return `${b.model} is in use by ${who}`
      case 'recent':
        return `${b.model} was just used by ${who}`
      case 'kept':
        return `${b.model} is idle, but kept for ${who}${level ? ` (${accessLevelLabel(level)})` : ''}`
      default:
        return b.user === q.user ? `Another request of the same user is next, with ${b.model}` : `${who} is next, with ${b.model}`
    }
  })
}

// The requests which "Cancel requests" stops. The same rule is in CancelRunningRequestsInPool in internal/policy.
export function cancelableRequests(status: Status, poolId?: string): ActiveRequest[] {
  const requests = status.requests.filter((r) => !poolId || r.pool === poolId)
  if (status.maintenance.enabled) {
    return requests
  }
  return requests.filter((r) => {
    const pool = status.pools.find((g) => g.id === r.pool)
    const raised = raisedAccessLevels(pool)
    const kept = raised[0]?.level === 'exclusive' ? raised.slice(0, 1) : raised
    return !kept.some((l) => l.user === r.user)
  })
}
