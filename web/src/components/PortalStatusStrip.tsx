import { useEffect, useRef, useState } from 'preact/hooks'

import { formatClockWithRemaining, formatTokens, waitReasonLabel } from '../format'
import { overallAccess, runningRequests, slotsLabel } from '../pools'
import { READ_ONLY_TITLE, usePortal } from '../portal'
import type { MemberStatus } from '../portalApi'
import { useServerNow } from '../state'
import { memberAccessText } from '../statusLine'
import { InfoTip } from './InfoTip'
import { exhaustedBudgetSummary } from '../budgets'

interface PortalStatusStripProps {
  status: MemberStatus
  serverOffsetMs: number
  onNotify: (kind: 'ok' | 'info' | 'err', message: string) => void
  onNavigate: (to: string) => void
}

export function PortalStatusStrip({ status, serverOffsetMs, onNotify, onNavigate }: PortalStatusStripProps) {
  const hasCountdown =
    Boolean(status.me.pause?.until) ||
    status.pools.some((p) => Boolean(p.available_at || p.access_level?.until)) ||
    Boolean(exhaustedBudgetSummary(status.me.budgets)?.available_at)
  const nowMs = useServerNow(serverOffsetMs, hasCountdown ? 1000 : 30_000)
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
  const someHeld = pools.some((p) => p.access === 'waiting')
  const isBlockedNow =
    status.maintenance.enabled ||
    own.access !== 'allowed' ||
    someHeld ||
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
  } else {
    detail = memberAccessText(pools, nowMs)
    if (someHeld) {
      badgeTone = 'warn'
      badgeText = 'PARTLY ON HOLD'
    }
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
  )
}
