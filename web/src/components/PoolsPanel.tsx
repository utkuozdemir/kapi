import { useState } from 'preact/hooks'

import { cancelableRequests, raisedAccessLevels } from '../accessLevels'
import { apiRequest, type ConfigSummary, type PoolStatus, type Status, type UserAccessLevel } from '../api'
import { appURL } from '../base'
import { formatClockWithRemaining } from '../format'
import { isMultiPool, poolAccessDetail, poolBadge } from '../pools'
import { buildURL } from '../urlState'
import { CapacityPopover } from './CapacityPopover'

interface PoolsPanelProps {
  status: Status
  config: ConfigSummary | null
  nowMs: number
  onNavigate?: (to: string) => void
  onRefresh: () => Promise<void>
  onNotify: (kind: 'ok' | 'info' | 'err', message: string) => void
}

// The per-pool cards which used to sit above the status strip on every page.
// They live on the Pools page now, so the overview stays compact.
export function PoolsPanel({ status, config, nowMs, onNavigate, onRefresh, onNotify }: PoolsPanelProps) {
  const [busy, setBusy] = useState(false)
  const pools = status.pools
  const maint = status.maintenance
  const isManaged = (poolId: string) => config?.pools.find((p) => p.id === poolId)?.managed ?? false
  const membersOf = (pool: PoolStatus) => config?.upstreams.filter((u) => u.pool === pool.id) ?? []

  const endAccessLevel = async (poolId: string, held: UserAccessLevel) => {
    setBusy(true)
    try {
      await apiRequest('PUT', `/users/${encodeURIComponent(held.user)}/access-level`, {
        level: 'normal',
        pool: poolId,
      })
      onNotify('info', `${held.user_name} has normal access again`)
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  const cancelRequests = async (poolId: string) => {
    setBusy(true)
    try {
      const result = await apiRequest<{ canceled: number }>('DELETE', `/requests?pool=${encodeURIComponent(poolId)}`)
      onNotify('info', `Canceled ${result.canceled} request(s)`)
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  const endButton = (poolId: string, levels: UserAccessLevel[]) => {
    const [first] = levels
    if (!first || (levels.length !== 1 && first.level !== 'exclusive')) {
      return null
    }
    return (
      <button
        type="button"
        class="btn sm danger"
        disabled={busy}
        onClick={() => void endAccessLevel(poolId, first)}
      >
        End {first.level}
      </button>
    )
  }

  if (pools.length === 0) {
    return <div class="empty-state">No pools yet. Add an upstream and kapi creates a pool for it.</div>
  }

  return (
    <div class="pool-grid">
      {pools.map((g) => {
        const gRaised = raisedAccessLevels(g)
        const gAccess = gRaised[0]
        const { tone, label } = poolBadge(g, maint.enabled)
        const detail =
          poolAccessDetail(gRaised) ||
          (gAccess?.until && (gAccess.level === 'exclusive' || gRaised.length === 1)
            ? `Until ${formatClockWithRemaining(gAccess.until, nowMs)} at the latest.`
            : '')
        const cancelable = cancelableRequests(status, g.id).length
        const members = membersOf(g)
        return (
          <section key={g.id} id={`pool-${g.id}`} class="panel pool-card">
            <div class="pool-card-head">
              <strong>{g.name}</strong>
              <span class={`badge ${tone}`}>{label}</span>
            </div>
            <div class="pool-card-meta">
              <CapacityPopover
                pool={g}
                managed={isManaged(g.id)}
                isMultiPool={isMultiPool(pools)}
                align="left"
                onRefresh={onRefresh}
                onNotify={onNotify}
              />
              {(g.queued_requests ?? 0) > 0 && (
                <span class="num">{g.queued_requests} queued</span>
              )}
              {gAccess && detail && <span>{detail}</span>}
            </div>
            {members.length > 0 && (
              <div class="muted pool-card-upstreams">
                {members.map((u) => u.name).join(', ')}
              </div>
            )}
            <div class="pool-card-actions">
              {!maint.enabled && endButton(g.id, gRaised)}
              {!maint.enabled && cancelable > 0 && (
                <button
                  type="button"
                  class="btn sm danger"
                  disabled={busy}
                  onClick={() => void cancelRequests(g.id)}
                >
                  {gAccess ? 'Cancel others' : 'Cancel requests'} ({cancelable})
                </button>
              )}
              {onNavigate && (
                <a
                  href={appURL(buildURL('/upstreams', { pool: g.id }))}
                  class="link-btn"
                  onClick={(e) => {
                    e.preventDefault()
                    onNavigate(buildURL('/upstreams', { pool: g.id }))
                  }}
                >
                  Edit pool
                </a>
              )}
            </div>
          </section>
        )
      })}
    </div>
  )
}
