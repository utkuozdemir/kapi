import type { SharedUsageReport, Status, UsageReport } from '../api'
import {
  denialReasonDescription,
  formatAge,
  formatDurationSeconds,
  formatElapsedMs,
  formatNumber,
  formatPercent,
  formatTokens,
  upstreamDisplayName,
} from '../format'
import type { MemberStatus } from '../portalApi'
import { ActivityHeatmap } from './ActivityHeatmap'
import { InfoTip } from './InfoTip'
import { ReasonPill } from './ReasonPill'
import { rowKeys } from './rowKeys'

interface UsageInsightsPanelsProps {
  report: UsageReport | null
  sharedReport: SharedUsageReport | null
  shared: boolean
  isPortal: boolean
  status?: Status
  portalStatus?: MemberStatus
  onNavigate: (to: string) => void
}

const WEEKDAY_NAMES = ['Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat', 'Sun']

function formatMs(ms?: number): string {
  if (!ms || ms <= 0) {
    return '-'
  }
  if (ms >= 1000) {
    return `${(ms / 1000).toFixed(2)}s`
  }
  return `${Math.round(ms)}ms`
}

function actionHintForReason(reason: string): string {
  switch (reason) {
    case 'exclusive':
      return 'Another user had exclusive access. The status banner shows when it ends.'
    case 'budget_exceeded':
      return 'Wait until older usage expires. The time is shown on Overview under Budgets.'
    case 'pool_busy':
      return 'Send fewer parallel requests, or retry. A retry keeps your place in the order of turns.'
    case 'model_not_found':
    case 'model_disabled':
      return 'Check the name against Available Models, or ask your admin to enable the model.'
    case 'paused':
      return 'Your account is paused. Check the status banner or ask your admin.'
    case 'maintenance':
      return 'kapi is in maintenance mode. Wait until maintenance ends.'
    case 'client_canceled':
      return 'Your client disconnected before the reply finished (kapi and the upstream had no error).'
    case 'upstream_error':
    case 'stream_interrupted':
      return 'The upstream backend returned an error or dropped the stream. Try again shortly.'
    case 'upstream_timeout':
      return 'The upstream backend took too long to answer. Try again shortly.'
    case 'upstream_account_error':
    case 'upstream_refused':
      return 'The account which kapi uses for this model has a problem. Tell your admin.'
    case 'upstream_rate_limit':
      return 'The provider of this model limits how many requests it accepts. Try again shortly.'
    case 'upstream_capacity':
      return 'The backend reported memory or slot pressure. Retry once current runs finish.'
    default:
      return 'Open Activity to inspect the matching request details.'
  }
}

export function UsageInsightsPanels({
  report,
  sharedReport,
  shared,
  isPortal,
  status,
  portalStatus,
  onNavigate,
}: UsageInsightsPanelsProps) {
  const upstreams = portalStatus?.upstreams ?? status?.upstreams
  const modelsCatalog = portalStatus?.models ?? status?.models ?? []
  const contextByModel = new Map<string, number>()
  for (const m of modelsCatalog) {
    if (m.context_window && m.context_window > 0) {
      contextByModel.set(m.id, m.context_window)
    }
  }

  if (shared && sharedReport) {
    const self = sharedReport.self
    const srv = sharedReport.everyone
    return (
      <>
        {self && (
          <section class="panel" aria-label="Your usage compared to all users">
            <div class="panel-head">
              <h2 class="panel-title">
                Your usage compared to all users
                <InfoTip
                  text="Compares your own metrics against anonymous totals of all users over the selected window."
                  label="About the comparison to all users"
                />
              </h2>
              {self.rank && self.peer_count ? (
                <span class="pill info num">
                  Rank #{self.rank} of {self.peer_count} by tokens
                </span>
              ) : null}
            </div>
            <div class="highlights-grid">
              <div class="highlight-item">
                <span class="highlight-label">Active Compute Share</span>
                <strong class="num">{formatPercent(self.active_share ?? 0)}</strong>
                <span class="muted num">
                  {formatDurationSeconds(self.active_seconds)} of{' '}
                  {formatDurationSeconds(srv.active_seconds)}
                  {self.peer_count && self.peer_count > 1
                    ? ` (even split ${Math.round(100 / self.peer_count)}%)`
                    : ''}
                </span>
              </div>
              <div class="highlight-item">
                <span class="highlight-label">Prompt Cache Hit</span>
                <strong class="num">
                  {formatPercent(self.cache_hit_rate)} vs {formatPercent(srv.cache_hit_rate)}
                </strong>
                <span class="muted num">
                  {formatTokens(self.cache_read_tokens ?? 0)} prompt tokens reused from cache
                </span>
              </div>
              <div class="highlight-item">
                <span class="highlight-label">Decode Speed</span>
                <strong class="num">
                  {(self.avg_decode_tps ?? 0) > 0 ? `${(self.avg_decode_tps ?? 0).toFixed(1)} tok/s` : '-'}
                  {' vs '}
                  {srv.avg_decode_tps > 0 ? `${srv.avg_decode_tps.toFixed(1)} tok/s` : '-'}
                </strong>
                <span class="muted">You and all users, weighted average</span>
              </div>
              <div class="highlight-item">
                <span class="highlight-label">TTFT p50</span>
                <strong class="num">
                  {formatMs(self.ttft_p50_ms)} vs {formatMs(srv.ttft_p50_ms)}
                </strong>
                <span class="muted num">
                  Your p95 {formatMs(self.ttft_p95_ms)} · All users p95 {formatMs(srv.ttft_p95_ms)}
                </span>
              </div>
            </div>
          </section>
        )}

        {(() => {
          const spanHours =
            (Date.parse(sharedReport.until) - Date.parse(sharedReport.since)) / 3_600_000
          if (Number.isNaN(spanHours) || spanHours < 23) {
            return null
          }
          const isWeekly = spanHours >= 167
          return (
            <section class="panel" aria-label="Anonymous busy hours">
              <div class="panel-head">
                <h2 class="panel-title">
                  Busy Hours
                  <InfoTip
                    text={
                      isPortal
                        ? 'Anonymous weekday-by-hour active compute across the models available to you to find hours with low usage.'
                        : 'Anonymous weekday-by-hour active compute across all enabled models to find hours with low usage.'
                    }
                    label="About busy hours"
                  />
                </h2>
                <span class="muted">Anonymous aggregate</span>
              </div>
              <div class="panel-body">
                <ActivityHeatmap cells={sharedReport.heatmap} showQuietest={isWeekly} />
              </div>
            </section>
          )
        })()}
      </>
    )
  }

  if (!report) {
    return null
  }

  const records = report.records
  const clients = report.clients ?? []
  const endpoints = report.endpoints ?? []
  const upstreamsUsage = report.upstreams ?? []
  const errorsList = report.errors ?? []
  const denialsList = report.denials ?? []
  const nowMs = Date.now()

  const lowCacheClients = clients.filter(
    (c) => c.input_tokens >= 2000 && c.requests >= 3 && c.cache_hit_rate < 0.25,
  )
  const headroomModels = report.models.filter(
    (m) => (m.input_max ?? 0) > 0 && contextByModel.has(m.model),
  )

  return (
    <>
      {records && (
        <section class="panel" aria-label="Statistics">
          <div class="panel-head">
            <h2 class="panel-title">
              Statistics
              <InfoTip
                text="Activity streaks, cache tokens reused, warm vs cold start latency, and notable requests in this window. Token figures count tokens only, never currency."
                label="About statistics"
              />
            </h2>
            {report.summary.cache_read_tokens > 0 && (
              <span class="pill ok num">
                {formatTokens(report.summary.cache_read_tokens)} prompt tokens reused from cache
              </span>
            )}
          </div>
          <div class="highlights-grid">
            <div class="highlight-item">
              <span class="highlight-label">Active Days &amp; Streak</span>
              <strong class="num">
                {records.active_days} day{records.active_days === 1 ? '' : 's'}
                {records.current_streak_days > 0 ? ` · ${records.current_streak_days}d streak` : ''}
              </strong>
              <span class="muted num">
                {records.busiest_weekday >= 0
                  ? `Busiest: ${WEEKDAY_NAMES[records.busiest_weekday]} ${String(records.busiest_hour).padStart(2, '0')}:00`
                  : 'No peak yet'}
              </span>
            </div>

            {(report.summary.warm_ttft_p50_ms || report.summary.cold_ttft_p50_ms) && (
              <div class="highlight-item">
                <span class="highlight-label">Warm vs Cold TTFT (p50)</span>
                <strong class="num">
                  {formatMs(report.summary.warm_ttft_p50_ms)} warm /{' '}
                  {formatMs(report.summary.cold_ttft_p50_ms)} cold
                </strong>
                <span class="muted num">
                  {report.summary.cold_starts ?? 0} admitted while unloaded
                </span>
              </div>
            )}

            {records.longest_request_id && records.longest_duration_ms ? (
              <button
                type="button"
                class="highlight-item clickable"
                onClick={() => onNavigate(`/activity?id=${records.longest_request_id}`)}
              >
                <span class="highlight-label">Longest Request</span>
                <strong class="num">{formatElapsedMs(records.longest_duration_ms)}</strong>
                <span class="muted mono">Inspect #{records.longest_request_id}</span>
              </button>
            ) : null}

            {records.largest_input_id && records.largest_input_tokens ? (
              <button
                type="button"
                class="highlight-item clickable"
                onClick={() => onNavigate(`/activity?id=${records.largest_input_id}`)}
              >
                <span class="highlight-label">Largest Prompt</span>
                <strong class="num">{formatTokens(records.largest_input_tokens)} tokens</strong>
                <span class="muted mono">Inspect #{records.largest_input_id}</span>
              </button>
            ) : null}

            {records.peak_decode_id && records.peak_decode_tps ? (
              <button
                type="button"
                class="highlight-item clickable"
                onClick={() => onNavigate(`/activity?id=${records.peak_decode_id}`)}
              >
                <span class="highlight-label">Peak Decode Speed</span>
                <strong class="num">{records.peak_decode_tps.toFixed(1)} tok/s</strong>
                <span class="muted mono">Inspect #{records.peak_decode_id}</span>
              </button>
            ) : null}
          </div>
        </section>
      )}

      <div class="usage-grid">
        {(() => {
          const spanHours = (Date.parse(report.until) - Date.parse(report.since)) / 3_600_000
          if (Number.isNaN(spanHours) || spanHours < 23) {
            return null
          }
          return (
            <section class="panel" aria-label="Usage by hour">
              <div class="panel-head">
                <h2 class="panel-title">
                  Usage by hour
                  <InfoTip
                    text="Active compute grouped by weekday and hour in your local browser timezone."
                    label="About usage by hour"
                  />
                </h2>
              </div>
              <div class="panel-body">
                <ActivityHeatmap cells={report.heatmap} />
              </div>
            </section>
          )
        })()}

        <section class="panel" aria-label="Endpoints and upstreams">
          <div class="panel-head">
            <h2 class="panel-title">
              Endpoints &amp; Routing
              <InfoTip
                text="Breakdown of requests by API route and upstream display name."
                label="About endpoints and routing"
              />
            </h2>
            {report.summary.requests > 0 && (
              <span class="muted num">
                {Math.round(((report.summary.stream_requests ?? 0) / report.summary.requests) * 100)}%
                streaming
              </span>
            )}
          </div>
          <div class="table-wrap">
            {endpoints.length === 0 ? (
              <div class="empty-state">No endpoint traffic in this window.</div>
            ) : (
              <table class="data compact">
                <thead>
                  <tr>
                    <th>Endpoint</th>
                    <th class="right">Reqs</th>
                    <th class="right">Errors</th>
                    <th class="right">Tokens</th>
                    <th class="right">Active</th>
                  </tr>
                </thead>
                <tbody>
                  {endpoints.map((ep) => (
                    <tr
                      key={ep.endpoint}
                      class="clickable"
                      {...rowKeys}
                      onClick={() => onNavigate(`/activity?endpoint=${encodeURIComponent(ep.endpoint)}`)}
                    >
                      <td class="mono">{ep.endpoint}</td>
                      <td class="right mono num">{formatNumber(ep.requests)}</td>
                      <td class="right mono num muted">{ep.errors > 0 ? ep.errors : '-'}</td>
                      <td class="right mono num muted">
                        {ep.total_tokens > 0 ? formatTokens(ep.total_tokens) : '-'}
                      </td>
                      <td class="right mono num">{formatDurationSeconds(ep.active_seconds)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
          </div>
          {upstreamsUsage.length > 1 && (
            <div class="panel-sub-block">
              <div class="muted" style={{ fontSize: '11.5px', marginBottom: '6px' }}>
                By upstream
              </div>
              <div class="pill-list">
                {upstreamsUsage.map((u) => (
                  <span key={u.upstream} class="pill num">
                    {upstreamDisplayName(u.upstream, upstreams)} · {formatNumber(u.requests)} req ·{' '}
                    {formatDurationSeconds(u.active_seconds)}
                  </span>
                ))}
              </div>
            </div>
          )}
        </section>
      </div>

      {clients.length > 0 && (
        <section class="panel" aria-label="Client breakdown">
          <div class="panel-head">
            <h2 class="panel-title">
              {isPortal ? 'My Clients & Keys' : 'Client Breakdown'}
              <span class="tab-count num">{clients.length}</span>
              <InfoTip
                text="Per-client and per-API-key request volume, prompt cache efficiency, errors, and last seen time. Click any row to inspect its activity."
                label="About client breakdown"
              />
            </h2>
          </div>
          <div class="table-wrap">
            <table class="data">
              <thead>
                <tr>
                  <th>Client</th>
                  <th>Last Used</th>
                  <th class="right">Reqs</th>
                  <th class="right">Tokens</th>
                  <th class="right">Cache Hit</th>
                  <th class="right">Active</th>
                  <th class="right">Errors / Denied</th>
                  <th>Top Model</th>
                </tr>
              </thead>
              <tbody>
                {clients.map((c) => (
                  <tr
                    key={c.client}
                    class="clickable"
                    {...rowKeys}
                    onClick={() => onNavigate(`/activity?client=${encodeURIComponent(c.client)}`)}
                  >
                    <td class="mono">{c.client}</td>
                    <td class="muted num">{c.last_used_at ? formatAge(c.last_used_at, nowMs) : '-'}</td>
                    <td class="right mono num">{formatNumber(c.requests)}</td>
                    <td class="right mono num">{formatTokens(c.total_tokens)}</td>
                    <td class="right mono num">
                      {c.input_tokens > 0 ? formatPercent(c.cache_hit_rate) : '-'}
                    </td>
                    <td class="right mono num">{formatDurationSeconds(c.active_seconds)}</td>
                    <td class="right mono num muted">
                      {c.errors > 0 || c.denied > 0 ? `${c.errors} / ${c.denied}` : '-'}
                    </td>
                    <td class="mono muted">{c.favorite_model || '-'}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          {lowCacheClients.length > 0 && (
            <div class="panel-sub-block">
              <div class="coach-note">
                <strong>Prompt cache tip:</strong>{' '}
                {lowCacheClients.map((c) => `${c.client} (${formatPercent(c.cache_hit_rate)})`).join(', ')}{' '}
                reused under 25% of prompt tokens. Keeping your system prompt and tool definitions stable
                at the start of each turn improves cache reuse and cuts TTFT.
              </div>
            </div>
          )}
        </section>
      )}

      {(headroomModels.length > 0 || denialsList.length > 0 || errorsList.length > 0) && (
        <div class="usage-grid">
          {headroomModels.length > 0 && (
            <section class="panel" aria-label="Context window headroom">
              <div class="panel-head">
                <h2 class="panel-title">
                  Context Headroom
                  <InfoTip
                    text="Compares your p50, p95, and peak prompt sizes against each model's configured context window."
                    label="About context headroom"
                  />
                </h2>
              </div>
              <div class="panel-body">
                <div class="kind-mix-list">
                  {headroomModels.map((m) => {
                    const ctx = contextByModel.get(m.model) ?? 1
                    const maxPct = Math.min(100, Math.round(((m.input_max ?? 0) / ctx) * 100))
                    const tone = maxPct >= 85 ? 'fail' : maxPct >= 65 ? 'warn' : 'info'
                    return (
                      <div key={m.model} class="kind-mix-row">
                        <div class="kind-mix-head">
                          <span class="mono">{m.model}</span>
                          <span class="mono num muted" style={{ fontSize: '12px' }}>
                            p50 {formatTokens(m.input_p50)} · p95 {formatTokens(m.input_p95)} · max{' '}
                            {formatTokens(m.input_max)} / {formatTokens(ctx)} ({maxPct}%)
                          </span>
                        </div>
                        <div class="share-bar lg">
                          <div
                            class={`share-bar-fill tone-${tone}`}
                            style={{ width: `${Math.max(3, maxPct)}%` }}
                          />
                        </div>
                      </div>
                    )
                  })}
                </div>
              </div>
            </section>
          )}

          {(denialsList.length > 0 || errorsList.length > 0) && (
            <section class="panel" aria-label="Denials and errors guide">
              <div class="panel-head">
                <h2 class="panel-title">
                  Denials &amp; Errors Guide
                  <InfoTip
                    text="Denied and failed requests by reason, with suggested actions. Click any row to inspect the matching requests."
                    label="About denials and errors guide"
                  />
                </h2>
              </div>
              <div class="panel-body">
                <div class="explainer-list">
                  {denialsList.map((d) => (
                    <button
                      key={`denial-${d.reason}`}
                      type="button"
                      class="explainer-row"
                      onClick={() =>
                        onNavigate(`/activity?result=denied&reason=${encodeURIComponent(d.reason)}`)
                      }
                    >
                      <div class="explainer-head">
                        <span class="pill-list">
                          <ReasonPill reason={d.reason} />
                          <span class="mono muted" style={{ fontSize: '11.5px' }}>
                            {d.reason}
                          </span>
                        </span>
                        <span class="mono num">{formatNumber(d.count)} denied</span>
                      </div>
                      <div class="muted explainer-desc">
                        {denialReasonDescription(d.reason)} {actionHintForReason(d.reason)}
                      </div>
                    </button>
                  ))}
                  {errorsList.map((e) => (
                    <button
                      key={`err-${e.reason}-${e.status}`}
                      type="button"
                      class="explainer-row"
                      onClick={() =>
                        onNavigate(`/activity?result=error&reason=${encodeURIComponent(e.reason)}`)
                      }
                    >
                      <div class="explainer-head">
                        <span class="pill-list">
                          <span class="badge fail num">HTTP {e.status}</span>
                          <span class="mono">{e.reason}</span>
                        </span>
                        <span class="mono num">
                          {formatNumber(e.count)} {e.count === 1 ? 'error' : 'errors'}
                        </span>
                      </div>
                      <div class="muted explainer-desc">{actionHintForReason(e.reason)}</div>
                    </button>
                  ))}
                </div>
              </div>
            </section>
          )}
        </div>
      )}
    </>
  )
}
