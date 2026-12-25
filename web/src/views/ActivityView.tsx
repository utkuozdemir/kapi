import { useCallback, useEffect, useMemo, useRef, useState } from 'preact/hooks'

import {
  APIError,
  getActivity,
  listActivity,
  type ActivityEvent,
  type ActivityPage,
  type ActivityQuery,
  type Status,
} from '../api'
import { computeAnatomySegments } from '../activityAnatomy'
import { Drawer } from '../components/Drawer'
import { InfoTip } from '../components/InfoTip'
import { KindPill } from '../components/KindPill'
import { ReasonPill } from '../components/ReasonPill'
import { exportActivityCSV, exportJSON } from '../exportData'
import {
  denialReasonDescription,
  denialReasonLabel,
  formatAge,
  formatElapsedMs,
  formatTimestamp,
  formatTokens,
  upstreamDisplayName,
} from '../format'
import {
  getMyActivity,
  listMyActivity,
  type MemberStatus,
} from '../portalApi'
import { rowKeys } from '../components/rowKeys'

interface ActivityViewProps {
  status?: Status
  portalStatus?: MemberStatus
  previewMode?: boolean
  search: string
  nowMs: number
  onNavigate: (to: string, replace?: boolean) => void
}

type ResultFilter = 'all' | 'ok' | 'denied' | 'error'
type SortOrder = 'newest' | 'oldest' | 'duration_desc'
type TimeRange = 'all' | '15m' | '1h' | '6h' | '24h'

const TIME_RANGES: { value: TimeRange; label: string; ms: number }[] = [
  { value: 'all', label: 'All retained', ms: 0 },
  { value: '15m', label: '15m', ms: 15 * 60 * 1000 },
  { value: '1h', label: '1h', ms: 60 * 60 * 1000 },
  { value: '6h', label: '6h', ms: 6 * 60 * 60 * 1000 },
  { value: '24h', label: '24h', ms: 24 * 60 * 60 * 1000 },
]

const KIND_OPTIONS = ['chat', 'embedding', 'image', 'audio', 'rerank', 'decision']

const ENDPOINT_OPTIONS = [
  '/v1/chat/completions',
  '/v1/responses',
  '/v1/completions',
  '/v1/embeddings',
  '/v1/messages',
  '/v1/audio/transcriptions',
  '/v1/audio/speech',
  '/v1/rerank',
  '/v1/systemone',
  '/v1/images/generations',
  '/v1/images/edits',
]

const REASON_OPTIONS = [
  'exclusive',
  'paused',
  'maintenance',
  'model_not_found',
  'model_disabled',
  'budget_exceeded',
  'pool_busy',
  'upstream_capacity',
  'upstream_response_too_large',
  'upstream_stream_error',
  'stream_interrupted',
  'request_canceled',
  'client_canceled',
  'upstream_error',
  'upstream_timeout',
  'upstream_account_error',
  'upstream_refused',
  'upstream_rate_limit',
  'request_error',
]

const PAGE_SIZES = [25, 50, 100]
const LIVE_POLL_MS = 3000

interface ParsedFilters {
  user: string
  client: string
  model: string
  kind: string
  endpoint: string
  result: ResultFilter
  reason: string
  range: TimeRange
  since: string
  until: string
  sort: SortOrder
  limit: number
  selectedId: number | null
}

function parseFilters(search: string): ParsedFilters {
  const params = new URLSearchParams(search)
  const rawResult = params.get('result')
  const result: ResultFilter =
    rawResult === 'ok' || rawResult === 'denied' || rawResult === 'error' ? rawResult : 'all'
  const rawSort = params.get('sort')
  const sort: SortOrder =
    rawSort === 'oldest' || rawSort === 'duration_desc' ? rawSort : 'newest'
  const rawRange = params.get('range')
  const range: TimeRange = TIME_RANGES.some((t) => t.value === rawRange) ? (rawRange as TimeRange) : 'all'
  const rawLimit = Number(params.get('limit'))
  const limit = PAGE_SIZES.includes(rawLimit) ? rawLimit : 50
  const rawId = Number(params.get('id'))
  const selectedId = Number.isInteger(rawId) && rawId > 0 ? rawId : null

  return {
    user: params.get('user') ?? '',
    client: params.get('client') ?? '',
    model: params.get('model') ?? '',
    kind: params.get('kind') ?? '',
    endpoint: params.get('endpoint') ?? '',
    result,
    reason: params.get('reason') ?? '',
    range,
    since: params.get('since') ?? '',
    until: params.get('until') ?? '',
    sort,
    limit,
    selectedId,
  }
}

function buildSearch(filters: ParsedFilters): string {
  const params = new URLSearchParams()
  if (filters.user) params.set('user', filters.user)
  if (filters.client) params.set('client', filters.client)
  if (filters.model) params.set('model', filters.model)
  if (filters.kind) params.set('kind', filters.kind)
  if (filters.endpoint) params.set('endpoint', filters.endpoint)
  if (filters.result !== 'all') params.set('result', filters.result)
  if (filters.reason) params.set('reason', filters.reason)
  if (filters.range !== 'all') params.set('range', filters.range)
  if (filters.since) params.set('since', filters.since)
  if (filters.until) params.set('until', filters.until)
  if (filters.sort !== 'newest') params.set('sort', filters.sort)
  if (filters.limit !== 50) params.set('limit', String(filters.limit))
  if (filters.selectedId !== null) params.set('id', String(filters.selectedId))
  const qs = params.toString()
  return qs ? `?${qs}` : ''
}

function eventStatusTone(ev: ActivityEvent): 'ok' | 'warn' | 'fail' {
  if (ev.denied) {
    return 'warn'
  }
  if (ev.status >= 400) {
    return 'fail'
  }
  return 'ok'
}

export function ActivityView({ status, portalStatus, previewMode = false, search, nowMs, onNavigate }: ActivityViewProps) {
  const isPortal = Boolean(portalStatus)
  const portalUserId = portalStatus?.me.id ?? ''
  const upstreams = portalStatus?.upstreams ?? status?.upstreams
  const availableModels = portalStatus ? portalStatus.models : (status?.models ?? [])
  const filters = useMemo(() => parseFilters(search), [search])
  const [page, setPage] = useState<ActivityPage | null>(null)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [live, setLive] = useState(true)
  const [newCount, setNewCount] = useState(0)
  const [beforeStack, setBeforeStack] = useState<(number | undefined)[]>([undefined])
  const [selectedEvent, setSelectedEvent] = useState<ActivityEvent | null>(null)
  const [detailError, setDetailError] = useState<string | null>(null)
  const [detailLoading, setDetailLoading] = useState(false)
  const reqGenRef = useRef(0)
  const resolvedDetailIdRef = useRef<number | null>(null)
  const nowMsRef = useRef(nowMs)
  nowMsRef.current = nowMs

  const currentBefore = beforeStack[beforeStack.length - 1]
  const isFirstPage = beforeStack.length === 1
  const canAutoLive = live && isFirstPage && filters.sort === 'newest'

  const filterKey = useMemo(
    () =>
      JSON.stringify({
        user: isPortal ? '' : filters.user,
        client: filters.client,
        model: filters.model,
        kind: filters.kind,
        endpoint: filters.endpoint,
        result: filters.result,
        reason: filters.reason,
        range: filters.range,
        since: filters.since,
        until: filters.until,
        sort: filters.sort,
        limit: filters.limit,
      }),
    [filters, isPortal],
  )

  const buildQuery = useCallback(
    (overrides?: Partial<ActivityQuery>): ActivityQuery => {
      const rangeDef = TIME_RANGES.find((t) => t.value === filters.range)
      const since =
        filters.since ||
        (rangeDef && rangeDef.ms > 0 ? new Date(nowMsRef.current - rangeDef.ms).toISOString() : undefined)
      return {
        user: filters.user || undefined,
        client: filters.client || undefined,
        model: filters.model || undefined,
        kind: filters.kind || undefined,
        endpoint: filters.endpoint || undefined,
        result: filters.result,
        reason: filters.reason || undefined,
        since,
        until: filters.until || undefined,
        sort: filters.sort,
        limit: filters.limit,
        before: currentBefore,
        ...overrides,
      }
    },
    [filters, currentBefore],
  )

  const updateFilters = useCallback(
    (patch: Partial<ParsedFilters>, resetPage = true) => {
      const next: ParsedFilters = { ...filters, ...patch }
      if (resetPage) {
        setBeforeStack([undefined])
        setNewCount(0)
      }
      onNavigate(`/activity${buildSearch(next)}`, true)
    },
    [filters, onNavigate],
  )

  const fetchPage = useCallback(
    async (silent = false) => {
      const gen = ++reqGenRef.current
      if (!silent) {
        setLoading(true)
      }
      try {
        const q = buildQuery()
        const { user: _ignoredUser, ...portalQ } = q
        const res = isPortal
          ? previewMode
            ? await listActivity({ ...portalQ, user: portalUserId, portal_view: true })
            : await listMyActivity(portalQ)
          : await listActivity(q)
        if (gen !== reqGenRef.current) {
          return
        }
        setPage(res)
        setError(null)
        if (isFirstPage) {
          setNewCount(0)
        }
      } catch (err: unknown) {
        if (gen !== reqGenRef.current) {
          return
        }
        setError(err instanceof Error ? err.message : String(err))
      } finally {
        if (gen === reqGenRef.current) {
          setLoading(false)
        }
      }
    },
    [buildQuery, isFirstPage, isPortal, previewMode, portalUserId],
  )

  // Reset pagination whenever filters change.
  const prevFilterKeyRef = useRef(filterKey)
  useEffect(() => {
    if (prevFilterKeyRef.current !== filterKey) {
      prevFilterKeyRef.current = filterKey
      setBeforeStack([undefined])
      setNewCount(0)
    }
  }, [filterKey])

  // Fetch when filters or page cursor change.
  useEffect(() => {
    void fetchPage(false)
  }, [filterKey, currentBefore]) // eslint-disable-line react-hooks/exhaustive-deps

  // Live polling or non-disruptive new-event probe when scrolled or drawer open.
  useEffect(() => {
    if (!canAutoLive) {
      return
    }

    const id = window.setInterval(() => {
      if (document.hidden) {
        return
      }
      const pausedForUX = filters.selectedId !== null || window.scrollY >= 120
      const topId = page?.events[0]?.id

      if (!pausedForUX) {
        void fetchPage(true)
        return
      }

      if (topId !== undefined) {
        const probeQuery = buildQuery({ after: topId, before: undefined, limit: 100 })
        const { user: _ignoredUser, ...portalProbe } = probeQuery
        const probePromise = isPortal
          ? previewMode
            ? listActivity({ ...portalProbe, user: portalUserId, portal_view: true })
            : listMyActivity(portalProbe)
          : listActivity(probeQuery)
        probePromise
          .then((probe) => {
            if (probe.events.length > 0) {
              setNewCount(probe.events.length)
            }
          })
          .catch(() => {
            // Keep existing badge count on transient errors.
          })
      }
    }, LIVE_POLL_MS)

    return () => window.clearInterval(id)
  }, [canAutoLive, filters.selectedId, page, fetchPage, buildQuery, isPortal, previewMode, portalUserId])

  // Load detail drawer event from current page or GET /api/v1/activity/{id}.
  useEffect(() => {
    if (filters.selectedId === null) {
      resolvedDetailIdRef.current = null
      setSelectedEvent(null)
      setDetailError(null)
      setDetailLoading(false)
      return
    }

    const existing = page?.events.find((ev) => ev.id === filters.selectedId)
    if (existing) {
      resolvedDetailIdRef.current = filters.selectedId
      setSelectedEvent(existing)
      setDetailError(null)
      setDetailLoading(false)
      return
    }

    if (resolvedDetailIdRef.current === filters.selectedId) {
      return
    }
    resolvedDetailIdRef.current = filters.selectedId

    const controller = new AbortController()
    setDetailLoading(true)
    setDetailError(null)
    const detailPromise =
      isPortal && !previewMode
        ? getMyActivity(filters.selectedId, controller.signal)
        : getActivity(filters.selectedId, controller.signal, isPortal && previewMode)
    detailPromise
      .then((ev) => {
        if (isPortal && previewMode && ev.user !== portalUserId) {
          setDetailError(`Event #${filters.selectedId} does not belong to this user.`)
          setSelectedEvent(null)
          return
        }
        setSelectedEvent(ev)
        setDetailError(null)
      })
      .catch((err: unknown) => {
        if (controller.signal.aborted) {
          return
        }
        if (err instanceof APIError && err.status === 404) {
          setDetailError(`Event #${filters.selectedId} is no longer in the retention buffer.`)
        } else {
          setDetailError(err instanceof Error ? err.message : String(err))
        }
        setSelectedEvent(null)
      })
      .finally(() => {
        if (!controller.signal.aborted) {
          setDetailLoading(false)
        }
      })
    return () => {
      controller.abort()
      if (resolvedDetailIdRef.current === filters.selectedId) {
        resolvedDetailIdRef.current = null
      }
      setDetailLoading(false)
    }
  }, [filters.selectedId, page, isPortal, previewMode, portalUserId])

  const activeChips = useMemo(() => {
    const chips: { key: keyof ParsedFilters; label: string; clearValue: string }[] = []
    if (!isPortal && filters.user) chips.push({ key: 'user', label: `user: ${filters.user}`, clearValue: '' })
    if (filters.client) chips.push({ key: 'client', label: `client: ${filters.client}`, clearValue: '' })
    if (filters.model) chips.push({ key: 'model', label: `model: ${filters.model}`, clearValue: '' })
    if (filters.kind) chips.push({ key: 'kind', label: `kind: ${filters.kind}`, clearValue: '' })
    if (filters.endpoint) chips.push({ key: 'endpoint', label: `endpoint: ${filters.endpoint}`, clearValue: '' })
    if (filters.result !== 'all') chips.push({ key: 'result', label: `result: ${filters.result}`, clearValue: 'all' })
    if (filters.reason) chips.push({ key: 'reason', label: `reason: ${filters.reason}`, clearValue: '' })
    if (filters.range !== 'all') chips.push({ key: 'range', label: `range: ${filters.range}`, clearValue: 'all' })
    if (filters.since) chips.push({ key: 'since', label: `since: ${formatTimestamp(filters.since)}`, clearValue: '' })
    if (filters.until) chips.push({ key: 'until', label: `until: ${formatTimestamp(filters.until)}`, clearValue: '' })
    return chips
  }, [filters])

  const clearAllFilters = () => {
    updateFilters({
      user: '',
      client: '',
      model: '',
      kind: '',
      endpoint: '',
      result: 'all',
      reason: '',
      range: 'all',
      since: '',
      until: '',
    })
  }

  const jumpToLatest = () => {
    setBeforeStack([undefined])
    setNewCount(0)
    window.scrollTo({ top: 0, behavior: 'smooth' })
    void fetchPage(false)
  }

  const canGoOlder = Boolean(page?.next_before && filters.sort === 'newest')
  const canGoNewer = beforeStack.length > 1

  const coverageText = page
    ? `Showing ${page.events.length} of ${page.matched} matched (${page.total} retained${
        page.capacity > 0 ? ` / ${page.capacity} capacity` : ''
      }${page.oldest_at ? `, oldest ${formatAge(page.oldest_at, nowMs)}` : ''})`
    : ''

  return (
    <div>
      <div class="toolbar">
        <div class="toolbar-group">
          <div class="seg" role="group" aria-label="Result filter">
            {(['all', 'ok', 'denied', 'error'] as ResultFilter[]).map((r) => (
              <button
                key={r}
                type="button"
                aria-pressed={filters.result === r}
                onClick={() => updateFilters({ result: r })}
              >
                {r === 'all' ? 'All' : r === 'ok' ? 'OK' : r === 'denied' ? 'Denied' : 'Error'}
              </button>
            ))}
          </div>

          <select
            id="act-range"
            class="select sm"
            aria-label="Time range"
            value={filters.range}
            onChange={(e) =>
              updateFilters({
                range: (e.currentTarget as HTMLSelectElement).value as TimeRange,
                since: '',
                until: '',
              })
            }
          >
            {TIME_RANGES.map((opt) => (
              <option key={opt.value} value={opt.value}>
                {opt.label}
              </option>
            ))}
          </select>

          {!isPortal && status && (
            <select
              id="act-user"
              class="select sm"
              aria-label="Filter by user"
              value={filters.user}
              onChange={(e) => updateFilters({ user: (e.currentTarget as HTMLSelectElement).value })}
            >
              <option value="">All users</option>
              {status.users.map((u) => (
                <option key={u.id} value={u.id}>
                  {u.name}
                </option>
              ))}
            </select>
          )}

          {isPortal && portalStatus && portalStatus.me.clients.length > 0 ? (
            <select
              id="act-client"
              class="select sm"
              aria-label="Filter by client"
              value={filters.client}
              onChange={(e) => updateFilters({ client: (e.currentTarget as HTMLSelectElement).value })}
            >
              <option value="">All clients</option>
              {filters.client && !portalStatus.me.clients.some((c) => c.id === filters.client) && (
                <option value={filters.client}>{filters.client}</option>
              )}
              {portalStatus.me.clients.map((c) => (
                <option key={c.id} value={c.id}>
                  {c.key ? `${c.key.name} (${c.id})` : c.id}
                </option>
              ))}
            </select>
          ) : (
            <input
              id="act-client"
              type="search"
              class="input sm"
              placeholder="Client..."
              style={{ width: '120px' }}
              value={filters.client}
              onInput={(e) => updateFilters({ client: (e.currentTarget as HTMLInputElement).value })}
            />
          )}

          <select
            id="act-model"
            class="select sm"
            aria-label="Filter by model"
            style={{ maxWidth: '210px' }}
            value={filters.model}
            onChange={(e) => updateFilters({ model: (e.currentTarget as HTMLSelectElement).value })}
          >
            <option value="">All models</option>
            {filters.model && !availableModels.some((m) => m.id === filters.model) && (
              <option value={filters.model}>{filters.model}</option>
            )}
            {availableModels.map((m) => (
              <option key={m.id} value={m.id}>
                {m.id}
              </option>
            ))}
          </select>

          <select
            id="act-kind"
            class="select sm"
            aria-label="Filter by model kind"
            value={filters.kind}
            onChange={(e) => updateFilters({ kind: (e.currentTarget as HTMLSelectElement).value })}
          >
            <option value="">All kinds</option>
            {KIND_OPTIONS.map((k) => (
              <option key={k} value={k}>
                {k}
              </option>
            ))}
          </select>

          <select
            id="act-endpoint"
            class="select sm"
            aria-label="Filter by endpoint"
            style={{ maxWidth: '170px' }}
            value={filters.endpoint}
            onChange={(e) => updateFilters({ endpoint: (e.currentTarget as HTMLSelectElement).value })}
          >
            <option value="">All endpoints</option>
            {ENDPOINT_OPTIONS.map((ep) => (
              <option key={ep} value={ep}>
                {ep}
              </option>
            ))}
          </select>

          <select
            id="act-reason"
            class="select sm"
            aria-label="Filter by reason"
            value={filters.reason}
            onChange={(e) => updateFilters({ reason: (e.currentTarget as HTMLSelectElement).value })}
          >
            <option value="">All reasons</option>
            {REASON_OPTIONS.map((r) => (
              <option key={r} value={r}>
                {denialReasonLabel(r)}
              </option>
            ))}
          </select>
        </div>

        <div class="toolbar-group">
          <select
            id="act-sort"
            class="select sm"
            aria-label="Sort order"
            value={filters.sort}
            onChange={(e) =>
              updateFilters({ sort: (e.currentTarget as HTMLSelectElement).value as SortOrder })
            }
          >
            <option value="newest">Newest</option>
            <option value="oldest">Oldest</option>
            <option value="duration_desc">Slowest</option>
          </select>

          <select
            id="act-limit"
            class="select sm"
            aria-label="Rows per page"
            value={String(filters.limit)}
            onChange={(e) =>
              updateFilters({ limit: Number((e.currentTarget as HTMLSelectElement).value) })
            }
          >
            {PAGE_SIZES.map((sz) => (
              <option key={sz} value={String(sz)}>
                {sz} / page
              </option>
            ))}
          </select>

          <button
            type="button"
            class={`btn sm ${canAutoLive ? 'active' : ''}`}
            aria-pressed={live}
            onClick={() => setLive((v) => !v)}
            title="Auto-refresh every 3s while on page 1 sorted newest"
          >
            <span class={`dot ${canAutoLive ? 'ok' : ''}`} />
            Live
          </button>
          <InfoTip
            text="Polls every 3 seconds on page 1 sorted newest. Pauses automatically when you scroll down or open a detail drawer."
            label="About live tailing"
          />

          <button type="button" class="btn sm" onClick={() => void fetchPage(false)}>
            Refresh
          </button>

          {page && page.events.length > 0 && (
            <>
              <button
                type="button"
                class="btn sm"
                onClick={() => exportActivityCSV(page.events)}
                title="Download current page as CSV"
              >
                CSV
              </button>
              <button
                type="button"
                class="btn sm"
                onClick={() => exportJSON(page.events, 'kapi-activity.json')}
                title="Download current page as JSON"
              >
                JSON
              </button>
            </>
          )}
        </div>
      </div>

      <div class="preset-row" aria-label="Quick filter presets">
        <span class="muted">Presets:</span>
        <button
          type="button"
          class="chip-btn"
          onClick={() =>
            updateFilters({
              result: 'denied',
              range: '24h',
              since: '',
              until: '',
              sort: 'newest',
            })
          }
        >
          Denials (24h)
        </button>
        <button
          type="button"
          class="chip-btn"
          onClick={() => updateFilters({ result: 'error', sort: 'newest', range: 'all', since: '', until: '' })}
        >
          Errors
        </button>
        <button
          type="button"
          class="chip-btn"
          onClick={() => updateFilters({ result: 'ok', sort: 'duration_desc', range: 'all', since: '', until: '' })}
        >
          Slowest
        </button>
        <button
          type="button"
          class="chip-btn"
          onClick={() =>
            updateFilters({
              result: 'all',
              kind: 'chat',
              range: '24h',
              since: '',
              until: '',
              sort: 'newest',
            })
          }
        >
          Chat (24h)
        </button>
      </div>

      {activeChips.length > 0 && (
        <div class="chip-row" aria-label="Active filters">
          {activeChips.map((chip) => (
            <span key={chip.key} class="filter-chip">
              <span>{chip.label}</span>
              <button
                type="button"
                aria-label={`Remove ${chip.label}`}
                onClick={() => updateFilters({ [chip.key]: chip.clearValue } as Partial<ParsedFilters>)}
              >
                x
              </button>
            </span>
          ))}
          <button type="button" class="btn sm" onClick={clearAllFilters}>
            Clear filters
          </button>
        </div>
      )}

      {newCount > 0 && (
        <div class="holds-strip">
          <button type="button" class="btn sm primary" onClick={jumpToLatest}>
            {newCount} new request{newCount === 1 ? '' : 's'} · Jump to latest
          </button>
        </div>
      )}

      <section class="panel">
        <div class="table-wrap">
          <table class="data">
            <thead>
              <tr>
                <th>Time</th>
                <th>{isPortal ? 'Client' : 'User'}</th>
                <th>Model</th>
                <th>Endpoint</th>
                <th>
                  <span class="th-label">
                    Result
                    <InfoTip
                      text="HTTP status returned to the caller, plus policy denial or cancellation reason when applicable."
                      label="About request result"
                    />
                  </span>
                </th>
                <th class="right">
                  <span class="th-label" style={{ justifyContent: 'flex-end' }}>
                    Duration
                    <InfoTip
                      text="Total end-to-end request time. Streaming responses also show time to first token (TTFT)."
                      label="About request duration"
                    />
                  </span>
                </th>
                <th class="right">
                  <span class="th-label" style={{ justifyContent: 'flex-end' }}>
                    Tokens
                    <InfoTip
                      text="Total input tokens (cached plus uncached) and output tokens. Hover a value to see prompt cache hit rate."
                      label="About token counts"
                    />
                  </span>
                </th>
              </tr>
            </thead>
            <tbody>
              {error ? (
                <tr>
                  <td colSpan={7} class="empty-state fail">
                    Failed to load activity: {error}
                  </td>
                </tr>
              ) : loading && !page ? (
                <tr>
                  <td colSpan={7} class="empty-state">
                    Loading activity...
                  </td>
                </tr>
              ) : !page || page.events.length === 0 ? (
                <tr>
                  <td colSpan={7} class="empty-state">
                    No requests match the current filters.
                  </td>
                </tr>
              ) : (
                page.events.map((ev) => {
                  const tone = eventStatusTone(ev)
                  const tokText =
                    (ev.input_tokens ?? 0) > 0 || (ev.output_tokens ?? 0) > 0
                      ? `${formatTokens(ev.input_tokens)} / ${formatTokens(ev.output_tokens)}`
                      : '-'
                  const cacheTip =
                    (ev.cache_read_tokens ?? 0) > 0 && (ev.input_tokens ?? 0) > 0
                      ? `${ev.cache_read_tokens} cached (${Math.round(
                          ((ev.cache_read_tokens ?? 0) / (ev.input_tokens ?? 1)) * 100,
                        )}% hit)`
                      : undefined
                  const decodeTps =
                    ev.decode_seconds && ev.decode_seconds > 0 && (ev.output_tokens ?? 0) > 0
                      ? (ev.output_tokens ?? 0) / ev.decode_seconds
                      : 0
                  const cachePct =
                    (ev.input_tokens ?? 0) > 0 && (ev.cache_read_tokens ?? 0) > 0
                      ? Math.round(((ev.cache_read_tokens ?? 0) / (ev.input_tokens ?? 1)) * 100)
                      : 0
                  return (
                    <tr
                      key={ev.id}
                      class="clickable"
                      {...rowKeys}
                      onClick={() => updateFilters({ selectedId: ev.id }, false)}
                    >
                      <td class="muted num" title={formatTimestamp(ev.at)}>
                        {formatAge(ev.at, nowMs)}
                      </td>
                      <td>
                        {isPortal ? (
                          <div class="mono">{ev.client || '-'}</div>
                        ) : (
                          <>
                            <div class="cell-main">{ev.user_name || ev.user}</div>
                            <div class="cell-sub mono">{ev.client || '-'}</div>
                          </>
                        )}
                      </td>
                      <td>
                        <div class="mono">{ev.model || '-'}</div>
                        {ev.kind !== 'chat' && <KindPill kind={ev.kind} />}
                      </td>
                      <td class="mono muted">{ev.endpoint || '-'}</td>
                      <td>
                        <div class="pill-list">
                          <span class={`badge ${tone} num`}>{ev.status}</span>
                          {ev.reason && <ReasonPill reason={ev.reason} detail={ev.reason_detail} />}
                          {ev.runtime_state === 'unloaded' && (
                            <span class="pill warn" title="Model was unloaded at admission time">
                              Cold
                            </span>
                          )}
                        </div>
                      </td>
                      <td class="right mono num">
                        <div>{ev.duration_ms ? formatElapsedMs(ev.duration_ms) : '-'}</div>
                        {(ev.ttft_ms || decodeTps > 0) && (
                          <div class="cell-sub">
                            {ev.ttft_ms ? `TTFT ${formatElapsedMs(ev.ttft_ms)}` : ''}
                            {ev.ttft_ms && decodeTps > 0 ? ' · ' : ''}
                            {decodeTps > 0 ? `${decodeTps.toFixed(0)} tok/s` : ''}
                          </div>
                        )}
                      </td>
                      <td class="right mono num" title={cacheTip}>
                        <div>{tokText}</div>
                        {cachePct > 0 && <div class="cell-sub">{cachePct}% cached</div>}
                      </td>
                    </tr>
                  )
                })
              )}
            </tbody>
          </table>
        </div>

        <div class="pagination">
          <span class="num">{coverageText}</span>
          <div class="row-actions">
            <button
              type="button"
              class="btn sm"
              disabled={!canGoNewer}
              onClick={() => setBeforeStack((prev) => (prev.length > 1 ? prev.slice(0, -1) : prev))}
            >
              Newer
            </button>
            <button
              type="button"
              class="btn sm"
              disabled={!canGoOlder}
              onClick={() => {
                if (page?.next_before) {
                  setBeforeStack((prev) => [...prev, page.next_before])
                }
              }}
            >
              Older
            </button>
          </div>
        </div>
      </section>

      <Drawer
        open={filters.selectedId !== null}
        title={filters.selectedId !== null ? `Request #${filters.selectedId}` : ''}
        subtitle={selectedEvent ? formatTimestamp(selectedEvent.at) : undefined}
        onClose={() => updateFilters({ selectedId: null }, false)}
      >
        {detailLoading && <div class="empty-state">Loading event details...</div>}
        {detailError && <div class="empty-state warn">{detailError}</div>}
        {selectedEvent && (
          <div>
            <div class="toolbar" style={{ marginBottom: '12px' }}>
              <div class="pill-list">
                <span class={`badge ${eventStatusTone(selectedEvent)} num`}>
                  HTTP {selectedEvent.status}
                </span>
                {selectedEvent.reason && (
                  <ReasonPill reason={selectedEvent.reason} detail={selectedEvent.reason_detail} />
                )}
                {selectedEvent.stream && <span class="pill info">stream</span>}
                {selectedEvent.runtime_state === 'unloaded' && (
                  <span class="pill warn">Cold start</span>
                )}
                {selectedEvent.runtime_state === 'loaded' && (
                  <span class="pill ok">Warm</span>
                )}
              </div>
              <div class="row-actions" style={{ flexWrap: 'wrap' }}>
                {!isPortal && selectedEvent.user && (
                  <button
                    type="button"
                    class="btn sm"
                    onClick={() => updateFilters({ user: selectedEvent.user, selectedId: null })}
                  >
                    Same user
                  </button>
                )}
                {selectedEvent.model && (
                  <button
                    type="button"
                    class="btn sm"
                    onClick={() => updateFilters({ model: selectedEvent.model, selectedId: null })}
                  >
                    Same model
                  </button>
                )}
                {selectedEvent.client && (
                  <button
                    type="button"
                    class="btn sm"
                    onClick={() => updateFilters({ client: selectedEvent.client, selectedId: null })}
                  >
                    Same client
                  </button>
                )}
                {selectedEvent.endpoint && (
                  <button
                    type="button"
                    class="btn sm"
                    onClick={() => updateFilters({ endpoint: selectedEvent.endpoint, selectedId: null })}
                  >
                    Same endpoint
                  </button>
                )}
                {selectedEvent.reason && (
                  <button
                    type="button"
                    class="btn sm"
                    onClick={() => updateFilters({ reason: selectedEvent.reason, selectedId: null })}
                  >
                    Same reason
                  </button>
                )}
              </div>
            </div>

            {(() => {
              const totalMs = selectedEvent.duration_ms ?? 0
              const ttftMs = selectedEvent.ttft_ms ?? 0
              const decodeMs = Math.round((selectedEvent.decode_seconds ?? 0) * 1000)
              const queuedMs = selectedEvent.queued_ms ?? 0
              if (totalMs <= 0 || (ttftMs <= 0 && decodeMs <= 0)) {
                return null
              }
              const segments = computeAnatomySegments(totalMs, ttftMs, decodeMs, queuedMs)
              const seg = (key: string) => segments.find((s) => s.key === key) ?? { ms: 0, pct: 0 }
              const ttftSeg = seg('ttft')
              const decodeSeg = seg('decode')
              const tailSeg = seg('tail')
              const queuedSeg = seg('queued')
              const uncachedIn = Math.max(
                0,
                (selectedEvent.input_tokens ?? 0) - (selectedEvent.cache_read_tokens ?? 0),
              )
              const isCold = selectedEvent.runtime_state === 'unloaded'
              const prefillTps =
                !isCold && ttftSeg.ms > 0 && uncachedIn > 0 ? uncachedIn / (ttftSeg.ms / 1000) : 0
              const decodeTps =
                (selectedEvent.decode_seconds ?? 0) > 0 && (selectedEvent.output_tokens ?? 0) > 0
                  ? (selectedEvent.output_tokens ?? 0) / (selectedEvent.decode_seconds ?? 1)
                  : 0
              return (
                <div className="anatomy-card">
                  <div className="anatomy-head">
                    <span className="anatomy-title">Request Anatomy</span>
                    <span className="mono muted num">{formatElapsedMs(totalMs)} total</span>
                  </div>
                  <div className="anatomy-bar" role="img" aria-label="Request timing breakdown">
                    {queuedSeg.pct > 0 && (
                      <div
                        className="anatomy-seg queued"
                        style={{ width: `${Math.max(2, queuedSeg.pct)}%` }}
                        title={`Queued: ${formatElapsedMs(queuedSeg.ms)} (${Math.round(queuedSeg.pct)}%)`}
                      />
                    )}
                    {ttftSeg.pct > 0 && (
                      <div
                        className="anatomy-seg ttft"
                        style={{ width: `${Math.max(2, ttftSeg.pct)}%` }}
                        title={`Wait / prefill (TTFT): ${formatElapsedMs(ttftSeg.ms)} (${Math.round(ttftSeg.pct)}%)`}
                      />
                    )}
                    {decodeSeg.pct > 0 && (
                      <div
                        className="anatomy-seg decode"
                        style={{ width: `${Math.max(2, decodeSeg.pct)}%` }}
                        title={`Decode: ${formatElapsedMs(decodeSeg.ms)} (${Math.round(decodeSeg.pct)}%)`}
                      />
                    )}
                    {tailSeg.pct > 1 && (
                      <div
                        className="anatomy-seg tail"
                        style={{ width: `${tailSeg.pct}%` }}
                        title={`Overhead / tail: ${formatElapsedMs(tailSeg.ms)} (${Math.round(tailSeg.pct)}%)`}
                      />
                    )}
                  </div>
                  <div className="anatomy-legend num">
                    {queuedSeg.ms > 0 && (
                      <span>
                        <span className="swatch queued" />
                        Queued {formatElapsedMs(queuedSeg.ms)} ({Math.round(queuedSeg.pct)}%)
                      </span>
                    )}
                    <span>
                      <span className="swatch ttft" />
                      TTFT {formatElapsedMs(ttftSeg.ms)} ({Math.round(ttftSeg.pct)}%)
                    </span>
                    <span>
                      <span className="swatch decode" />
                      Decode {formatElapsedMs(decodeSeg.ms)} ({Math.round(decodeSeg.pct)}%)
                    </span>
                    {tailSeg.ms > 10 && (
                      <span>
                        <span className="swatch tail" />
                        Tail {formatElapsedMs(tailSeg.ms)}
                      </span>
                    )}
                  </div>
                  {(prefillTps > 0 || decodeTps > 0 || isCold) && (
                    <div class="anatomy-speeds num">
                      {isCold ? (
                        <span class="muted">Cold start (TTFT includes model load)</span>
                      ) : prefillTps > 0 ? (
                        <span>
                          Prefill: <strong>{Math.round(prefillTps).toLocaleString()} tok/s</strong>
                        </span>
                      ) : null}
                      {decodeTps > 0 && (
                        <span>
                          Decode: <strong>{decodeTps.toFixed(1)} tok/s</strong>
                        </span>
                      )}
                    </div>
                  )}
                </div>
              )
            })()}

            <dl class="dl">
              <dt>Event ID</dt>
              <dd class="mono num">{selectedEvent.id}</dd>
              <dt>Timestamp</dt>
              <dd class="mono">{selectedEvent.at}</dd>
              <dt>Upstream</dt>
              <dd class="mono" title={selectedEvent.upstream || undefined}>
                {selectedEvent.upstream ? upstreamDisplayName(selectedEvent.upstream, upstreams) : '-'}
              </dd>
              <dt>Listener</dt>
              <dd class="mono">{selectedEvent.listener || '-'}</dd>
              <dt>User</dt>
              <dd>
                {selectedEvent.user_name}{' '}
                <span class="mono muted">({selectedEvent.user})</span>
              </dd>
              <dt>Client</dt>
              <dd class="mono">{selectedEvent.client || '-'}</dd>
              <dt>Model</dt>
              <dd class="mono">{selectedEvent.model || '-'}</dd>
              <dt>Kind</dt>
              <dd class="mono">{selectedEvent.kind}</dd>
              <dt>Endpoint</dt>
              <dd class="mono">{selectedEvent.endpoint || '-'}</dd>
              <dt>Stream</dt>
              <dd>{selectedEvent.stream ? 'yes' : 'no'}</dd>
              <dt>Denied</dt>
              <dd>{selectedEvent.denied ? 'yes' : 'no'}</dd>
              <dt>Reason</dt>
              <dd class="mono">{selectedEvent.reason || '-'}</dd>
              {selectedEvent.reason && (
                <>
                  <dt>Detail</dt>
                  <dd>{selectedEvent.reason_detail || denialReasonDescription(selectedEvent.reason)}</dd>
                </>
              )}
              <dt>Duration</dt>
              <dd class="mono num">
                {selectedEvent.duration_ms !== undefined
                  ? `${formatElapsedMs(selectedEvent.duration_ms)} (${selectedEvent.duration_ms}ms)`
                  : '-'}
              </dd>
              <dt>TTFT</dt>
              <dd class="mono num">
                {selectedEvent.ttft_ms !== undefined
                  ? `${formatElapsedMs(selectedEvent.ttft_ms)} (${selectedEvent.ttft_ms}ms)`
                  : '-'}
              </dd>
              <dt>Decode seconds</dt>
              <dd class="mono num">
                {selectedEvent.decode_seconds !== undefined
                  ? `${selectedEvent.decode_seconds.toFixed(2)}s`
                  : '-'}
              </dd>
              <dt>Input tokens</dt>
              <dd class="mono num">{selectedEvent.input_tokens ?? 0}</dd>
              <dt>Cache read tokens</dt>
              <dd class="mono num">
                {selectedEvent.cache_read_tokens ?? 0}
                {(selectedEvent.input_tokens ?? 0) > 0 && (selectedEvent.cache_read_tokens ?? 0) > 0
                  ? ` (${Math.round(
                      ((selectedEvent.cache_read_tokens ?? 0) / (selectedEvent.input_tokens ?? 1)) * 100,
                    )}%)`
                  : ''}
              </dd>
              <dt>Output tokens</dt>
              <dd class="mono num">{selectedEvent.output_tokens ?? 0}</dd>
            </dl>
          </div>
        )}
      </Drawer>
    </div>
  )
}
