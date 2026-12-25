import { useEffect, useRef, useState } from 'preact/hooks'

import { accessLevelLabel, accessLevelTone, isRaised, type AccessLevel } from '../accessLevels'
import { formatClockWithRemaining, formatTokens, waitReasonLabel } from '../format'
import { overallAccess, runningRequests, slotsLabel } from '../pools'
import { READ_ONLY_TITLE, usePortal } from '../portal'
import type { MemberStatus } from '../portalApi'
import { InfoTip } from './InfoTip'
import { exhaustedBudgetSummary } from '../budgets'

interface PortalStatusStripProps {
  status: MemberStatus
  nowMs: number
  onNotify: (kind: 'ok' | 'info' | 'err', message: string) => void
  onNavigate: (to: string) => void
}

function ownLevelEffect(level: AccessLevel): string {
  switch (level) {
    case 'low':
      return 'Your requests can wait longer while others use kapi.'
    case 'exclusive':
      return 'Only you can start requests.'
    case 'top':
      return 'Your requests have priority.'
    default:
      return 'Your model stays loaded between requests, even when memory is short.'
  }
}

export function PortalStatusStrip({ status, nowMs, onNotify, onNavigate }: PortalStatusStripProps) {
  const { readOnly, href } = usePortal()
  const [watchOpen, setWatchOpen] = useState(() => {
    if (readOnly) {
      return false
    }
    try {
      return window.localStorage.getItem('kapi_notify_open') === '1'
    } catch {
      return false
    }
  })

  const { pools } = status
  const running = runningRequests(pools)
  const own = overallAccess({ pause: status.me.pause, pools })
  const isBlockedNow =
    status.maintenance.enabled ||
    own.access !== 'allowed' ||
    Boolean(exhaustedBudgetSummary(status.me.budgets))

  const prevBlockedRef = useRef(isBlockedNow)

  useEffect(() => {
    if (readOnly) {
      return
    }
    const wasBlocked = prevBlockedRef.current
    prevBlockedRef.current = isBlockedNow

    if (!watchOpen) {
      return
    }
    if (!isBlockedNow) {
      setWatchOpen(false)
      try {
        window.localStorage.removeItem('kapi_notify_open')
      } catch {
        // Ignore storage restrictions.
      }
      if (wasBlocked) {
        onNotify('ok', 'kapi is available')
        if (typeof Notification !== 'undefined' && Notification.permission === 'granted') {
          try {
            // oxlint-disable-next-line no-new -- the constructor shows it
            new Notification('kapi is available', {
              body: 'Your access is available again.',
            })
          } catch {
            // Ignore browser notification restrictions.
          }
        }
      }
    }
  }, [isBlockedNow, watchOpen, onNotify, readOnly])

  useEffect(() => {
    if (readOnly) {
      return
    }
    const baseTitle = 'kapi'
    if (watchOpen && isBlockedNow) {
      document.title = '● Waiting · kapi'
    } else if (running.streaming > 0) {
      document.title = `● ${running.streaming} live · kapi`
    } else {
      document.title = baseTitle
    }
    return () => {
      document.title = baseTitle
    }
  }, [readOnly, watchOpen, isBlockedNow, running.streaming])

  const toggleNotifyWhenOpen = async () => {
    if (watchOpen) {
      setWatchOpen(false)
      try {
        window.localStorage.removeItem('kapi_notify_open')
      } catch {
        // Ignore storage restrictions.
      }
      onNotify('info', 'Availability alert turned off')
      return
    }
    if (typeof Notification !== 'undefined' && Notification.permission === 'default') {
      try {
        await Notification.requestPermission()
      } catch {
        // Fall back to in-tab toast and title alert.
      }
    }
    setWatchOpen(true)
    try {
      window.localStorage.setItem('kapi_notify_open', '1')
    } catch {
      // Ignore storage restrictions.
    }
    onNotify('info', 'You will be notified when kapi is available')
  }

  const isMultiPool = pools.length > 1
  const access = isMultiPool ? undefined : pools[0]?.access_level
  const maint = status.maintenance
  const me = status.me
  const exhaustedBudget = exhaustedBudgetSummary(me.budgets)

  let stateClass = 'state-open'
  let badgeTone = 'ok'
  let badgeText = 'OPEN'
  let detail = 'All allowed models are ready to use.'
  let subReason = ''

  if (maint.enabled) {
    stateClass = 'state-maint'
    badgeTone = 'fail'
    badgeText = 'MAINTENANCE'
    detail =
      running.in_flight > 0
        ? `Draining: ${running.in_flight} active request(s) running.`
        : 'Temporarily paused for maintenance.'
    subReason = maint.reason ?? ''
  } else if (own.access === 'paused') {
    stateClass = 'state-maint'
    badgeTone = 'warn'
    badgeText = 'PAUSED'
    detail = me.pause?.until
      ? `Your access is paused until ${formatClockWithRemaining(me.pause.until, nowMs)}.`
      : 'Your access is currently paused.'
    subReason = me.pause?.reason ?? ''
  } else if (own.access === 'waiting') {
    stateClass = 'state-maint'
    badgeTone = 'warn'
    badgeText = 'ON HOLD'
    detail = `${isMultiPool ? 'Other users have' : 'Another user has'} exclusive access.${own.available_at ? ` It ends by ${formatClockWithRemaining(own.available_at, nowMs)} at the latest.` : ''}`
  } else if (exhaustedBudget) {
    stateClass = 'state-maint'
    badgeTone = 'warn'
    badgeText = 'BUDGET EXHAUSTED'
    detail = exhaustedBudget.available_at
      ? `${exhaustedBudget.label} exhausted, available again at ${formatClockWithRemaining(exhaustedBudget.available_at, nowMs)}.`
      : `${exhaustedBudget.label} exhausted.`
  } else if (status.models.length === 0) {
    stateClass = 'state-maint'
    badgeTone = 'warn'
    badgeText = 'NO MODELS'
    detail = 'You cannot use a model yet. An admin can turn models on for you.'
  } else if (isMultiPool) {
    const openPools = pools.filter((p) => p.available).length
    badgeText = `${openPools}/${pools.length} POOLS OPEN`
    detail = openPools === pools.length ? detail : 'Models in the other pools have to wait.'
  } else if (access) {
    stateClass = access.level === 'exclusive' ? 'state-exclusive' : isRaised(access.level) ? 'state-auto' : 'state-open'
    badgeTone = accessLevelTone(access.level)
    badgeText = `${accessLevelLabel(access.level).toUpperCase()} ACCESS`
    const until = access.until ? ` Until ${formatClockWithRemaining(access.until, nowMs)} at the latest.` : ''
    detail = `${ownLevelEffect(access.level)}${until}`
  }

  const waiting = status.queue ?? []

  const totalQueued = pools.reduce((acc, p) => acc + (p.queued_requests ?? 0), 0)
  const onlyPool = pools.length === 1 ? pools[0] : undefined
  const slotLabelBase = onlyPool ? slotsLabel(onlyPool.concurrency) : `${running.in_flight} active`
  const slotLabel = totalQueued > 0 ? `${slotLabelBase} · ${totalQueued} queued` : slotLabelBase

  const slotTip =
    onlyPool && onlyPool.concurrency.max > 0
      ? 'Requests which are running now, of how many can run at the same time. Embeddings requests do not count.'
      : 'Requests which are running now.'

  return (
    <>
    {isMultiPool && (
      <section class="panel" aria-label="Resource pools" style={{ marginBottom: '0.75rem' }}>
        <div class="panel-head">
          <h2 class="panel-title">Pools <span class="tab-count num">{pools.length}</span></h2>
        </div>
        <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(220px, 1fr))', gap: '0.6rem', padding: '0.75rem' }}>
          {pools.map((g) => {
            const gLevel = g.access_level?.level
            let gTone = 'ok'
            let gBadge = 'OPEN'
            if (!g.available) {
              gTone = g.access === 'paused' ? 'fail' : 'warn'
              gBadge =
                g.status === 'maintenance'
                  ? 'MAINTENANCE'
                  : g.access === 'paused'
                    ? 'PAUSED'
                    : g.status === 'budget_exhausted'
                      ? 'BUDGET EXCEEDED'
                      : 'ON HOLD'
            } else if (gLevel) {
              gTone = accessLevelTone(gLevel)
              gBadge = accessLevelLabel(gLevel).toUpperCase()
            }
            const gSlotsBase = slotsLabel(g.concurrency)
            const gSlots =
              (g.queued_requests ?? 0) > 0 ? `${gSlotsBase} · ${g.queued_requests} queued` : gSlotsBase
            return (
              <div
                key={g.id}
                style={{
                  border: '1px solid var(--border)',
                  borderRadius: '6px',
                  padding: '0.55rem 0.7rem',
                  display: 'flex',
                  flexDirection: 'column',
                  gap: '0.35rem',
                }}
              >
                <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: '0.4rem' }}>
                  <strong style={{ fontSize: '0.88rem' }}>{g.name}</strong>
                  <span class={`badge ${gTone}`}>{gBadge}</span>
                </div>
                <div class="muted num" style={{ fontSize: '0.78rem' }}>
                  {gSlots}
                  {g.access_level?.until ? ` · until ${formatClockWithRemaining(g.access_level.until, nowMs)}` : ''}
                </div>
                {g.reason && <div class="muted" style={{ fontSize: '0.76rem' }}>{g.reason}</div>}
              </div>
            )
          })}
        </div>
      </section>
    )}
    <section class={`status-strip ${stateClass}`} aria-label="Operational status">
      <div class="status-main">
        <span class={`badge ${badgeTone}`}>{badgeText}</span>
        <InfoTip
          text="Whether your requests can run now. When models do not fit into memory together, users take turns, and your request waits for its turn instead of failing."
          label="About current status"
        />
        <span class="status-detail">{detail}</span>
        {subReason && <span class="status-reason">Note: {subReason}</span>}
        {waiting.length > 0 && (
          <a
            class="badge warn"
            href={href('/#my-requests')}
            onClick={(e) => {
              e.preventDefault()
              onNavigate('/#my-requests')
            }}
          >
            {waiting.length === 1 && waiting[0]
              ? `1 request: ${waitReasonLabel(waiting[0].reason)}`
              : `${waiting.length} of your requests are waiting`}
          </a>
        )}
      </div>

      <div class="status-right">
        {running.streaming > 0 && (
          <span
            class="live-flow-pill num"
            title="SSE output chunks streamed across active requests (roughly 1 to 4 tokens per chunk). Exact token counts are reported when each stream finishes."
          >
            <span class="live-pulse-dot streaming" aria-hidden="true" />
            {running.streamed_tokens
              ? `${formatTokens(running.streamed_tokens)} chunks`
              : `${running.streaming} streaming`}
          </span>
        )}
        <span
          class={`slots-pill num${running.in_flight > 0 ? ' active' : ''}`}
          title={`${running.in_flight} total in-flight requests`}
        >
          {running.in_flight > 0 && <span class="live-pulse-dot" aria-hidden="true" />}
          {slotLabel}
        </span>
        <InfoTip text={slotTip} label="About concurrency slots" />
        {isBlockedNow && (
          <button
            type="button"
            class={`btn sm${watchOpen ? ' primary' : ''}`}
            onClick={() => void toggleNotifyWhenOpen()}
            disabled={readOnly}
            title={readOnly ? READ_ONLY_TITLE : 'Show a browser alert and toast as soon as your access becomes available'}
          >
            {watchOpen ? 'Alert on' : 'Notify when available'}
          </button>
        )}
      </div>
    </section>
    </>
  )
}
