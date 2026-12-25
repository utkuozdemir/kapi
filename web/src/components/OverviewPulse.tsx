import { useEffect, useState } from 'preact/hooks'

import { getUsage, type UsageReport } from '../api'
import { appURL } from '../base'
import { formatDurationSeconds, formatTokens } from '../format'
import { getMyUsage, type PortalUsageReport } from '../portalApi'
import { InfoTip } from './InfoTip'

const PULSE_REFRESH_MS = 60_000

interface OverviewPulseProps {
  mode: 'admin' | 'portal' | 'preview'
  previewUserId?: string
  compact?: boolean
  onNavigate: (to: string) => void
}

type AnyReport = UsageReport | PortalUsageReport

function formatDeltaPct(current: number, prev: number): string | null {
  if (prev <= 0) {
    return null
  }
  const pct = ((current - prev) / prev) * 100
  const sign = pct >= 0 ? '+' : ''
  return `${sign}${pct.toFixed(0)}% vs prev 24h`
}

function formatHourTick(iso: string): string {
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) {
    return ''
  }
  return d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
}

export function OverviewPulse({ mode, previewUserId, compact, onNavigate }: OverviewPulseProps) {
  const [report, setReport] = useState<AnyReport | null>(null)
  const [failed, setFailed] = useState(false)

  useEffect(() => {
    let active = true
    let controller: AbortController | null = null
    setReport(null)
    setFailed(false)

    const fetchPulse = () => {
      if (document.hidden) {
        return
      }
      controller?.abort()
      controller = new AbortController()
      const promise: Promise<AnyReport> =
        mode === 'portal'
          ? getMyUsage({ range: '24h' }, controller.signal)
          : mode === 'preview'
            ? getUsage({ range: '24h', group_by: 'model', user: previewUserId }, controller.signal)
            : getUsage({ range: '24h', group_by: 'user' }, controller.signal)

      promise
        .then((next) => {
          if (active) {
            setReport(next)
            setFailed(false)
          }
        })
        .catch((err: unknown) => {
          if (err instanceof DOMException && err.name === 'AbortError') {
            return
          }
          if (active) {
            setFailed(true)
          }
        })
    }

    fetchPulse()
    const timer = window.setInterval(fetchPulse, PULSE_REFRESH_MS)
    const onVisibility = () => {
      if (!document.hidden) {
        fetchPulse()
      }
    }
    document.addEventListener('visibilitychange', onVisibility)

    return () => {
      active = false
      controller?.abort()
      window.clearInterval(timer)
      document.removeEventListener('visibilitychange', onVisibility)
    }
  }, [mode, previewUserId])

  const timestamps = report?.timeseries.timestamps ?? []
  const buckets = timestamps.map((ts, idx) => {
    let reqs = 0
    for (const s of report?.timeseries.series ?? []) {
      reqs += s.requests[idx] ?? 0
    }
    const input = report?.timeseries.bucket_input_tokens?.[idx] ?? 0
    const cache = report?.timeseries.bucket_cache_read_tokens?.[idx] ?? 0
    return { ts, reqs, input, cache }
  })
  const peakReqs = buckets.reduce((m, b) => Math.max(m, b.reqs), 0)
  const maxReqs = Math.max(1, peakReqs)

  const summary = report?.summary
  const hasPrev = Boolean(summary?.has_prev_window)
  const reqDelta = hasPrev && summary ? formatDeltaPct(summary.requests, summary.prev_requests ?? 0) : null
  const tokDelta = hasPrev && summary ? formatDeltaPct(summary.total_tokens, summary.prev_total_tokens ?? 0) : null
  const actDelta = hasPrev && summary ? formatDeltaPct(summary.active_seconds, summary.prev_active_seconds ?? 0) : null

  const barWidth = 100 / Math.max(buckets.length, 1)

  return (
    <section class="panel" aria-label="Last 24 hours pulse">
      <div class="panel-head">
        <h2 class="panel-title">
          Last 24 Hours
          <InfoTip
            text="Lightweight rolling 24-hour snapshot refreshed once a minute. Open Usage for full multi-day charts and breakdowns."
            label="About 24h pulse"
          />
        </h2>
        <div class="toolbar-group">
          {report?.oldest_at &&
            report?.since &&
            Date.parse(report.oldest_at) > Date.parse(report.since) && (
              <span class="muted pulse-coverage">
                Since {new Date(report.oldest_at).toLocaleDateString([], { month: 'short', day: 'numeric' })}
              </span>
            )}
          <a
            href={appURL('/usage')}
            class="btn sm"
            onClick={(e) => {
              e.preventDefault()
              onNavigate('/usage')
            }}
          >
            Full analytics
          </a>
        </div>
      </div>

      <div class="pulse-body">
        {!report ? (
          <div class="empty-state">
            {failed ? 'Unable to load 24-hour summary.' : 'Loading 24-hour summary...'}
          </div>
        ) : (
          <>
            {compact ? (
              <div class="pulse-inline-stats">
                <div class="pulse-inline-item">
                  <span class="pulse-inline-label">Requests</span>
                  <span class="pulse-inline-value num">{summary?.requests.toLocaleString() ?? 0}</span>
                  {reqDelta && <span class="muted pulse-inline-delta">{reqDelta}</span>}
                </div>
                <div class="pulse-inline-item">
                  <span class="pulse-inline-label">Tokens</span>
                  <span class="pulse-inline-value num">{formatTokens(summary?.total_tokens ?? 0)}</span>
                  {tokDelta && <span class="muted pulse-inline-delta">{tokDelta}</span>}
                </div>
                <div class="pulse-inline-item">
                  <span class="pulse-inline-label">Cache Hit</span>
                  <span class="pulse-inline-value num">
                    {((summary?.cache_hit_rate ?? 0) * 100).toFixed(0)}%
                  </span>
                </div>
                <div class="pulse-inline-item">
                  <span class="pulse-inline-label">Active Compute</span>
                  <span
                    class="pulse-inline-value num"
                    title={
                      (summary?.active_seconds ?? 0) >= 3600
                        ? `${((summary?.active_seconds ?? 0) / 3600).toFixed(1)} hours total`
                        : undefined
                    }
                  >
                    {formatDurationSeconds(summary?.active_seconds)}
                  </span>
                  {actDelta && <span class="muted pulse-inline-delta">{actDelta}</span>}
                </div>
              </div>
            ) : (
              <div class="kpi-grid cols-4 pulse-kpis">
                <div class="kpi-card">
                  <div class="kpi-label">Requests</div>
                  <div class="kpi-value num">{summary?.requests.toLocaleString() ?? 0}</div>
                  <div class="kpi-sub">{reqDelta ?? 'Last 24h'}</div>
                </div>
                <div class="kpi-card">
                  <div class="kpi-label">Tokens</div>
                  <div class="kpi-value num">{formatTokens(summary?.total_tokens ?? 0)}</div>
                  <div class="kpi-sub">{tokDelta ?? 'Input + output'}</div>
                </div>
                <div class="kpi-card">
                  <div class="kpi-label">Cache Hit</div>
                  <div class="kpi-value num">
                    {((summary?.cache_hit_rate ?? 0) * 100).toFixed(0)}%
                  </div>
                  <div class="kpi-sub">Prompt tokens cached</div>
                </div>
                <div class="kpi-card">
                  <div class="kpi-label">Active Compute</div>
                  <div
                    class="kpi-value num"
                    title={
                      (summary?.active_seconds ?? 0) >= 3600
                        ? `${((summary?.active_seconds ?? 0) / 3600).toFixed(1)} hours total`
                        : undefined
                    }
                  >
                    {formatDurationSeconds(summary?.active_seconds)}
                  </div>
                  <div class="kpi-sub">{actDelta ?? 'Summed request time'}</div>
                </div>
              </div>
            )}

            {buckets.length > 0 && (
              <div class="pulse-chart-wrap" aria-label="Hourly requests over the last 24 hours">
                <svg
                  class="pulse-svg"
                  viewBox="0 0 100 28"
                  preserveAspectRatio="none"
                  role="img"
                  aria-label="Hourly request bar chart"
                >
                  <line x1="0" y1="27.5" x2="100" y2="27.5" class="pulse-baseline" />
                  {buckets.map((b, i) => {
                    const ratio = b.reqs / maxReqs
                    const h = b.reqs > 0 ? Math.max(2.5, ratio * 24) : 0.8
                    const x = i * barWidth + barWidth * 0.14
                    const w = Math.max(0.6, barWidth * 0.72)
                    const y = 27 - h
                    const title = `${formatHourTick(b.ts)}: ${b.reqs} req, ${formatTokens(b.input)} in (${formatTokens(b.cache)} cached)${b.reqs > 0 ? ' (click to inspect)' : ''}`
                    const openBucket = () => {
                      if (b.reqs <= 0) {
                        return
                      }
                      const startMs = Date.parse(b.ts)
                      if (Number.isNaN(startMs)) {
                        return
                      }
                      const bucketMs = (report?.bucket_seconds ?? 3600) * 1000
                      const untilIso = new Date(startMs + bucketMs - 1).toISOString()
                      const qs = new URLSearchParams({ since: b.ts, until: untilIso })
                      if (mode === 'preview' && previewUserId) {
                        qs.set('user', previewUserId)
                      }
                      onNavigate(`/activity?${qs.toString()}`)
                    }
                    return (
                      <rect
                        key={b.ts}
                        x={x}
                        y={y}
                        width={w}
                        height={h}
                        rx="0.4"
                        class={b.reqs > 0 ? 'pulse-bar clickable' : 'pulse-bar-empty'}
                        onClick={openBucket}
                      >
                        <title>{title}</title>
                      </rect>
                    )
                  })}
                </svg>
                <div class="pulse-axis">
                  <span>{formatHourTick(buckets[0]?.ts ?? '')}</span>
                  <span class="muted">Requests per hour (peak {peakReqs})</span>
                  <span>{formatHourTick(buckets.at(-1)?.ts ?? '')}</span>
                </div>
              </div>
            )}
          </>
        )}
      </div>
    </section>
  )
}
