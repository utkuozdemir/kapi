import { useEffect, useMemo, useRef, useState } from 'preact/hooks'

import { accessLevelLabel, accessLevelTone } from '../accessLevels'
import {
  getSharedUsage,
  getUsage,
  listActivity,
  type ActivityEvent,
  type SharedUsageReport,
  type UsageReport,
} from '../api'
import { appURL } from '../base'
import { InfoTip } from '../components/InfoTip'
import { KindPill } from '../components/KindPill'
import { ModelDetailDrawer, type ModelPerfSummary } from '../components/ModelDetailDrawer'
import { ModelRuntimeBadge } from '../components/ModelRuntimeBadge'
import { OverviewPulse } from '../components/OverviewPulse'
import { ReasonPill } from '../components/ReasonPill'
import { exhaustedBudgetSummary } from '../budgets'
import { UsageLimitsCard } from '../components/UsageLimitsCard'
import {
  computeScoreRanges,
  formatAge,
  formatElapsedMs,
  formatTimestamp,
  formatTokens,
  scoreTone,
  scoreTooltip,
  upstreamDisplayName,
  waitReasonDescription,
  waitReasonLabel,
} from '../format'
import {
  getMyActivity,
  cancelMyRequest,
  getMyUsage,
  getPortalSharedUsage,
  listMyActivity,
  type MemberModel,
  type MemberStatus,
  type PortalActivityEvent,
  type PortalSharedUsageReport,
  type PortalUsageReport,
} from '../portalApi'
import { watchPhases, watchTransition } from '../requestWatch'
import { useHashScroll } from '../router'
import { patchURL } from '../urlState'
import { rowKeys } from '../components/rowKeys'

interface PortalOverviewViewProps {
  status: MemberStatus
  search?: string
  hash?: string
  nowMs: number
  previewMode?: boolean
  onRefresh?: () => Promise<void>
  onNotify?: (kind: 'ok' | 'info' | 'err', message: string) => void
  onNavigate: (to: string, replace?: boolean) => void
}

type AnyActivityEvent = ActivityEvent | PortalActivityEvent
type AnyUsageReport = UsageReport | PortalUsageReport
type AnySharedReport = SharedUsageReport | PortalSharedUsageReport

type StatusFilter = 'all' | 'enabled' | 'loaded' | 'disabled'
type CapFilter = '' | 'tools' | 'vision' | 'reasoning'

function accessLabel(
  access: MemberStatus['me']['access'],
  hasExhaustedBudget: boolean,
): { label: string; tone: string } {
  switch (access) {
    case 'waiting':
      return { label: 'On hold', tone: 'warn' }
    case 'paused':
      return { label: 'Paused', tone: 'fail' }
    case 'low':
    case 'high':
    case 'top':
    case 'exclusive':
      return hasExhaustedBudget
        ? { label: 'Budget exhausted', tone: 'warn' }
        : { label: accessLevelLabel(access), tone: accessLevelTone(access) }
    default:
      return hasExhaustedBudget
        ? { label: 'Budget exhausted', tone: 'warn' }
        : { label: 'Available', tone: 'ok' }
  }
}

function formatContextCompact(tokens?: number): string {
  if (!tokens || tokens <= 0) {
    return ''
  }
  if (tokens >= 1_000_000) {
    return `${(tokens / 1_000_000).toFixed(tokens % 1_000_000 === 0 ? 0 : 1)}M`
  }
  if (tokens >= 1000) {
    return `${Math.round(tokens / 1000)}K`
  }
  return String(tokens)
}

function eventStatusTone(ev: AnyActivityEvent): string {
  if (ev.denied) {
    return 'warn'
  }
  if (ev.status >= 200 && ev.status < 300) {
    return 'ok'
  }
  return 'fail'
}

export function PortalOverviewView({
  status,
  search: routeSearch = '',
  hash = '',
  nowMs,
  previewMode = false,
  onRefresh,
  onNotify,
  onNavigate,
}: PortalOverviewViewProps) {
  const urlParams = useMemo(() => new URLSearchParams(routeSearch), [routeSearch])
  const urlQuery = urlParams.get('q') ?? ''
  const rawStatus = urlParams.get('status')
  const statusFilter: StatusFilter =
    rawStatus === 'enabled' || rawStatus === 'loaded' || rawStatus === 'disabled' ? rawStatus : 'all'
  const kindFilter = urlParams.get('kind') ?? ''
  const rawCap = urlParams.get('cap')
  const capFilter: CapFilter =
    rawCap === 'tools' || rawCap === 'vision' || rawCap === 'reasoning' ? rawCap : ''
  const upstreamFilter = urlParams.get('upstream') ?? ''
  const selectedModelId = urlParams.get('model') || null
  const selectedModel = selectedModelId ? status.models.find((m) => m.id === selectedModelId) ?? null : null

  const [search, setSearch] = useState(urlQuery)
  const [confirmCancelId, setConfirmCancelId] = useState<number | null>(null)
  const [cancelingId, setCancelingId] = useState<number | null>(null)
  const [watched, setWatched] = useState<ReadonlySet<number>>(new Set())
  const prevPhases = useRef(new Map<number, 'queued' | 'running'>())
  const [recentEvents, setRecentEvents] = useState<AnyActivityEvent[]>([])
  const [recentTotal, setRecentTotal] = useState(0)
  const [myUsage7d, setMyUsage7d] = useState<AnyUsageReport | null>(null)
  const [shared7d, setShared7d] = useState<AnySharedReport | null>(null)

  useHashScroll(hash)

  useEffect(() => {
    setSearch(urlQuery)
  }, [urlQuery])

  const setStatusFilter = (next: StatusFilter) => {
    onNavigate(patchURL('/', routeSearch, { status: next === 'all' ? null : next }, hash), true)
  }

  const setKindFilter = (nextOrFn: string | ((prev: string) => string)) => {
    const next = typeof nextOrFn === 'function' ? nextOrFn(kindFilter) : nextOrFn
    onNavigate(patchURL('/', routeSearch, { kind: next || null }, hash), true)
  }

  const setCapFilter = (nextOrFn: CapFilter | ((prev: CapFilter) => CapFilter)) => {
    const next = typeof nextOrFn === 'function' ? nextOrFn(capFilter) : nextOrFn
    onNavigate(patchURL('/', routeSearch, { cap: next || null }, hash), true)
  }

  const setUpstreamFilter = (next: string) => {
    onNavigate(patchURL('/', routeSearch, { upstream: next || null }, hash), true)
  }

  const setSelectedModel = (m: MemberModel | null, replace = false) => {
    onNavigate(patchURL('/', routeSearch, { model: m?.id ?? null }, hash), replace)
  }

  const queue = status.queue ?? []
  const runningIds = useMemo(() => status.requests.map((r) => r.id), [status.requests])
  const queuedIds = useMemo(() => queue.map((q) => q.id), [queue])
  const modelById = useMemo(() => {
    const map = new Map<number, string>()
    for (const r of status.requests) map.set(r.id, r.model)
    for (const q of queue) map.set(q.id, q.model)
    return map
  }, [status.requests, queue])

  const notifyWatch = (title: string, body: string) => {
    onNotify?.('info', title)
    if (typeof Notification !== 'undefined' && Notification.permission === 'granted') {
      new Notification(title, { body })
    }
  }

  const toggleWatch = (id: number) => {
    if (typeof Notification !== 'undefined' && Notification.permission === 'default') {
      void Notification.requestPermission()
    }
    setWatched((prev) => {
      const next = new Set(prev)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  }

  useEffect(() => {
    if (watched.size === 0) {
      prevPhases.current = new Map()
      return
    }
    const transition = watchTransition(prevPhases.current, queuedIds, runningIds)
    prevPhases.current = watchPhases(watched, queuedIds, runningIds)
    if (transition.started.length === 0 && transition.finished.length === 0 && transition.dropped.length === 0) {
      return
    }
    for (const id of transition.started) {
      notifyWatch('Request started', modelById.get(id) ?? `Request ${id}`)
    }
    for (const id of [...transition.finished, ...transition.dropped]) {
      // Only notify from a confirmed activity response, never from
      // disappearance alone: a failed lookup may mean the retention
      // window passed, not that the request ended.
      void getMyActivity(id)
        .then((ev) => {
          if (transition.finished.includes(id)) {
            notifyWatch(ev.status >= 400 ? 'Request failed' : 'Request finished', `${ev.model} (${ev.status})`)
          } else {
            notifyWatch('Request left the queue', `${ev.model}: ${ev.reason ?? 'no longer waiting'}`)
          }
        })
        .catch(() => {})
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [watched, queuedIds, runningIds])
  const showUpstreamCol = (status.upstreams?.length ?? 0) > 1
  const badge = accessLabel(status.me.access, Boolean(exhaustedBudgetSummary(status.me.budgets)))
  const scoreRanges = useMemo(() => computeScoreRanges(status.models), [status.models])
  const enabledModels = useMemo(() => status.models.filter((m) => m.enabled), [status.models])
  const disabledCount = status.models.length - enabledModels.length
  const adminOnlyCount = useMemo(
    () => status.models.filter((m) => m.enabled && m.admin_only).length,
    [status.models],
  )
  const loadedModels = useMemo(
    () => enabledModels.filter((m) => m.runtime?.state === 'loaded'),
    [enabledModels],
  )
  const availableKinds = useMemo(() => {
    const set = new Set<string>()
    for (const m of status.models) {
      if (m.kind) {
        set.add(m.kind)
      }
    }
    return Array.from(set)
  }, [status.models])

  useEffect(() => {
    let active = true
    let ctrl = new AbortController()
    const userId = status.me.id

    const load = () => {
      if (document.hidden) {
        return
      }
      ctrl.abort()
      ctrl = new AbortController()

      const recentPromise: Promise<{ events: AnyActivityEvent[]; matched: number }> = previewMode
        ? listActivity({ user: userId, limit: 8, sort: 'newest', portal_view: true }, ctrl.signal)
        : listMyActivity({ limit: 8, sort: 'newest' }, ctrl.signal)

      recentPromise
        .then((page) => {
          if (active) {
            setRecentEvents(page.events)
            setRecentTotal(page.matched)
          }
        })
        .catch(() => {})

      const sharedPromise: Promise<AnySharedReport> = previewMode
        ? getSharedUsage('7d', userId, ctrl.signal)
        : getPortalSharedUsage('7d', ctrl.signal)

      sharedPromise
        .then((rep) => {
          if (active) {
            setShared7d(rep)
          }
        })
        .catch(() => {})
    }

    load()
    const timer = window.setInterval(load, 60_000)
    document.addEventListener('visibilitychange', load)

    return () => {
      active = false
      window.clearInterval(timer)
      document.removeEventListener('visibilitychange', load)
      ctrl.abort()
    }
  }, [previewMode, status.me.id])

  useEffect(() => {
    if (!selectedModelId) {
      return
    }
    let active = true
    const ctrl = new AbortController()
    const userId = status.me.id
    const usagePromise: Promise<AnyUsageReport> = previewMode
      ? getUsage({ range: '7d', group_by: 'model', user: userId }, ctrl.signal)
      : getMyUsage({ range: '7d', group_by: 'model' }, ctrl.signal)

    usagePromise
      .then((rep) => {
        if (active) {
          setMyUsage7d(rep)
        }
      })
      .catch(() => {})

    return () => {
      active = false
      ctrl.abort()
    }
  }, [selectedModelId, previewMode, status.me.id])

  const myModelPerf = useMemo(() => {
    const map = new Map<string, ModelPerfSummary>()
    for (const m of myUsage7d?.models ?? []) {
      map.set(m.model, m)
    }
    return map
  }, [myUsage7d])

  const serverModelPerf = useMemo(() => {
    const map = new Map<string, ModelPerfSummary>()
    for (const m of shared7d?.models ?? []) {
      map.set(m.model, m)
    }
    return map
  }, [shared7d])

  const filteredModels = useMemo(() => {
    const q = search.trim().toLowerCase()
    return status.models.filter((m) => {
      if (statusFilter === 'enabled' && !m.enabled) return false
      if (statusFilter === 'disabled' && m.enabled) return false
      if (statusFilter === 'loaded' && (!m.enabled || m.runtime?.state !== 'loaded')) return false
      if (kindFilter && m.kind !== kindFilter) return false
      if (capFilter && !m.capabilities?.[capFilter]) return false
      if (upstreamFilter) {
        const matchesPrimary = (m.upstream ?? 'default') === upstreamFilter
        const matchesList = (m.upstreams ?? []).includes(upstreamFilter)
        if (!matchesPrimary && !matchesList) return false
      }
      if (!q) return true
      if (m.id.toLowerCase().includes(q)) return true
      if (m.kind?.toLowerCase().includes(q)) return true
      if (!m.enabled && ('disabled'.includes(q) || 'admin'.includes(q))) return true
      if (m.admin_only && 'admin'.includes(q)) return true
      return Boolean(m.tags?.some((t) => t.toLowerCase().includes(q)))
    })
  }, [status.models, search, statusFilter, kindFilter, capFilter, upstreamFilter])

  const handleCancelMyRequest = async (id: number) => {
    if (previewMode) {
      return
    }
    setCancelingId(id)
    try {
      await cancelMyRequest(id)
      setConfirmCancelId(null)
      onNotify?.('info', 'Request canceled')
      if (onRefresh) {
        await onRefresh()
      }
    } catch (err: unknown) {
      onNotify?.('err', err instanceof Error ? err.message : String(err))
    } finally {
      setCancelingId(null)
    }
  }

  const watchButton = ({ id, model, client }: { id: number; model: string; client: string }) => {
    const isWatched = watched.has(id)
    return (
      <button
        type="button"
        className={`btn sm${isWatched ? ' active' : ''}`}
        aria-pressed={isWatched}
        aria-label={isWatched ? `Stop watching the request of ${client} for ${model}` : `Watch the request of ${client} for ${model}`}
        title={isWatched ? 'Stop watching this request' : 'Notify me when this request starts or finishes'}
        onClick={() => toggleWatch(id)}
      >
        🔔
      </button>
    )
  }

  const cancelButtons = ({ id, model, client }: { id: number; model: string; client: string }) =>
    confirmCancelId === id ? (
      <div class="row-actions">
        <button
          type="button"
          class="btn sm danger"
          disabled={cancelingId === id}
          aria-label={`Confirm: cancel the request of ${client} for ${model}`}
          onClick={() => void handleCancelMyRequest(id)}
        >
          {cancelingId === id ? 'Stopping...' : 'Confirm'}
        </button>
        <button type="button" class="btn sm" onClick={() => setConfirmCancelId(null)}>
          Keep
        </button>
      </div>
    ) : (
      <button
        type="button"
        class="btn sm danger"
        aria-label={`Cancel the request of ${client} for ${model}`}
        onClick={() => setConfirmCancelId(id)}
      >
        Cancel
      </button>
    )

  return (
    <div>
      <div class="kpi-grid cols-4">
        <div class="kpi-card">
          <div class="kpi-label">
            My Access
            <InfoTip
              text="Whether your requests can start now. It depends on maintenance, exclusive access of another user, and pauses of your account."
              label="About my access"
            />
          </div>
          <div class="kpi-value">
            <span class={`badge ${badge.tone}`}>{badge.label}</span>
          </div>
          <div class="kpi-sub">
            {queue.length > 0
              ? `${queue.length} of your requests ${queue.length === 1 ? 'is' : 'are'} waiting`
              : status.maintenance.enabled || status.me.access === 'waiting' || status.me.access === 'paused'
                ? 'New requests cannot start'
                : status.access_level
                  ? 'Level set by an admin'
                  : 'Users share the server equally'}
          </div>
        </div>

        <div class="kpi-card">
          <div class="kpi-label">
            Session Requests
            <InfoTip
              text="Requests you have sent since kapi started. Switch to Usage & Team for retained multi-day totals."
              label="About session requests"
            />
          </div>
          <div class="kpi-value num">{status.me.session_requests}</div>
          <div class="kpi-sub num">{formatTokens(status.me.session_tokens)} tokens</div>
        </div>

        <div class="kpi-card">
          <div class="kpi-label">
            Available Models
            <InfoTip
              text="Models currently enabled for your account across all connected upstreams."
              label="About available models"
            />
          </div>
          <div class="kpi-value num">{enabledModels.length}</div>
          <div class="kpi-sub">
            {(() => {
              const parts: string[] = []
              const allKnown =
                enabledModels.length > 0 && enabledModels.every((m) => Boolean(m.runtime))
              if (allKnown) {
                parts.push(`${loadedModels.length} loaded`)
              }
              if (disabledCount > 0) {
                parts.push(`${disabledCount} disabled`)
              } else if (adminOnlyCount > 0) {
                parts.push(`${adminOnlyCount} admin only`)
              }
              return parts.length > 0 ? `${parts.join(' · ')} · ` : ''
            })()}
            <a
              href={appURL('/usage')}
              onClick={(e) => {
                e.preventDefault()
                onNavigate('/usage')
              }}
            >
              View Usage &amp; Team
            </a>
          </div>
        </div>

        <div class="kpi-card">
          <div class="kpi-label">
            Active Now
            <InfoTip
              text="Users currently running inference on the shared hardware."
              label="About active users"
            />
          </div>
          <div class="kpi-value num">
            {status.active_users.length}
            {status.concurrency.in_flight > 0 && (
              <span class="live-pulse-dot inline" aria-hidden="true" />
            )}
          </div>
          <div class="kpi-sub">
            {status.active_users.length > 0 ? status.active_users.join(', ') : 'Server idle'}
          </div>
        </div>
      </div>

      {showUpstreamCol && status.upstreams && (
        <div class="upstream-health-strip" aria-label="Upstream health">
          {status.upstreams.map((u) => {
            const label = u.name || u.id || 'default'
            return (
              <div key={u.id ?? label} class="upstream-health-pill">
                <span class={`dot ${u.healthy ? 'ok' : 'fail'}`} aria-hidden="true" />
                <span class="cell-main">{label}</span>
                <span class="muted num">
                  {u.model_count ?? 0} {(u.model_count ?? 0) === 1 ? 'model' : 'models'}
                </span>
                {u.checked_at && (
                  <span class="muted num">{formatAge(u.checked_at, nowMs)}</span>
                )}
              </div>
            )
          })}
        </div>
      )}

      <section id="my-requests" class="panel">
        <div class="panel-head">
          <h2 class="panel-title">
            My Requests
            <span class="tab-count num">{status.requests.length}</span>
            {queue.length > 0 && <span class="tab-count warn num">{queue.length} waiting</span>}
          </h2>
          <button type="button" class="btn sm" onClick={() => onNavigate('/activity')}>
            My Activity
          </button>
        </div>
        {status.requests.length + queue.length === 0 ? (
          <div class="empty-state">No requests from your account are running or waiting.</div>
        ) : (
          <div class="table-wrap">
            <table class="data table-fixed my-requests">
              <colgroup>
                <col />
                <col style={{ width: '18%' }} />
                <col style={{ width: '220px' }} />
                <col style={{ width: '136px' }} />
                {!previewMode && <col style={{ width: '150px' }} />}
              </colgroup>
              <thead>
                <tr>
                  <th>Model</th>
                  <th>Client</th>
                  <th>Progress</th>
                  <th class="right">Elapsed</th>
                  {!previewMode && <th class="right">Action</th>}
                </tr>
              </thead>
              <tbody>
                {status.requests.map((req) => {
                  const elapsed = Math.max(0, nowMs - Date.parse(req.started_at))
                  const firstMs = req.first_token_at ? Date.parse(req.first_token_at) : 0
                  const streamed = req.streamed_tokens ?? 0
                  const isStreaming = firstMs > 0 || streamed > 0
                  return (
                    <tr key={req.id}>
                      <td class="mono cell-ellipsis" title={req.model}>{req.model}</td>
                      <td class="mono muted cell-ellipsis">{req.client}</td>
                      <td>
                        <span class="live-stage num">
                          <span
                            class={`live-pulse-dot ${isStreaming ? 'streaming' : 'waiting'}`}
                            aria-hidden="true"
                          />
                          {isStreaming ? (
                            <>
                              <span class="ok">Streaming</span>
                              {streamed > 0 && (
                                <>
                                  <span class="muted">
                                    · {streamed.toLocaleString()} chunks
                                  </span>
                                  <InfoTip
                                    text="SSE output chunks received so far. Depending on the backend and speculative decoding, one chunk is roughly 1 to 4 tokens. Exact token counts are reported when the stream finishes."
                                    label="About streamed chunks"
                                  />
                                </>
                              )}
                            </>
                          ) : (
                            <span class="warn">In progress</span>
                          )}
                        </span>
                      </td>
                      <td class="right mono num">{formatElapsedMs(elapsed)}</td>
                      {!previewMode && <td class="right">{watchButton(req)}{cancelButtons(req)}</td>}
                    </tr>
                  )
                })}
                {queue.map((q) => (
                  <tr key={q.id} class="queued-row">
                    <td class="mono cell-ellipsis" title={q.model}>{q.model}</td>
                    <td class="mono muted cell-ellipsis">{q.client}</td>
                    <td>
                      <span class="live-stage num">
                        <span class="live-pulse-dot queued" aria-hidden="true" />
                        <span class="muted">{waitReasonLabel(q.reason)}</span>
                        <InfoTip text={waitReasonDescription(q.reason, true)} label="About the wait" />
                      </span>
                    </td>
                    <td class="right mono num muted">
                      {formatElapsedMs(Math.max(0, nowMs - Date.parse(q.queued_at)))} /{' '}
                      {formatElapsedMs(Date.parse(q.timeout_at) - Date.parse(q.queued_at))}
                    </td>
                    {!previewMode && <td class="right">{watchButton(q)}{cancelButtons(q)}</td>}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>

      <UsageLimitsCard budgets={status.me.budgets} nowMs={nowMs} />

      <OverviewPulse
        mode={previewMode ? 'preview' : 'portal'}
        previewUserId={previewMode ? status.me.id : undefined}
        compact
        onNavigate={onNavigate}
      />

      {loadedModels.length > 0 && (
        <section class="panel" aria-label="Warm models ready now">
          <div class="panel-head">
            <h2 class="panel-title">
              Ready Right Now
              <span class="tab-count num">{loadedModels.length}</span>
              <InfoTip
                text="Enabled models currently resident in upstream RAM for the fastest first token."
                label="About ready right now"
              />
            </h2>
            <span class="muted">Resident in RAM</span>
          </div>
          <div class="warm-strip">
            {loadedModels.map((m) => {
              const perf = serverModelPerf.get(m.id)
              return (
                <button
                  key={m.id}
                  type="button"
                  class="warm-chip"
                  onClick={() => setSelectedModel(m)}
                  title="Inspect model details and performance"
                >
                  <span class="dot ok" aria-hidden="true" />
                  <span class="mono">{m.id}</span>
                  {m.scores?.overall !== undefined && (
                    <span class={`pill ${scoreTone(m.scores.overall, scoreRanges.overall)} num`}>
                      {m.scores.overall}
                    </span>
                  )}
                  {perf && perf.decode_tps > 0 && (
                    <span class="muted num">{perf.decode_tps.toFixed(0)} tok/s</span>
                  )}
                </button>
              )
            })}
          </div>
        </section>
      )}

      <section id="models" class="panel">
        <div class="panel-head">
          <h2 class="panel-title">
            Available Models
            <span class="tab-count num">{filteredModels.length}</span>
          </h2>
          <div class="toolbar-group">
            {(showUpstreamCol || upstreamFilter) && (
              <select
                id="portal-model-upstream"
                class="select sm"
                aria-label="Filter by upstream"
                value={upstreamFilter}
                onChange={(e) => setUpstreamFilter((e.currentTarget as HTMLSelectElement).value)}
              >
                <option value="">All upstreams</option>
                {(status.upstreams ?? []).map((u) => {
                  const id = u.id ?? 'default'
                  return (
                    <option key={id} value={id}>
                      {u.name || id}
                    </option>
                  )
                })}
              </select>
            )}
            <input
              id="portal-model-search"
              name="model_search"
              type="search"
              class="input sm"
              aria-label="Filter models or tags"
              placeholder="Filter models or tags..."
              value={search}
              onInput={(e) => {
                const val = (e.currentTarget as HTMLInputElement).value
                setSearch(val)
                onNavigate(patchURL('/', routeSearch, { q: val || null }, hash), true)
              }}
            />
            <button type="button" class="btn sm" onClick={() => onNavigate('/connect')}>
              Connect a client
            </button>
          </div>
        </div>
        <div class="filter-chip-bar" role="toolbar" aria-label="Model filters">
          <div class="seg-group">
            <button
              type="button"
              class={`seg${statusFilter === 'all' ? ' active' : ''}`}
              onClick={() => setStatusFilter('all')}
            >
              All ({status.models.length})
            </button>
            <button
              type="button"
              class={`seg${statusFilter === 'enabled' ? ' active' : ''}`}
              onClick={() => setStatusFilter('enabled')}
            >
              Enabled ({enabledModels.length})
            </button>
            {(loadedModels.length > 0 || statusFilter === 'loaded') && (
              <button
                type="button"
                class={`seg${statusFilter === 'loaded' ? ' active' : ''}`}
                onClick={() => setStatusFilter('loaded')}
              >
                Loaded ({loadedModels.length})
              </button>
            )}
            {(disabledCount > 0 || statusFilter === 'disabled') && (
              <button
                type="button"
                class={`seg${statusFilter === 'disabled' ? ' active' : ''}`}
                onClick={() => setStatusFilter('disabled')}
              >
                Disabled ({disabledCount})
              </button>
            )}
          </div>
          {availableKinds.length > 1 && (
            <div class="pill-list">
              {availableKinds.map((k) => (
                <button
                  key={k}
                  type="button"
                  class={`chip-btn${kindFilter === k ? ' active' : ''}`}
                  onClick={() => setKindFilter((prev) => (prev === k ? '' : k))}
                >
                  {k}
                </button>
              ))}
            </div>
          )}
          <div class="pill-list">
            {(['tools', 'vision', 'reasoning'] as const).map((cap) => (
              <button
                key={cap}
                type="button"
                class={`chip-btn${capFilter === cap ? ' active' : ''}`}
                onClick={() => setCapFilter((prev) => (prev === cap ? '' : cap))}
              >
                {cap}
              </button>
            ))}
          </div>
        </div>
        {filteredModels.length === 0 ? (
          <div class="empty-state">No models match your filter.</div>
        ) : (
          <div class="table-wrap">
            <table class="data">
              <thead>
                <tr>
                  <th>Model</th>
                  <th>Kind</th>
                  {showUpstreamCol && <th>Upstream</th>}
                  <th>Specs &amp; Tags</th>
                  <th class="right">Scores</th>
                </tr>
              </thead>
              <tbody>
                {filteredModels.map((m) => {
                  const ctxLabel = formatContextCompact(m.context_window)
                  const caps: string[] = []
                  if (m.capabilities?.tools) caps.push('tools')
                  if (m.capabilities?.vision) caps.push('vision')
                  if (m.capabilities?.reasoning) caps.push('reasoning')
                  return (
                    <tr
                      key={m.id}
                      class={`clickable${m.enabled ? '' : ' row-disabled'}`}
                      {...rowKeys}
                      onClick={() => setSelectedModel(m)}
                    >
                      <td>
                        <div class="model-cell">
                          {m.url ? (
                            <a
                              href={m.url}
                              target="_blank"
                              rel="noopener noreferrer"
                              class={m.enabled ? 'mono' : 'mono muted'}
                              onClick={(e) => e.stopPropagation()}
                            >
                              {m.id}
                            </a>
                          ) : (
                            <span class={m.enabled ? 'mono' : 'mono muted'}>{m.id}</span>
                          )}
                          {!m.enabled && (
                            <>
                              <span class="pill">
                                {m.disabled_since
                                  ? `Turned off · ${formatAge(m.disabled_since, nowMs)}`
                                  : 'Turned off'}
                              </span>
                              <InfoTip
                                text={
                                  m.disabled_since
                                    ? `Turned off for members by the administrator (since ${formatTimestamp(m.disabled_since)}).`
                                    : 'Turned off for members by the administrator.'
                                }
                                label="Model turned off for members"
                              />
                            </>
                          )}
                          {m.enabled && m.admin_only && (
                            <>
                              <span class="pill purple">Admin only</span>
                              <InfoTip
                                text={
                                  m.disabled_since
                                    ? `Turned off for members ${formatAge(m.disabled_since, nowMs)} (${formatTimestamp(m.disabled_since)}). Available to your account because you are an admin.`
                                    : 'Turned off for members. Available to your account because you are an admin.'
                                }
                                label="Admin only model"
                              />
                            </>
                          )}
                          <ModelRuntimeBadge runtime={m.runtime} />
                        </div>
                      </td>
                      <td>
                        <KindPill kind={m.kind} />
                      </td>
                      {showUpstreamCol && (
                        <td class="mono muted" title={m.upstream || undefined}>
                          {upstreamDisplayName(m.upstream, status.upstreams)}
                        </td>
                      )}
                      <td>
                        {ctxLabel || caps.length > 0 || (m.tags && m.tags.length > 0) ? (
                          <div class="pill-list">
                            {ctxLabel && <span class="pill num">{ctxLabel} ctx</span>}
                            {caps.map((c) => (
                              <span key={c} class="pill info">
                                {c}
                              </span>
                            ))}
                            {(m.tags ?? [])
                              .filter((tag) => !caps.includes(tag.toLowerCase()))
                              .map((tag) => (
                                <span key={tag} class="pill">
                                  {tag}
                                </span>
                              ))}
                          </div>
                        ) : (
                          <span class="muted">-</span>
                        )}
                      </td>
                      <td class="right" title={m.scores ? scoreTooltip(m.scores) : undefined}>
                        {m.scores ? (
                          m.scores.url ? (
                            <a
                              class="pill-list right scores"
                              href={m.scores.url}
                              target="_blank"
                              rel="noopener noreferrer"
                              onClick={(e) => e.stopPropagation()}
                            >
                              {m.scores.overall !== undefined && (
                                <span
                                  class={`pill ${scoreTone(m.scores.overall, scoreRanges.overall)} num`}
                                >
                                  {m.scores.overall}
                                </span>
                              )}
                              {m.scores.coding !== undefined && (
                                <span
                                  class={`pill ${scoreTone(m.scores.coding, scoreRanges.coding)} num`}
                                >
                                  C {m.scores.coding}
                                </span>
                              )}
                              {m.scores.general !== undefined && (
                                <span
                                  class={`pill ${scoreTone(m.scores.general, scoreRanges.general)} num`}
                                >
                                  G {m.scores.general}
                                </span>
                              )}
                            </a>
                          ) : (
                            <div class="pill-list right scores">
                              {m.scores.overall !== undefined && (
                                <span
                                  class={`pill ${scoreTone(m.scores.overall, scoreRanges.overall)} num`}
                                >
                                  {m.scores.overall}
                                </span>
                              )}
                              {m.scores.coding !== undefined && (
                                <span
                                  class={`pill ${scoreTone(m.scores.coding, scoreRanges.coding)} num`}
                                >
                                  C {m.scores.coding}
                                </span>
                              )}
                              {m.scores.general !== undefined && (
                                <span
                                  class={`pill ${scoreTone(m.scores.general, scoreRanges.general)} num`}
                                >
                                  G {m.scores.general}
                                </span>
                              )}
                            </div>
                          )
                        ) : (
                          <span class="muted">-</span>
                        )}
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </section>

      <section id="recent-activity" class="panel" aria-label="My recent activity">
        <div class="panel-head">
          <h2 class="panel-title">
            My Recent Activity
            <span class="tab-count num">{recentTotal}</span>
          </h2>
          <a
            href={appURL('/activity')}
            class="btn sm"
            onClick={(e) => {
              e.preventDefault()
              onNavigate('/activity')
            }}
          >
            View all activity
          </a>
        </div>
        {recentEvents.length === 0 ? (
          <div class="empty-state">No retained requests yet.</div>
        ) : (
          <div class="table-wrap">
            <table class="data">
              <thead>
                <tr>
                  <th>Time</th>
                  <th>Model</th>
                  <th>Client</th>
                  <th>Result</th>
                  <th class="right">Duration</th>
                  <th class="right">Tokens</th>
                </tr>
              </thead>
              <tbody>
                {recentEvents.map((ev) => (
                  <tr
                    key={ev.id}
                    class="clickable"
                    {...rowKeys}
                    onClick={() => onNavigate(`/activity?id=${ev.id}`)}
                  >
                    <td class="muted num">{formatAge(ev.at, nowMs)}</td>
                    <td class="mono">{ev.model || '-'}</td>
                    <td class="mono muted">{ev.client || '-'}</td>
                    <td>
                      <div class="pill-list">
                        <span class={`badge ${eventStatusTone(ev)} num`}>{ev.status}</span>
                        {ev.reason && <ReasonPill reason={ev.reason} detail={ev.reason_detail} />}
                        {ev.runtime_state === 'unloaded' && <span class="pill warn">Cold</span>}
                      </div>
                    </td>
                    <td class="right mono num">
                      {ev.duration_ms ? formatElapsedMs(ev.duration_ms) : '-'}
                    </td>
                    <td class="right mono num">
                      {ev.input_tokens !== undefined || ev.output_tokens !== undefined
                        ? `${formatTokens(ev.input_tokens ?? 0)} / ${formatTokens(ev.output_tokens ?? 0)}`
                        : '-'}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>

      <ModelDetailDrawer
        model={selectedModel}
        status={status}
        scoreRanges={scoreRanges}
        myStats={selectedModel ? myModelPerf.get(selectedModel.id) : undefined}
        serverStats={selectedModel ? serverModelPerf.get(selectedModel.id) : undefined}
        onClose={() => setSelectedModel(null)}
        onNavigate={onNavigate}
      />
    </div>
  )
}
