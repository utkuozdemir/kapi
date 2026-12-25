import { useState } from 'preact/hooks'

import {
  cancelableRequests,
  accessLevelHint,
  accessLevelTone,
  raisedAccessLevels,
} from '../accessLevels'
import { apiRequest, type ConfigSummary, type Status, type UserAccessLevel } from '../api'
import { appURL } from '../base'
import { formatClockWithRemaining, formatTokens } from '../format'
import { isMultiPool, openPoolCount, poolAccessDetail, poolBadge, runningRequests } from '../pools'
import { CapacityPopover } from './CapacityPopover'
import { InfoTip } from './InfoTip'
import { LiveHoverCard } from './LiveHoverCard'

interface StatusStripProps {
  status: Status
  config: ConfigSummary | null
  nowMs: number
  onRefresh: () => Promise<void>
  onNotify: (kind: 'ok' | 'info' | 'err', message: string) => void
  onNavigate?: (to: string) => void
}

export function StatusStrip({ status, config, nowMs, onRefresh, onNotify, onNavigate }: StatusStripProps) {
  const [busy, setBusy] = useState(false)

  const pools = status.pools
  const isManaged = (poolId: string) => config?.pools.find((p) => p.id === poolId)?.managed ?? false
  const queue = status.queue ?? []
  const totalQueued = queue.length
  const multiPool = isMultiPool(pools)
  const raised = multiPool ? [] : raisedAccessLevels(pools[0])
  const access = raised[0]
  const maint = status.maintenance
  const running = runningRequests(pools)
  const streamingReqs = status.requests.filter(
    (r) => Boolean(r.first_token_at) || (r.streamed_tokens ?? 0) > 0,
  )

  let stateClass = 'state-open'
  let badgeTone = 'ok'
  let badgeText = 'OPEN'
  let detail = 'All allowed users can run inference.'
  let subReason = ''

  if (multiPool && !maint.enabled) {
    const openPools = openPoolCount(pools, false)
    stateClass = openPools > 0 ? 'state-open' : 'state-auto'
    badgeTone = openPools > 0 ? 'ok' : 'info'
    badgeText = `${openPools}/${pools.length} POOLS OPEN`
    detail = `${running.in_flight} active across ${pools.length} pools.`
  } else if (maint.enabled) {
    stateClass = 'state-maint'
    badgeTone = 'fail'
    badgeText = 'MAINTENANCE'
    detail =
      running.in_flight > 0
        ? `Draining: ${running.in_flight} active request(s) running.`
        : 'Drained (0 active requests).'
    subReason = maint.reason ?? ''
  } else if (access) {
    stateClass = access.level === 'exclusive' ? 'state-exclusive' : 'state-auto'
    badgeTone = accessLevelTone(access.level)
    badgeText = poolBadge(pools[0], false).label
    detail =
      poolAccessDetail(raised) ||
      (access.until ? `Until ${formatClockWithRemaining(access.until, nowMs)} at the latest.` : '')
  }

  const activeLabel =
    totalQueued > 0 ? `${running.in_flight} active · ${totalQueued} queued` : `${running.in_flight} active`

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

  const cancelRequests = async (poolId?: string) => {
    setBusy(true)
    try {
      const qs = poolId ? `?pool=${encodeURIComponent(poolId)}` : ''
      const result = await apiRequest<{ canceled: number }>('DELETE', `/requests${qs}`)
      onNotify('info', `Canceled ${result.canceled} request(s)`)
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  // With several users above normal, the Users page has a control for each.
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

  const othersRunning = cancelableRequests(status).length

  const stateTip = maint.enabled
    ? 'Maintenance rejects new inference with HTTP 503 while active requests finish.'
    : access
      ? accessLevelHint(access.level)
      : 'All allowed users can run inference. They take turns when their models do not fit into memory together.'

  return (
    <section class={`status-strip ${stateClass}`} aria-label="Operational status">
      <div class="status-main">
        <span class={`badge ${badgeTone}`}>{badgeText}</span>
        <InfoTip text={stateTip} label="About current status" />
        <span class="status-detail">{detail}</span>
        {subReason && <span class="status-reason">Note: {subReason}</span>}
      </div>

      <div class="status-right">
        {running.streaming > 0 && (
          <LiveHoverCard
            trigger={
              onNavigate ? (
                <button
                  type="button"
                  class="live-flow-pill interactive num"
                  onClick={() => onNavigate('/#live-requests')}
                >
                  <span class="live-pulse-dot streaming" aria-hidden="true" />
                  {running.streamed_tokens
                    ? `${formatTokens(running.streamed_tokens)} chunks`
                    : `${running.streaming} streaming`}
                </button>
              ) : (
                <span class="live-flow-pill num">
                  <span class="live-pulse-dot streaming" aria-hidden="true" />
                  {running.streamed_tokens
                    ? `${formatTokens(running.streamed_tokens)} chunks`
                    : `${running.streaming} streaming`}
                </span>
              )
            }
            content={
              <div class="live-hover-rows">
                <div class="live-hover-title">
                  {streamingReqs.length > 0
                    ? `${streamingReqs.length} streaming now`
                    : 'Streaming active'}
                </div>
                {streamingReqs.slice(0, 4).map((r) => (
                  <div key={r.id} class="live-hover-row">
                    <span class="cell-ellipsis">
                      {r.user_name} · <span class="mono">{r.model.split('/').pop()}</span>
                    </span>
                    <span class="num muted">
                      {r.streamed_tokens ? `${r.streamed_tokens.toLocaleString()} chunks` : 'active'}
                    </span>
                  </div>
                ))}
                <div class="live-hover-foot muted">
                  1 chunk is roughly 1 to 4 tokens. Click to jump to Live Requests.
                </div>
              </div>
            }
          />
        )}
        {!multiPool && pools[0] ? (
          <CapacityPopover
            pool={pools[0]}
            managed={isManaged(pools[0].id)}
            isMultiPool={false}
            onRefresh={onRefresh}
            onNotify={onNotify}
          />
        ) : (
          <>
            <span
              class={`slots-pill num${running.in_flight > 0 ? ' active' : ''}`}
              title={`${running.in_flight} total in-flight requests`}
            >
              {running.in_flight > 0 && <span class="live-pulse-dot" aria-hidden="true" />}
              {activeLabel}
            </span>
            <InfoTip text="Requests which are running now, in all pools." label="About active requests" />
            {onNavigate && (
              <a
                href={appURL('/pools')}
                class="btn sm"
                onClick={(e) => {
                  e.preventDefault()
                  onNavigate('/pools')
                }}
              >
                Pools ({pools.length})
              </a>
            )}
          </>
        )}

        {maint.enabled && status.requests.length > 0 && (
          <button type="button" class="btn sm danger" disabled={busy} onClick={() => void cancelRequests()}>
            Cancel requests ({status.requests.length})
          </button>
        )}

        {!maint.enabled && access && (
          <>
            {othersRunning > 0 && (
              <button type="button" class="btn sm danger" disabled={busy} onClick={() => void cancelRequests()}>
                Cancel others ({othersRunning})
              </button>
            )}
            {endButton(pools[0]?.id ?? '', raised)}
          </>
        )}
      </div>
    </section>
  )
}
