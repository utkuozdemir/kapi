import { useEffect, useState } from 'preact/hooks'

import { cancelableRequests, raisedAccessLevels, waitBlockers } from '../accessLevels'
import { APIError, apiRequest, listActivity, type ActivityEvent, type ConfigSummary, type Status } from '../api'
import { appURL } from '../base'
import { Announcements } from '../components/Announcements'
import { AnnouncementSheet } from '../components/AnnouncementSheet'
import { InfoTip } from '../components/InfoTip'
import { LiveHoverCard } from '../components/LiveHoverCard'
import { OverviewPulse } from '../components/OverviewPulse'
import { ReasonPill } from '../components/ReasonPill'
import { SetupChecklist } from '../components/SetupChecklist'
import { UpstreamRuntimePanel } from '../components/UpstreamRuntimePanel'
import { formatAge, formatElapsedMs, formatElapsedSince, formatTokens, timeUntil, waitReasonDescription, waitReasonLabel } from '../format'
import { useHashScroll } from '../router'
import { useServerNow } from '../state'
import { patchURL } from '../urlState'
import { rowKeys } from '../components/rowKeys'

interface OverviewViewProps {
  status: Status
  config: ConfigSummary | null
  version: number
  search?: string
  hash?: string
  serverOffsetMs: number
  onNavigate: (to: string, replace?: boolean) => void
  onRefresh: () => Promise<void>
  onNotify: (kind: 'ok' | 'info' | 'err', message: string) => void
}

export function OverviewView({ status, config, version, search = '', hash = '', serverOffsetMs, onNavigate, onRefresh, onNotify }: OverviewViewProps) {
  const hasLiveTimers = status.requests.length > 0 || (status.queue?.length ?? 0) > 0
  const nowMs = useServerNow(serverOffsetMs, hasLiveTimers ? 1000 : 30_000)
  useHashScroll(hash)
  const [recent, setRecent] = useState<ActivityEvent[]>([])
  const [totalRetained, setTotalRetained] = useState(0)
  const [busyId, setBusyId] = useState<number | 'all' | null>(null)

  useEffect(() => {
    const controller = new AbortController()
    listActivity({ limit: 10, sort: 'newest' }, controller.signal)
      .then((page) => {
        setRecent(page.events)
        setTotalRetained(page.total)
      })
      .catch(() => {
        // Keep previous preview on transient poll failure.
      })
    return () => controller.abort()
  }, [version])

  const cancelRequest = async (id: number) => {
    setBusyId(id)
    try {
      await apiRequest('DELETE', `/requests/${id}`)
      onNotify('info', `Canceled request #${id}`)
      await onRefresh()
    } catch (err: unknown) {
      if (err instanceof APIError && err.status === 404) {
        onNotify('info', `Request #${id} already finished`)
        await onRefresh()
      } else {
        onNotify('err', err instanceof Error ? err.message : String(err))
      }
    } finally {
      setBusyId(null)
    }
  }

  const cancelAll = async () => {
    setBusyId('all')
    try {
      const result = await apiRequest<{ canceled: number }>('DELETE', '/requests')
      onNotify('info', `Canceled ${result.canceled} request(s)`)
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusyId(null)
    }
  }

  const resumeUser = async (userId: string, name: string) => {
    try {
      await apiRequest('DELETE', `/users/${encodeURIComponent(userId)}/pause`)
      onNotify('ok', `Resumed ${name}`)
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    }
  }

  const urlParams = new URLSearchParams(search)
  const isAddingAnnouncement = urlParams.get('add') === 'announcement'
  const editedAnnouncement = status.announcements.find((a) => a.id === urlParams.get('announcement'))
  const openAnnouncement = (patch: { add?: string; announcement?: string }) =>
    onNavigate(patchURL('/', search, { add: null, announcement: null, ...patch }, hash))

  const pausedUsers = status.users.filter((u) => Boolean(u.pause))
  const showHolds = pausedUsers.length > 0 || status.stale_models.length > 0
  const queue = status.queue ?? []
  const cancelable = cancelableRequests(status).length
  const levels = status.pools.flatMap(raisedAccessLevels)
  const cancelHint =
    status.maintenance.enabled || levels.length === 0
      ? 'Stops all running requests'
      : levels.some((l) => l.level === 'exclusive')
        ? 'Stops all running requests, except those of the user with exclusive access'
        : 'Stops all running requests, except those of users with high or top access'
  const totalLive = status.requests.length + queue.length
  const pools = status.pools
  const isMultiPool = pools.length > 1
  const poolNames = Object.fromEntries(pools.map((g) => [g.id, g.name]))

  const formatWaitBudget = (queuedAt: string, timeoutAt: string) => {
    const startMs = Date.parse(queuedAt)
    const endMs = Date.parse(timeoutAt)
    if (!Number.isFinite(startMs) || !Number.isFinite(endMs) || endMs <= startMs) {
      return ''
    }
    return formatElapsedMs(endMs - startMs)
  }

  // An empty installation has nothing else to show.
  if (config?.upstreams.length === 0) {
    return <SetupChecklist status={status} config={config} onNavigate={onNavigate} />
  }

  return (
    <div>
      {showHolds && (
        <div class="holds-strip" aria-label="Active holds and notices">
          {pausedUsers.map((u) => (
            <div key={u.id} class="hold-chip">
              <span class="badge warn">PAUSED</span>
              <span>
                <strong>{u.name}</strong>
                {u.pause?.reason ? ` (${u.pause.reason})` : ''}
              </span>
              <button
                type="button"
                class="btn sm"
                onClick={() => void resumeUser(u.id, u.name)}
              >
                Resume
              </button>
            </div>
          ))}
          {status.stale_models.length > 0 && (
            <div class="hold-chip">
              <span class="badge warn">{status.stale_models.length} OFFLINE</span>
              <span class="muted">stale model(s) in stored state</span>
              <button type="button" class="btn sm" onClick={() => onNavigate('/models?filter=offline')}>
                Review
              </button>
            </div>
          )}
        </div>
      )}

      <Announcements
        announcements={status.announcements}
        nowMs={nowMs}
        search={search}
        hash={hash}
        onNavigate={onNavigate}
        onAdd={() => openAnnouncement({ add: 'announcement' })}
        onEdit={(id) => openAnnouncement({ announcement: id })}
      />
      {(isAddingAnnouncement || editedAnnouncement) && (
        <AnnouncementSheet
          key={editedAnnouncement?.id}
          announcement={editedAnnouncement}
          nowMs={nowMs}
          onDone={async (message) => {
            await onRefresh()
            onNotify('ok', message)
            openAnnouncement({})
          }}
          onClose={() => openAnnouncement({})}
        />
      )}

      {config && <SetupChecklist status={status} config={config} onNavigate={onNavigate} />}

      <UpstreamRuntimePanel status={status} onNavigate={onNavigate} />

      <section id="live-requests" class="panel" aria-label="Live requests">
        <div class="panel-head">
          <h2 class="panel-title">
            Live Requests
            <span class="tab-count num">{status.requests.length}</span>
            {queue.length > 0 && (
              <span class="tab-count warn num">{queue.length} queued</span>
            )}
            <InfoTip
              text="Inference requests currently running or waiting in the queue. Cancel stops one request."
              label="About live requests"
            />
          </h2>
          {cancelable > 0 && (
            <button
              type="button"
              class="btn sm danger"
              disabled={busyId === 'all'}
              title={cancelHint}
              onClick={() => void cancelAll()}
            >
              {cancelable < status.requests.length ? 'Cancel others' : 'Cancel requests'} ({cancelable})
            </button>
          )}
        </div>
        {totalLive === 0 ? (
          <div class="empty-state">No active or queued inference requests.</div>
        ) : (
          <div class="table-wrap">
            <table class="data table-fixed live-requests">
              <colgroup>
                <col style={{ width: '15%' }} />
                <col style={{ width: '15%' }} />
                <col />
                <col style={{ width: '260px' }} />
                <col style={{ width: '136px' }} />
                <col style={{ width: '84px' }} />
              </colgroup>
              <thead>
                <tr>
                  <th>User</th>
                  <th>Client</th>
                  <th>Model</th>
                  <th>Status</th>
                  <th class="right">Elapsed</th>
                  <th class="right">Action</th>
                </tr>
              </thead>
              <tbody>
                {status.requests.map((req) => {
                  const firstMs = req.first_token_at ? Date.parse(req.first_token_at) : 0
                  const startMs = Date.parse(req.started_at)
                  const streamed = req.streamed_tokens ?? 0
                  const isStreaming = firstMs > 0 || streamed > 0
                  const ttftMs = firstMs > 0 && Number.isFinite(startMs) ? Math.max(0, firstMs - startMs) : null
                  const streamDurSec = firstMs > 0 ? Math.max(0, (nowMs - firstMs) / 1000) : 0
                  const rate = streamDurSec >= 1 && streamed > 0 ? Math.round(streamed / streamDurSec) : null
                  return (
                    <tr key={req.id}>
                      <td class="cell-main cell-ellipsis">{req.user_name}</td>
                      <td class="mono muted cell-ellipsis">{req.client}</td>
                      <td>
                        <div class="mono cell-ellipsis" title={req.model}>{req.model}</div>
                        {isMultiPool && req.pool && (
                          <div class="cell-sub">{poolNames[req.pool] ?? req.pool}</div>
                        )}
                      </td>
                      <td>
                        <LiveHoverCard
                          trigger={
                            <span class="live-stage num">
                              <span
                                class={`live-pulse-dot ${isStreaming ? 'streaming' : 'waiting'}`}
                                aria-hidden="true"
                              />
                              {isStreaming ? (
                                <>
                                  <span class="ok">Streaming</span>
                                  {streamed > 0 && (
                                    <span class="muted">· {streamed.toLocaleString()} chunks</span>
                                  )}
                                </>
                              ) : (
                                <span class="warn">In progress</span>
                              )}
                            </span>
                          }
                          content={
                            <div class="live-hover-rows">
                              <div class="live-hover-title">
                                {isStreaming ? 'Streaming response' : 'Waiting for first token'}
                              </div>
                              {ttftMs !== null && (
                                <div class="live-hover-row">
                                  <span class="muted">TTFT</span>
                                  <span class="num">{formatElapsedMs(ttftMs)}</span>
                                </div>
                              )}
                              {isStreaming && rate !== null && (
                                <div class="live-hover-row">
                                  <span class="muted">Rate</span>
                                  <span class="num">~{rate} chunks/s</span>
                                </div>
                              )}
                              <div class="live-hover-row">
                                <span class="muted">Elapsed</span>
                                <span class="num">{formatElapsedSince(req.started_at, nowMs)}</span>
                              </div>
                              {req.upstream && (
                                <div class="live-hover-row">
                                  <span class="muted">Upstream</span>
                                  <span class="mono">{req.upstream}</span>
                                </div>
                              )}
                              {isStreaming && (
                                <div class="live-hover-foot muted">
                                  1 SSE chunk is roughly 1 to 4 tokens. Exact counts arrive when finished.
                                </div>
                              )}
                            </div>
                          }
                        />
                      </td>
                      <td class="right mono num">{formatElapsedSince(req.started_at, nowMs)}</td>
                      <td class="right">
                        <button
                          type="button"
                          class="btn sm danger"
                          disabled={busyId === req.id}
                          onClick={() => void cancelRequest(req.id)}
                        >
                          Cancel
                        </button>
                      </td>
                    </tr>
                  )
                })}
                {queue.map((q) => {
                  const budget = formatWaitBudget(q.queued_at, q.timeout_at)
                  const blockers = waitBlockers(q, pools.find((p) => p.id === q.pool))
                  const goesFirst = timeUntil(q.goes_first_at, nowMs)
                  return (
                    <tr key={q.id} class="queued-row">
                      <td class="cell-main cell-ellipsis">{q.user_name}</td>
                      <td class="mono muted cell-ellipsis">{q.client}</td>
                      <td>
                        <div class="mono cell-ellipsis" title={q.model}>{q.model}</div>
                        {isMultiPool && q.pool && (
                          <div class="cell-sub">{poolNames[q.pool] ?? q.pool}</div>
                        )}
                      </td>
                      <td>
                        <LiveHoverCard
                          trigger={
                            <span class="live-stage num">
                              <span class="live-pulse-dot queued" aria-hidden="true" />
                              <button type="button" class="wait-reason cell-ellipsis">
                                {waitReasonLabel(q.reason)}
                              </button>
                            </span>
                          }
                          content={
                            <div class="live-hover-rows">
                              <div class="live-hover-title">{waitReasonLabel(q.reason)}</div>
                              {blockers.length > 0 ? (
                                blockers.map((b) => <div key={b} class="wait-blocker">{b}</div>)
                              ) : (
                                <div>{waitReasonDescription(q.reason)}</div>
                              )}
                              {goesFirst && (
                                <div class="live-hover-row">
                                  <span class="muted">Moves up in line</span>
                                  <span class="num">{goesFirst}</span>
                                </div>
                              )}
                              <div class="live-hover-row">
                                <span class="muted">Gives up</span>
                                <span class="num">{timeUntil(q.timeout_at, nowMs)}</span>
                              </div>
                            </div>
                          }
                        />
                        {blockers[0] && (
                          <div class="cell-sub wait-blocker">
                            {blockers[0]}
                            {blockers.length > 1 && ` (+${blockers.length - 1} more)`}
                          </div>
                        )}
                      </td>
                      <td class="right mono num muted">
                        {formatElapsedSince(q.queued_at, nowMs)}
                        {budget ? ` / ${budget}` : ''}
                      </td>
                      <td class="right">
                        <button
                          type="button"
                          class="btn sm danger"
                          disabled={busyId === q.id}
                          onClick={() => void cancelRequest(q.id)}
                        >
                          Cancel
                        </button>
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </section>

      <OverviewPulse mode="admin" onNavigate={onNavigate} />

      <section id="recent-activity" class="panel" aria-label="Recent activity">
        <div class="panel-head">
          <h2 class="panel-title">
            Recent Activity
            <span class="tab-count num">{totalRetained}</span>
            <InfoTip
              text="Latest requests retained in the activity buffer. Click any row to open its full metadata in Activity."
              label="About recent activity"
            />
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
        {recent.length === 0 ? (
          <div class="empty-state">No requests recorded yet.</div>
        ) : (
          <div class="table-wrap">
            <table class="data table-fixed" style={{ minWidth: '860px' }}>
              <colgroup>
                <col style={{ width: '92px' }} />
                <col style={{ width: '18%' }} />
                <col />
                <col style={{ width: '185px' }} />
                <col style={{ width: '88px' }} />
                <col style={{ width: '124px' }} />
              </colgroup>
              <thead>
                <tr>
                  <th>Time</th>
                  <th>User</th>
                  <th>Model</th>
                  <th>Result</th>
                  <th class="right">Duration</th>
                  <th class="right">
                    <span class="th-label" style={{ justifyContent: 'flex-end' }}>
                      Tokens
                      <InfoTip
                        text="Total input tokens (cached plus uncached) and output tokens."
                        label="About token counts"
                      />
                    </span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {recent.map((ev) => {
                  const statusTone = ev.denied ? 'warn' : ev.status >= 400 ? 'fail' : 'ok'
                  const tokText =
                    (ev.input_tokens ?? 0) > 0 || (ev.output_tokens ?? 0) > 0
                      ? `${formatTokens(ev.input_tokens)} / ${formatTokens(ev.output_tokens)}`
                      : '-'
                  return (
                    <tr
                      key={ev.id}
                      class="clickable"
                      {...rowKeys}
                      onClick={() => onNavigate(`/activity?id=${ev.id}`)}
                    >
                      <td class="muted num">{formatAge(ev.at, nowMs)}</td>
                      <td>
                        <div class="cell-main">{ev.user_name || ev.user}</div>
                        <div class="cell-sub mono">{ev.client}</div>
                      </td>
                      <td class="mono">{ev.model || '-'}</td>
                      <td>
                        <div class="pill-list">
                          <span class={`badge ${statusTone} num`}>{ev.status}</span>
                          {ev.reason && <ReasonPill reason={ev.reason} detail={ev.reason_detail} />}
                        </div>
                      </td>
                      <td class="right mono num">{ev.duration_ms ? formatElapsedMs(ev.duration_ms) : '-'}</td>
                      <td class="right mono num">{tokText}</td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </section>
    </div>
  )
}
