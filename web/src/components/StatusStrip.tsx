import { useState } from 'preact/hooks'

import {
  cancelableRequests,
  accessLevelHint,
  accessLevelLabel,
  accessLevelTone,
  raisedAccessLevels,
} from '../accessLevels'
import { apiRequest, type ConfigSummary, type Status, type UserAccessLevel } from '../api'
import { formatClockWithRemaining, formatTokens } from '../format'
import { runningRequests } from '../pools'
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

function accessBadge(raised: UserAccessLevel[]): string {
  const [first] = raised
  if (!first) {
    return ''
  }
  const more = first.level === 'exclusive' || raised.length === 1 ? '' : ` +${raised.length - 1}`
  return `${accessLevelLabel(first.level).toUpperCase()} · ${first.user_name}${more}`
}

function accessDetail(raised: UserAccessLevel[], nowMs: number): string {
  const [first] = raised
  if (first && (first.level === 'exclusive' || raised.length === 1)) {
    return first.until ? `Until ${formatClockWithRemaining(first.until, nowMs)} at the latest.` : ''
  }
  return `${raised.map((l) => `${l.user_name}: ${accessLevelLabel(l.level)}`).join(', ')}.`
}

export function StatusStrip({ status, config, nowMs, onRefresh, onNotify, onNavigate }: StatusStripProps) {
  const [busy, setBusy] = useState(false)

  const pools = status.pools
  const isManaged = (poolId: string) => config?.pools.find((p) => p.id === poolId)?.managed ?? false
  const queue = status.queue ?? []
  const totalQueued = queue.length
  const isMultiPool = pools.length > 1
  const raised = isMultiPool ? [] : raisedAccessLevels(pools[0])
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

  if (isMultiPool && !maint.enabled) {
    const openPools = pools.filter((g) => raisedAccessLevels(g)[0]?.level !== 'exclusive').length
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
    badgeText = accessBadge(raised)
    detail = accessDetail(raised, nowMs)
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
    <>
    {isMultiPool && (
      <section class="panel" aria-label="Resource pools" style={{ marginBottom: '0.75rem' }}>
        <div class="panel-head">
          <h2 class="panel-title">Pools <span class="tab-count num">{pools.length}</span></h2>
        </div>
        <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(240px, 1fr))', gap: '0.6rem', padding: '0.75rem' }}>
          {pools.map((g) => {
            const gRaised = raisedAccessLevels(g)
            const gAccess = gRaised[0]
            let gTone = 'ok'
            let gBadge = 'OPEN'
            if (maint.enabled) {
              gTone = 'fail'
              gBadge = 'MAINTENANCE'
            } else if (gAccess) {
              gTone = accessLevelTone(gAccess.level)
              gBadge = accessBadge(gRaised)
            }
            const cancelable = cancelableRequests(status, g.id).length
            return (
              <div
                key={g.id}
                style={{
                  border: '1px solid var(--line)',
                  borderRadius: '6px',
                  padding: '0.6rem 0.75rem',
                  display: 'flex',
                  flexDirection: 'column',
                  gap: '0.4rem',
                }}
              >
                <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: '0.4rem' }}>
                  <strong style={{ fontSize: '0.9rem' }}>{g.name}</strong>
                  <span class={`badge ${gTone}`}>{gBadge}</span>
                </div>
                <div class="muted num" style={{ fontSize: '0.78rem', display: 'flex', gap: '0.5rem', flexWrap: 'wrap', alignItems: 'center' }}>
                  <CapacityPopover
                    pool={g}
                    managed={isManaged(g.id)}
                    isMultiPool={true}
                    align="left"
                    onRefresh={onRefresh}
                    onNotify={onNotify}
                  />
                  {gAccess && <span>{accessDetail(gRaised, nowMs)}</span>}
                </div>
                {!maint.enabled && (
                  <div style={{ display: 'flex', gap: '0.35rem', flexWrap: 'wrap', marginTop: '0.15rem' }}>
                    {endButton(g.id, gRaised)}
                    {cancelable > 0 && (
                      <button
                        type="button"
                        class="btn sm danger"
                        disabled={busy}
                        onClick={() => void cancelRequests(g.id)}
                      >
                        {gAccess ? 'Cancel others' : 'Cancel requests'} ({cancelable})
                      </button>
                    )}
                  </div>
                )}
              </div>
            )
          })}
        </div>
      </section>
    )}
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
        {!isMultiPool && pools[0] ? (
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
    </>
  )
}
