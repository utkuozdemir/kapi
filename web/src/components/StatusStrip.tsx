import { useState } from 'preact/hooks'

import { accessLevelHint } from '../accessLevels'
import { apiRequest, type Status, type UserAccessLevel } from '../api'
import { appURL } from '../base'
import { formatTokens } from '../format'
import { runningRequests } from '../pools'
import { useServerNow } from '../state'
import { raisedAccess, requestsText } from '../statusLine'
import { InfoTip } from './InfoTip'
import { LiveHoverCard } from './LiveHoverCard'

interface StatusStripProps {
  status: Status
  serverOffsetMs: number
  onRefresh: () => Promise<void>
  onNotify: (kind: 'ok' | 'info' | 'err', message: string) => void
  onNavigate: (to: string) => void
}

export function StatusStrip({ status, serverOffsetMs, onRefresh, onNotify, onNavigate }: StatusStripProps) {
  const [busy, setBusy] = useState(false)
  const hasCountdown =
    !status.maintenance.enabled &&
    status.pools.some((p) => p.access_levels?.some((l) => Boolean(l.until)))
  const nowMs = useServerNow(serverOffsetMs, hasCountdown ? 1000 : 30_000)

  const maint = status.maintenance
  const running = runningRequests(status.pools)
  const streamingReqs = status.requests.filter((r) => Boolean(r.first_token_at) || (r.streamed_tokens ?? 0) > 0)
  const raised = maint.enabled ? undefined : raisedAccess(status.pools, nowMs)
  const held = raised?.held
  const stateClass = maint.enabled
    ? 'state-maint'
    : held?.level.level === 'exclusive'
      ? 'state-exclusive'
      : raised
        ? 'state-auto'
        : 'state-open'

  const setToNormal = async (pool: string, level: UserAccessLevel) => {
    setBusy(true)
    try {
      await apiRequest('PUT', `/users/${encodeURIComponent(level.user)}/access-level`, { level: 'normal', pool })
      onNotify('info', `${level.user_name} has normal access again`)
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  const link = (to: string, text: string, className: string) => (
    <a
      class={className}
      href={appURL(to)}
      onClick={(e) => {
        e.preventDefault()
        onNavigate(to)
      }}
    >
      {text}
    </a>
  )

  return (
    <section class={`status-strip ${stateClass}`} aria-label="Operational status">
      <div class="status-main">
        {link('/#live-requests', requestsText(status), 'status-link num')}
        {maint.reason && <span class="status-reason">Note: {maint.reason}</span>}
        {raised && (
          <span class="status-access">
            <span class="status-detail">{raised.text}</span>
            {held && <InfoTip text={accessLevelHint(held.level.level)} label="About this access level" />}
            {held && (
              <button
                type="button"
                class="btn sm"
                disabled={busy}
                onClick={() => void setToNormal(held.pool, held.level)}
              >
                Set {held.level.user_name} to Normal
              </button>
            )}
            {raised.more && link('/users', 'Show users', 'btn sm')}
          </span>
        )}
      </div>

      {running.streaming > 0 && (
        <div class="status-right">
          <LiveHoverCard
            trigger={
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
            }
            content={
              <div class="live-hover-rows">
                <div class="live-hover-title">
                  {streamingReqs.length > 0 ? `${streamingReqs.length} streaming now` : 'Streaming active'}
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
        </div>
      )}
    </section>
  )
}
