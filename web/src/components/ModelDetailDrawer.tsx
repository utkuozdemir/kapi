import {
  formatPercent,
  formatTimestamp,
  formatTokens,
  scoreTone,
  scoreTooltip,
  upstreamDisplayName,
  type ScoreRanges,
} from '../format'
import type { MemberModel, MemberStatus } from '../portalApi'
import { Drawer } from './Drawer'
import { KindPill } from './KindPill'
import { ModelRuntimeBadge } from './ModelRuntimeBadge'

export interface ModelPerfSummary {
  requests: number
  total_tokens: number
  cache_hit_rate: number
  decode_tps: number
  ttft_p50_ms: number
  ttft_p95_ms: number
  stream_samples: number
  warm_ttft_p50_ms?: number
  cold_ttft_p50_ms?: number
  cold_starts?: number
  input_p50?: number
  input_p95?: number
  input_max?: number
}

interface ModelDetailDrawerProps {
  model: MemberModel | null
  status: MemberStatus
  scoreRanges?: ScoreRanges
  myStats?: ModelPerfSummary
  serverStats?: ModelPerfSummary
  onClose: () => void
  onNavigate: (to: string) => void
}

function formatContextCompact(tokens?: number): string {
  if (!tokens || tokens <= 0) {
    return '-'
  }
  if (tokens >= 1_000_000) {
    return `${(tokens / 1_000_000).toFixed(tokens % 1_000_000 === 0 ? 0 : 1)}M`
  }
  if (tokens >= 1000) {
    return `${Math.round(tokens / 1000)}K`
  }
  return String(tokens)
}

function formatMs(ms?: number): string {
  if (!ms || ms <= 0) {
    return '-'
  }
  if (ms >= 1000) {
    return `${(ms / 1000).toFixed(2)}s`
  }
  return `${Math.round(ms)}ms`
}

export function ModelDetailDrawer({
  model,
  status,
  scoreRanges,
  myStats,
  serverStats,
  onClose,
  onNavigate,
}: ModelDetailDrawerProps) {
  const caps: string[] = []
  if (model?.capabilities?.tools) caps.push('tools')
  if (model?.capabilities?.reasoning) caps.push('reasoning')
  if (model?.capabilities?.vision) caps.push('vision')

  return (
    <Drawer
      open={Boolean(model)}
      title={model?.id ?? ''}
      subtitle={model ? upstreamDisplayName(model.upstream, status.upstreams) : undefined}
      onClose={onClose}
    >
      {model && (
        <div class="model-drawer">
          <div class="pill-list" style={{ marginBottom: '12px' }}>
            <KindPill kind={model.kind} />
            {!model.enabled && <span class="pill">Disabled by admin</span>}
            {model.enabled && model.admin_only && <span class="pill purple">Admin only</span>}
            {model.enabled && <ModelRuntimeBadge runtime={model.runtime} />}
            {caps.map((cap) => (
              <span key={cap} class="pill info">
                {cap}
              </span>
            ))}
          </div>

          <div class="row-actions" style={{ marginBottom: '14px', flexWrap: 'wrap' }}>
            {model.enabled && (
              <button
                type="button"
                class="btn sm primary"
                onClick={() => {
                  onClose()
                  onNavigate(`/connect?model=${encodeURIComponent(model.id)}`)
                }}
              >
                Use in Connect
              </button>
            )}
            <button
              type="button"
              class="btn sm"
              onClick={() => {
                onClose()
                onNavigate(`/activity?model=${encodeURIComponent(model.id)}`)
              }}
            >
              My Activity
            </button>
            <button
              type="button"
              class="btn sm"
              onClick={() => {
                onClose()
                onNavigate(`/usage?model=${encodeURIComponent(model.id)}`)
              }}
            >
              My Usage
            </button>
            {model.url && (
              <a
                href={model.url}
                target="_blank"
                rel="noopener noreferrer"
                class="btn sm"
              >
                Model card
              </a>
            )}
          </div>

          <dl class="dl">
            <dt>Status</dt>
            <dd>
              {!model.enabled
                ? model.disabled_since
                  ? `Turned off for members (since ${formatTimestamp(model.disabled_since)})`
                  : 'Turned off for members'
                : model.admin_only
                  ? model.disabled_since
                    ? `Enabled for admins only (off for members since ${formatTimestamp(model.disabled_since)})`
                    : 'Enabled for admins only'
                  : 'Enabled'}
            </dd>
            {model.short_name && (
              <>
                <dt>Short name</dt>
                <dd class="mono">{model.short_name}</dd>
              </>
            )}
            <dt>Context window</dt>
            <dd class="mono num">
              {model.context_window
                ? `${formatContextCompact(model.context_window)} (${model.context_window.toLocaleString()} tokens)`
                : '-'}
            </dd>
            <dt>Max output</dt>
            <dd class="mono num">
              {model.max_output_tokens
                ? `${formatContextCompact(model.max_output_tokens)} (${model.max_output_tokens.toLocaleString()} tokens)`
                : '-'}
            </dd>
            {model.tags && model.tags.length > 0 && (
              <>
                <dt>Tags</dt>
                <dd>
                  <div class="pill-list">
                    {model.tags.map((t) => (
                      <span key={t} class="pill">
                        {t}
                      </span>
                    ))}
                  </div>
                </dd>
              </>
            )}
            {model.scores && (
              <>
                <dt>Scores</dt>
                <dd title={scoreTooltip(model.scores)}>
                  <div class="pill-list">
                    {model.scores.overall !== undefined && (
                      <span
                        class={`pill ${scoreTone(model.scores.overall, scoreRanges?.overall)} num`}
                      >
                        Overall {model.scores.overall}
                      </span>
                    )}
                    {model.scores.coding !== undefined && (
                      <span
                        class={`pill ${scoreTone(model.scores.coding, scoreRanges?.coding)} num`}
                      >
                        Coding {model.scores.coding}
                      </span>
                    )}
                    {model.scores.general !== undefined && (
                      <span
                        class={`pill ${scoreTone(model.scores.general, scoreRanges?.general)} num`}
                      >
                        General {model.scores.general}
                      </span>
                    )}
                    {model.scores.rank !== undefined && model.scores.scored_total !== undefined && (
                      <span class="pill num">
                        #{model.scores.rank} of {model.scores.scored_total}
                      </span>
                    )}
                    {model.scores.url && (
                      <a
                        class="link-inline"
                        href={model.scores.url}
                        target="_blank"
                        rel="noopener noreferrer"
                      >
                        {model.scores.source || 'Source'} ↗
                      </a>
                    )}
                  </div>
                </dd>
              </>
            )}
          </dl>

          {model.enabled && (myStats || serverStats) && (
            <div class="drawer-section">
              <h3 class="drawer-section-title">7-day performance compared to the server</h3>
              <div class="table-wrap">
                <table class="data compact">
                  <thead>
                    <tr>
                      <th>Metric</th>
                      <th class="right">You</th>
                      <th class="right">Server</th>
                    </tr>
                  </thead>
                  <tbody>
                    <tr>
                      <td>Requests</td>
                      <td class="right mono num">{myStats ? myStats.requests.toLocaleString() : '0'}</td>
                      <td class="right mono num">
                        {serverStats ? serverStats.requests.toLocaleString() : '-'}
                      </td>
                    </tr>
                    <tr>
                      <td>Tokens</td>
                      <td class="right mono num">{myStats ? formatTokens(myStats.total_tokens) : '0'}</td>
                      <td class="right mono num">
                        {serverStats ? formatTokens(serverStats.total_tokens) : '-'}
                      </td>
                    </tr>
                    <tr>
                      <td>Decode speed</td>
                      <td class="right mono num">
                        {myStats && myStats.decode_tps > 0 ? `${myStats.decode_tps.toFixed(1)} tok/s` : '-'}
                      </td>
                      <td class="right mono num">
                        {serverStats && serverStats.decode_tps > 0
                          ? `${serverStats.decode_tps.toFixed(1)} tok/s`
                          : '-'}
                      </td>
                    </tr>
                    <tr>
                      <td>TTFT p50 / p95</td>
                      <td class="right mono num">
                        {myStats && myStats.ttft_p50_ms > 0
                          ? `${formatMs(myStats.ttft_p50_ms)} / ${formatMs(myStats.ttft_p95_ms)}`
                          : '-'}
                      </td>
                      <td class="right mono num">
                        {serverStats && serverStats.ttft_p50_ms > 0
                          ? `${formatMs(serverStats.ttft_p50_ms)} / ${formatMs(serverStats.ttft_p95_ms)}`
                          : '-'}
                      </td>
                    </tr>
                    <tr>
                      <td>Cache hit rate</td>
                      <td class="right mono num">
                        {myStats && myStats.requests > 0 ? formatPercent(myStats.cache_hit_rate) : '-'}
                      </td>
                      <td class="right mono num">
                        {serverStats && serverStats.requests > 0
                          ? formatPercent(serverStats.cache_hit_rate)
                          : '-'}
                      </td>
                    </tr>
                    {myStats && (myStats.warm_ttft_p50_ms || myStats.cold_ttft_p50_ms) && (
                      <tr>
                        <td>Warm vs Cold TTFT</td>
                        <td class="right mono num" colSpan={2}>
                          {formatMs(myStats.warm_ttft_p50_ms)} warm / {formatMs(myStats.cold_ttft_p50_ms)} cold
                          {myStats.cold_starts ? ` (${myStats.cold_starts} cold)` : ''}
                        </td>
                      </tr>
                    )}
                    {myStats && myStats.input_max && model.context_window && (
                      <tr>
                        <td>Your max prompt</td>
                        <td class="right mono num" colSpan={2}>
                          {formatTokens(myStats.input_max)} (
                          {Math.round((myStats.input_max / model.context_window) * 100)}% of{' '}
                          {formatContextCompact(model.context_window)})
                        </td>
                      </tr>
                    )}
                  </tbody>
                </table>
              </div>
              {serverStats && serverStats.stream_samples > 0 && (
                <div class="muted" style={{ fontSize: '11.5px', marginTop: '6px' }}>
                  Server figures cover {serverStats.stream_samples} streaming sample(s) across{' '}
                  {serverStats.requests.toLocaleString()} total server requests.
                </div>
              )}
            </div>
          )}
        </div>
      )}
    </Drawer>
  )
}
