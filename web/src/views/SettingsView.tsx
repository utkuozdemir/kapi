import { useEffect, useRef, useState } from 'preact/hooks'

import { getConfig, type ConfigSummary, type Status } from '../api'
import { appURL } from '../base'
import { InfoTip } from '../components/InfoTip'
import { KindPill } from '../components/KindPill'
import { formatAge, formatBytes, formatGiB, upstreamTypeLabel } from '../format'
import { copyTextToClipboard } from '../portalBaseUrl'
import { useHashScroll } from '../router'
import { buildURL } from '../urlState'
import { rowKeys } from '../components/rowKeys'

interface SettingsViewProps {
  status: Status
  search?: string
  hash?: string
  nowMs?: number
  onNavigate?: (to: string, replace?: boolean) => void
}

export function SettingsView({ status, search = '', hash = '', nowMs = Date.now(), onNavigate }: SettingsViewProps) {
  const [cfg, setCfg] = useState<ConfigSummary | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [copiedProxy, setCopiedProxy] = useState(false)
  const [expandedUpstreams, setExpandedUpstreams] = useState<Record<string, boolean>>({})
  const manualToggleRef = useRef<string | null>(null)

  const focusedUpstream = new URLSearchParams(search).get('upstream') ?? ''
  useHashScroll(hash, Boolean(cfg))

  useEffect(() => {
    if (!cfg || !focusedUpstream) {
      return
    }
    if (manualToggleRef.current === focusedUpstream) {
      manualToggleRef.current = null
      return
    }
    const upstream = cfg.upstreams.find((u) => u.id === focusedUpstream || u.name === focusedUpstream)
    if (!upstream) {
      return
    }
    setExpandedUpstreams((prev) => (prev[upstream.id] ? prev : { ...prev, [upstream.id]: true }))
    const raf = window.requestAnimationFrame(() => {
      document.getElementById(`upstream-${upstream.id}`)?.scrollIntoView({ behavior: 'smooth', block: 'center' })
    })
    return () => window.cancelAnimationFrame(raf)
  }, [cfg, focusedUpstream])

  const toggleUpstream = (key: string) => {
    const nextExpanded = !expandedUpstreams[key]
    setExpandedUpstreams((prev) => ({ ...prev, [key]: nextExpanded }))
    if (onNavigate) {
      manualToggleRef.current = nextExpanded ? key : null
      onNavigate(buildURL('/settings', { upstream: nextExpanded ? key : undefined }, hash), true)
    }
  }

  const copyProxyURL = async (url: string) => {
    if (await copyTextToClipboard(url)) {
      setCopiedProxy(true)
      window.setTimeout(() => setCopiedProxy(false), 1500)
    }
  }

  useEffect(() => {
    const controller = new AbortController()
    getConfig(controller.signal)
      .then((data) => {
        setCfg(data)
        setError(null)
      })
      .catch((err: unknown) => {
        if (!controller.signal.aborted) {
          setError(err instanceof Error ? err.message : String(err))
        }
      })
    return () => controller.abort()
  }, [])

  if (error) {
    return (
      <section class="panel">
        <div class="empty-state fail">Failed to load configuration: {error}</div>
      </section>
    )
  }

  if (!cfg) {
    return (
      <section class="panel">
        <div class="empty-state">Loading effective configuration...</div>
      </section>
    )
  }

  const { pools, upstreams } = cfg
  const poolNames = Object.fromEntries(pools.map((g) => [g.id, g.name]))
  const statusPoolsById = Object.fromEntries(status.pools.map((g) => [g.id, g]))
  const upstreamNames = Object.fromEntries(upstreams.map((u) => [u.id, u.name]))
  const formatQueueSummary = (timeout?: string) => (timeout ? `on, waits up to ${timeout}` : 'off')
  const liveUpstreamsById = Object.fromEntries(status.upstreams.map((u) => [u.id, u]))
  const formatLiveMemory = (rt?: { memory_used_bytes?: number; memory_limit_bytes?: number; error?: string }) => {
    if (!rt || rt.error) {
      return null
    }
    if (rt.memory_used_bytes !== undefined && rt.memory_limit_bytes !== undefined && rt.memory_limit_bytes > 0) {
      const pct = Math.round((rt.memory_used_bytes / rt.memory_limit_bytes) * 100)
      return `${formatGiB(rt.memory_used_bytes)} / ${formatGiB(rt.memory_limit_bytes)} (${pct}%)`
    }
    if (rt.memory_used_bytes !== undefined) {
      return formatGiB(rt.memory_used_bytes)
    }
    return null
  }
  const instancePanel = (
    <section id="instance" class="panel">
      <div class="panel-head">
        <h2 class="panel-title">
          Instance &amp; Listeners
          <InfoTip
            text="Split listener addresses: proxy for API keys, optional trusted proxy for identity headers, and admin for this console and /metrics."
            label="About listeners"
          />
        </h2>
        <div class="row-actions">
          <a class="btn sm" href={appURL('/api/v1/openapi.yaml')} target="_blank" rel="noopener noreferrer">
            OpenAPI spec
          </a>
          <a class="btn sm" href={appURL('/metrics')} target="_blank" rel="noopener noreferrer">
            Metrics
          </a>
        </div>
      </div>
      <div class="panel-body">
        <dl class="dl" style={{ marginBottom: 0 }}>
          <dt>Version</dt>
          <dd class="mono">{status.version}</dd>
          <dt>Proxy listen</dt>
          <dd class="mono">{cfg.proxy_listen}</dd>
          <dt>Trusted proxy</dt>
          <dd class="mono">{cfg.trusted_proxy_listen || 'disabled'}</dd>
          <dt>Trusted header</dt>
          <dd class="mono">{cfg.trusted_header || '-'}</dd>
          <dt>Trusted name header</dt>
          <dd class="mono">{cfg.trusted_name_header || '-'}</dd>
          <dt>Auto-provision</dt>
          <dd>
            <span class={`pill ${cfg.trusted_auto_provision && cfg.trusted_auto_provision !== 'disabled' ? 'info' : ''}`}>
              {cfg.trusted_auto_provision || 'disabled'}
            </span>
          </dd>
          <dt>MCP role</dt>
          <dd class="mono">{cfg.mcp?.role || 'none (MCP is off)'}</dd>
          <dt>Max body</dt>
          <dd class="mono num">{formatBytes(cfg.max_body_bytes)}</dd>
          <dt>Admin listen</dt>
          <dd class="mono">{cfg.admin_listen}</dd>
          {cfg.admin_hosts && cfg.admin_hosts.length > 0 && (
            <>
              <dt>Admin host names</dt>
              <dd class="mono">{cfg.admin_hosts.join(', ')}</dd>
            </>
          )}
          <dt>State file</dt>
          <dd class="mono">{cfg.state_file || 'in-memory'}</dd>
          <dt>Event storage</dt>
          <dd class="mono">{cfg.storage?.path || 'in-memory (:memory:)'}</dd>
          <dt>Activity buffer</dt>
          <dd class="mono num">{cfg.storage.activity_buffer_size} events</dd>
          <dt>Event retention</dt>
          <dd class="mono">{cfg.storage?.retention || 'none'}</dd>
          {(cfg.ui.proxy_url || status.ui?.proxy_url) && (
            <>
              <dt>Proxy URL</dt>
              <dd class="mono">
                <span style={{ marginRight: '8px' }}>{cfg.ui.proxy_url || status.ui?.proxy_url}</span>
                <button
                  type="button"
                  class="btn sm"
                  onClick={() => void copyProxyURL(cfg.ui.proxy_url || status.ui?.proxy_url || '')}
                >
                  {copiedProxy ? 'Copied' : 'Copy'}
                </button>
              </dd>
            </>
          )}
          {(cfg.ui.dashboard_url || status.ui?.dashboard_url) && (
            <>
              <dt>Dashboard URL</dt>
              <dd class="mono">
                <a
                  href={cfg.ui.dashboard_url || status.ui?.dashboard_url}
                  target="_blank"
                  rel="noopener noreferrer"
                >
                  {cfg.ui.dashboard_url || status.ui?.dashboard_url}
                </a>
              </dd>
            </>
          )}
        </dl>
      </div>
    </section>
  )

  const policyPanel = (
    <section id="policy" class="panel">
      <div class="panel-head">
        <h2 class="panel-title">
          Policy Defaults
          <InfoTip
            text="Declarative defaults loaded from config files, environment variables, and flags. Runtime switches are persisted separately in state.yaml."
            label="About policy defaults"
          />
        </h2>
      </div>
      <div class="panel-body">
        <dl class="dl" style={{ marginBottom: 0 }}>
          <dt>Default access</dt>
          <dd class="mono">{cfg.policy.default_member_access}</dd>
          <dt>
            Default upstreams
            <InfoTip
              text="A model name without an upstream, such as qwen3, leads to the first upstream in this list which has the model."
              label="About default upstreams"
            />
          </dt>
          <dd class="mono">
            {cfg.default_upstreams && cfg.default_upstreams.length > 0 ? cfg.default_upstreams.join(', ') : 'none'}
          </dd>
          {cfg.strip_model_prefixes && cfg.strip_model_prefixes.length > 0 && (
            <>
              <dt>Strip prefixes</dt>
              <dd class="mono">{cfg.strip_model_prefixes.join(', ')}</dd>
            </>
          )}
          <dt>Max user API keys</dt>
          <dd class="mono num">
            {cfg.policy.max_user_api_keys && cfg.policy.max_user_api_keys > 0
              ? cfg.policy.max_user_api_keys
              : 'disabled'}
          </dd>
          {cfg.policy.budgets && Object.keys(cfg.policy.budgets).length > 0 && (
            <>
              <dt>Budgets</dt>
              <dd class="mono">
                {Object.entries(cfg.policy.budgets)
                  .sort(([a], [b]) => a.localeCompare(b))
                  .map(([id, b]) => `${id}: ${b.max_active_time} / ${b.window}${b.enforce ? '' : ' (not enforced by default)'}`)
                  .join(', ')}
              </dd>
            </>
          )}
        </dl>
      </div>
    </section>
  )

  return (
    <div>
          <div class="settings-grid">
            {instancePanel}
            {policyPanel}
          </div>

            <section id="pools" class="panel">
              <div class="panel-head">
                <h2 class="panel-title">
                  Pools
                  <span class="tab-count num">{pools.length}</span>
                  <InfoTip
                    text="Upstreams in the same pool share one queue, the concurrency limit, and the RAM."
                    label="About pools"
                  />
                </h2>
              </div>
              <div class="table-wrap">
                <table class="data">
                  <thead>
                    <tr>
                      <th>Pool</th>
                      <th>Max Concurrency</th>
                      <th>Queue</th>
                      <th>Turn</th>
                      <th>
                        <span class="th-label">
                          RAM limit
                          <InfoTip
                            text="Requests wait for RAM only when the limit is known: from pools.<id>.memory in the config, or reported by oMLX. When it is not set, nothing waits for RAM."
                            label="About the RAM limit"
                          />
                        </span>
                      </th>
                      <th>Upstreams</th>
                    </tr>
                  </thead>
                  <tbody>
                    {pools.map((g) => {
                      const liveG = statusPoolsById[g.id]
                      const effCap = liveG ? liveG.concurrency.max : g.max_concurrent_requests
                      const effTimeout = liveG ? liveG.queue_timeout : g.queue_timeout
                      const isOv = Boolean(liveG?.capacity_overridden)
                      return (
                      <tr key={g.id}>
                        <td>
                          <div class="cell-main">{g.name}</div>
                          {g.name !== g.id && <div class="muted mono cell-sub">{g.id}</div>}
                        </td>
                        <td>
                          <span class={effCap > 0 ? 'mono num' : 'muted'}>
                            {effCap > 0 ? effCap : 'unlimited'}
                          </span>
                          {isOv && (
                            <span class="pill info" style={{ marginLeft: '6px' }}>custom</span>
                          )}
                        </td>
                        <td>
                          <span class={effTimeout ? 'mono num' : 'muted'}>
                            {formatQueueSummary(effTimeout)}
                          </span>
                        </td>
                        <td class="mono num">{g.turn_duration}</td>
                        <td class={g.memory_bytes ? 'mono num' : 'muted'}>
                          {g.memory_bytes ? formatGiB(g.memory_bytes) : 'not set'}
                        </td>
                        <td>
                          {g.upstreams.length > 0 ? (
                            <div class="pill-list">
                              {g.upstreams.map((uid) =>
                                onNavigate ? (
                                  <a
                                    key={uid}
                                    href={appURL(buildURL('/settings', { upstream: uid }))}
                                    class="pill mono link-plain"
                                    onClick={(e) => {
                                      e.preventDefault()
                                      onNavigate(buildURL('/settings', { upstream: uid }))
                                    }}
                                  >
                                    {upstreamNames[uid] ?? uid}
                                  </a>
                                ) : (
                                  <span key={uid} class="pill mono">
                                    {upstreamNames[uid] ?? uid}
                                  </span>
                                ),
                              )}
                            </div>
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
            </section>

          <section id="upstreams" class="panel">
            <div class="panel-head">
              <h2 class="panel-title">
                Upstreams
                <span class="tab-count num">{upstreams.length}</span>
                <InfoTip
                  text="Configured OpenAI-compatible inference servers. Click a row to view its transport limits and timeouts."
                  label="About configured upstreams"
                />
              </h2>
            </div>
            <div class="table-wrap">
              <table class="data table-fixed" style={{ minWidth: '700px' }}>
                <colgroup>
                  <col style={{ width: '24%' }} />
                  <col style={{ width: '14%' }} />
                  <col style={{ width: '13%' }} />
                  <col />
                  <col style={{ width: '110px' }} />
                  <col style={{ width: '48px' }} />
                </colgroup>
                <thead>
                  <tr>
                    <th>Upstream</th>
                    <th>Pool</th>
                    <th>Type</th>
                    <th>URL</th>
                    <th>API Key</th>
                    <th class="right" aria-label="Details" />
                  </tr>
                </thead>
                <tbody>
                  {upstreams.map((u) => {
                    const live = liveUpstreamsById[u.id]
                    const liveMem = formatLiveMemory(live?.runtime)
                    const isFocused = Boolean(focusedUpstream && (u.name === focusedUpstream || u.id === focusedUpstream))
                    const expanded = Boolean(expandedUpstreams[u.id])
                    return (
                      <>
                        <tr
                          id={`upstream-${u.id}`}
                          key={u.id}
                          class={`clickable${isFocused ? ' row-focused' : ''}`}
                          {...rowKeys}
                          onClick={(e) => {
                            const target = e.target as HTMLElement | null
                            if (target?.closest('button, a')) {
                              return
                            }
                            toggleUpstream(u.id)
                          }}
                        >
                          <td>
                            <div class="cell-main">{u.name}</div>
                            {u.name !== u.id && (
                              <div class="muted mono cell-sub">{u.id}</div>
                            )}
                          </td>
                          <td>{poolNames[u.pool] ?? u.pool}</td>
                          <td class="muted">{upstreamTypeLabel(u.type)}</td>
                          <td class="mono">{u.url}</td>
                          <td>
                            {u.has_api_key ? (
                              <span class="pill ok">configured</span>
                            ) : (
                              <span class="muted">none</span>
                            )}
                          </td>
                          <td class="right">
                            <button
                              type="button"
                              class={`row-expand-btn ${expanded ? 'open' : ''}`}
                              aria-expanded={expanded}
                              aria-label={`Toggle transport details for ${u.name}`}
                              onClick={() => toggleUpstream(u.id)}
                            >
                              <svg
                                viewBox="0 0 12 12"
                                width="12"
                                height="12"
                                fill="none"
                                stroke="currentColor"
                                stroke-width="1.6"
                                stroke-linecap="round"
                                stroke-linejoin="round"
                                aria-hidden="true"
                              >
                                <path d="M4.5 2.5L8 6l-3.5 3.5" />
                              </svg>
                            </button>
                          </td>
                        </tr>
                        {expanded && (
                          <tr key={`${u.id}:detail`} class="upstream-detail-row">
                            <td colSpan={6}>
                              <div class="upstream-detail-grid">
                                <div class="upstream-detail-item">
                                  <span class="upstream-detail-label">Health</span>
                                  <span class="upstream-detail-value">
                                    {live?.checked_at ? (
                                      <span class={`pill ${live.healthy ? 'ok' : 'fail'}`}>
                                        {live.healthy ? 'healthy' : 'down'}
                                      </span>
                                    ) : (
                                      <span class="muted">pending</span>
                                    )}
                                    {live?.checked_at && (
                                      <span class="muted num" style={{ marginLeft: '6px', fontSize: '11.5px' }}>
                                        {formatAge(live.checked_at, nowMs)}
                                      </span>
                                    )}
                                  </span>
                                </div>
                                <div class="upstream-detail-item">
                                  <span class="upstream-detail-label">Models</span>
                                  <span class="upstream-detail-value num">
                                    {onNavigate ? (
                                      <a
                                        href={appURL(buildURL('/models', { upstream: u.id }))}
                                        class="link-plain"
                                        onClick={(e) => {
                                          e.preventDefault()
                                          onNavigate(buildURL('/models', { upstream: u.id }))
                                        }}
                                      >
                                        {live?.model_count ?? 0}{' '}
                                        {(live?.model_count ?? 0) === 1 ? 'model' : 'models'}
                                      </a>
                                    ) : (
                                      `${live?.model_count ?? 0}`
                                    )}
                                  </span>
                                </div>
                                {liveMem && (
                                  <div class="upstream-detail-item">
                                    <span class="upstream-detail-label">RAM</span>
                                    <span class="upstream-detail-value mono num">{liveMem}</span>
                                  </div>
                                )}
                                <div class="upstream-detail-item">
                                  <span class="upstream-detail-label">Stream usage</span>
                                  <span class="upstream-detail-value">
                                    {u.inject_stream_usage ? 'inject enabled' : 'pass-through'}
                                  </span>
                                </div>
                                <div class="upstream-detail-item">
                                  <span class="upstream-detail-label">Header timeout</span>
                                  <span class="upstream-detail-value mono">{u.header_timeout}</span>
                                </div>
                                <div class="upstream-detail-item">
                                  <span class="upstream-detail-label">Stream write</span>
                                  <span class="upstream-detail-value mono">{u.stream_write_timeout}</span>
                                </div>
                                {u.default_model_kind && (
                                  <div class="upstream-detail-item">
                                    <span class="upstream-detail-label">Fallback model kind</span>
                                    <span class="upstream-detail-value">
                                      <KindPill kind={u.default_model_kind} />
                                    </span>
                                  </div>
                                )}
                                {u.retry_on_status.length > 0 && (
                                  <div class="upstream-detail-item">
                                    <span class="upstream-detail-label">Retry statuses</span>
                                    <span class="upstream-detail-value mono">
                                      {u.retry_on_status.join(', ')}
                                    </span>
                                  </div>
                                )}
                              </div>
                            </td>
                          </tr>
                        )}
                      </>
                    )
                  })}
                </tbody>
              </table>
            </div>
          </section>

      <section id="users" class="panel">
        <div class="panel-head">
          <h2 class="panel-title">
            Configured Users
            <span class="tab-count num">{cfg.users.length}</span>
            <InfoTip
              text="A user with an identity can also use the trusted listener, without an API key."
              label="About configured users"
            />
          </h2>
        </div>
        <div class="table-wrap">
          <table class="data">
            <thead>
              <tr>
                <th>User</th>
                <th>Role</th>
                <th>Identity</th>
              </tr>
            </thead>
            <tbody>
              {cfg.users.map((u) => (
                <tr key={u.id}>
                  <td>
                    <div class="cell-main">{u.name}</div>
                    {u.name !== u.id && <div class="muted mono cell-sub">{u.id}</div>}
                  </td>
                  <td>{u.role}</td>
                  <td class="mono muted">{u.identity || '-'}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </section>

      <section id="clients" class="panel">
        <div class="panel-head">
          <h2 class="panel-title">
            Configured Clients
            <span class="tab-count num">{cfg.clients.length}</span>
            <InfoTip
              text="Each client has its own API key and belongs to one user. The Control API never returns the keys."
              label="About configured clients"
            />
          </h2>
        </div>
        <div class="table-wrap">
          <table class="data">
            <thead>
              <tr>
                <th>Client ID</th>
                <th>User</th>
                <th>Model Kinds</th>
              </tr>
            </thead>
            <tbody>
              {cfg.clients.map((c) => (
                <tr key={c.id}>
                  <td class="mono">{c.id}</td>
                  <td class="mono">{c.user}</td>
                  <td>
                    {c.model_kinds && c.model_kinds.length > 0 ? (
                      <span class="pill-list">
                        {c.model_kinds.map((k) => (
                          <KindPill key={k} kind={k} />
                        ))}
                      </span>
                    ) : (
                      <span class="muted">all</span>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </section>
    </div>
  )
}
