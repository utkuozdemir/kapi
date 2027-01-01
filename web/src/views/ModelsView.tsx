import { useEffect, useMemo, useState } from 'preact/hooks'

import {
  apiRequest,
  type ConfigSummary,
  type Model,
  type ModelAccess,
  type Status,
  type User,
  type UserModelAccessRule,
} from '../api'
import { appURL } from '../base'
import { InfoTip } from '../components/InfoTip'
import { KindPill } from '../components/KindPill'
import { ModelDetailsSheet } from '../components/ModelDetailsSheet'
import { ModelRuntimeBadge } from '../components/ModelRuntimeBadge'
import { Popover } from '../components/Popover'
import {
  computeScoreRanges,
  formatAge,
  formatTimestamp,
  scoreTone,
  scoreTooltip,
  upstreamDisplayName,
} from '../format'
import { useHashScroll } from '../router'
import { useServerNow } from '../state'
import { rowKeys } from '../components/rowKeys'
import { buildURL, patchURL } from '../urlState'

interface ModelsViewProps {
  status: Status
  config: ConfigSummary | null
  search?: string
  hash?: string
  serverOffsetMs: number
  onNavigate: (to: string, replace?: boolean) => void
  onRefresh: () => Promise<void>
  onNotify: (kind: 'ok' | 'info' | 'err', message: string) => void
}

type ModelSubView = 'catalog' | 'matrix'
type ModelFilter = 'all' | 'members' | 'admin' | 'offline'

export function ModelsView({ status, config, search: routeSearch = '', hash = '', serverOffsetMs, onNavigate, onRefresh, onNotify }: ModelsViewProps) {
  const nowMs = useServerNow(serverOffsetMs, 30_000)
  const urlParams = useMemo(() => new URLSearchParams(routeSearch), [routeSearch])
  const subView: ModelSubView = urlParams.get('view') === 'matrix' ? 'matrix' : 'catalog'
  const rawFilter = urlParams.get('filter')
  const filter: ModelFilter =
    rawFilter === 'members' || rawFilter === 'admin' || rawFilter === 'offline' ? rawFilter : 'all'
  const upstreamFilter = urlParams.get('upstream') ?? ''
  const urlQuery = urlParams.get('q') ?? ''

  const [search, setSearch] = useState(urlQuery)
  const [busyKey, setBusyKey] = useState<string | null>(null)
  const [openCell, setOpenCell] = useState<string | null>(null)
  const [openUserBulk, setOpenUserBulk] = useState<string | null>(null)

  useHashScroll(hash)

  useEffect(() => {
    setSearch(urlQuery)
  }, [urlQuery])

  const setSubView = (next: ModelSubView) => {
    onNavigate(
      patchURL('/models', routeSearch, { view: next === 'matrix' ? 'matrix' : null }, next === 'matrix' ? 'matrix' : 'models'),
      true,
    )
  }

  const setFilter = (next: ModelFilter) => {
    onNavigate(patchURL('/models', routeSearch, { filter: next === 'all' ? null : next }, hash), true)
  }

  const setUpstreamFilter = (next: string) => {
    onNavigate(patchURL('/models', routeSearch, { upstream: next || null }, hash), true)
  }

  const detailsOf = status.models.find((m) => m.id === urlParams.get('details'))
  const setDetails = (id: string | null) => {
    onNavigate(patchURL('/models', routeSearch, { details: id }, hash))
  }

  const memberCount = status.models.filter((m) => m.member_enabled).length
  const adminCount = status.models.length - memberCount
  const showUpstreamCol = status.upstreams.length > 1
  const memberUsers = useMemo(
    () => status.users.filter((u) => u.role === 'member'),
    [status.users],
  )

  const ruleMap = useMemo(() => {
    const map = new Map<string, ModelAccess>()
    for (const r of status.user_model_access) {
      map.set(`${r.user}\0${r.model}`, r.access)
    }
    return map
  }, [status.user_model_access])

  const exceptionsByModel = useMemo(() => {
    const map = new Map<string, { allow: number; deny: number }>()
    for (const r of status.user_model_access) {
      const cur = map.get(r.model) ?? { allow: 0, deny: 0 }
      if (r.access === 'allow') {
        cur.allow++
      } else if (r.access === 'deny') {
        cur.deny++
      }
      map.set(r.model, cur)
    }
    return map
  }, [status.user_model_access])

  const scoreRanges = useMemo(() => computeScoreRanges(status.models), [status.models])
  const totalExceptions = status.user_model_access.length

  const filteredModels = useMemo(() => {
    const q = search.trim().toLowerCase()
    return status.models.filter((m) => {
      if (subView === 'catalog') {
        if (filter === 'offline') {
          return false
        }
        if (filter === 'members' && !m.member_enabled) {
          return false
        }
        if (filter === 'admin' && m.member_enabled) {
          return false
        }
      }
      if (upstreamFilter && m.upstream !== upstreamFilter) {
        return false
      }
      if (!q) {
        return true
      }
      return (
        m.id.toLowerCase().includes(q) ||
        (m.tags ?? []).some((t) => t.toLowerCase().includes(q)) ||
        (m.kind ?? '').toLowerCase().includes(q)
      )
    })
  }, [status.models, search, filter, subView, upstreamFilter])

  const filteredStale = useMemo(() => {
    if (filter === 'members' || filter === 'admin') {
      return []
    }
    const q = search.trim().toLowerCase()
    return status.stale_models.filter((id) => !q || id.toLowerCase().includes(q))
  }, [status.stale_models, search, filter])

  const toggleModel = async (model: Model) => {
    setBusyKey(model.id)
    try {
      await apiRequest('PATCH', '/models', {
        model: model.id,
        member_enabled: !model.member_enabled,
      })
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusyKey(null)
    }
  }

  const setAll = async (enabled: boolean) => {
    setBusyKey('all')
    try {
      await apiRequest('PATCH', '/models', {
        all: true,
        member_enabled: enabled,
      })
      onNotify(
        'ok',
        enabled
          ? 'Default set to Members for all models (per-user exceptions preserved)'
          : 'Default set to Admin only for all models (per-user exceptions preserved)',
      )
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusyKey(null)
    }
  }

  const applyRules = async (rules: UserModelAccessRule[], successMsg: string, key: string) => {
    if (rules.length === 0) {
      return
    }
    setBusyKey(key)
    try {
      await apiRequest('PATCH', '/models/access', { rules })
      setOpenCell(null)
      setOpenUserBulk(null)
      onNotify('ok', successMsg)
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusyKey(null)
    }
  }

  const clearAllExceptions = async () => {
    const rules: UserModelAccessRule[] = status.user_model_access.map((r) => ({
      user: r.user,
      model: r.model,
      access: 'inherit',
    }))
    await applyRules(rules, 'Cleared all per-user model exceptions', 'clear-all')
  }

  const resetModelExceptions = async (modelId: string) => {
    const rules: UserModelAccessRule[] = status.user_model_access
      .filter((r) => r.model === modelId)
      .map((r) => ({ user: r.user, model: r.model, access: 'inherit' }))
    await applyRules(rules, `Reset exceptions for ${modelId}`, `reset:${modelId}`)
  }

  const setUserAllModels = async (user: User, access: ModelAccess) => {
    const rules: UserModelAccessRule[] = status.models.map((m) => ({
      user: user.id,
      model: m.id,
      access,
    }))
    const label = access === 'inherit' ? 'default' : access
    await applyRules(rules, `Set all models to ${label} for ${user.name}`, `col:${user.id}`)
  }

  const pruneModel = async (modelId: string) => {
    setBusyKey(`prune:${modelId}`)
    try {
      await apiRequest('DELETE', `/models?model=${encodeURIComponent(modelId)}`)
      onNotify('info', `Pruned ${modelId}`)
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusyKey(null)
    }
  }

  return (
    <div>
      {config && detailsOf && (
        <ModelDetailsSheet
          key={detailsOf.id}
          model={detailsOf}
          config={config}
          onSaved={async () => {
            await onRefresh()
            onNotify('ok', `Saved the details of ${detailsOf.id}`)
          }}
          onClose={() => setDetails(null)}
        />
      )}
      <div class="toolbar">
        <div class="toolbar-group">
          <div class="seg" role="group" aria-label="Models view">
            <button type="button" aria-pressed={subView === 'catalog'} onClick={() => setSubView('catalog')}>
              Catalog
            </button>
            <button type="button" aria-pressed={subView === 'matrix'} onClick={() => setSubView('matrix')}>
              Access matrix{totalExceptions > 0 ? ` (${totalExceptions})` : ''}
            </button>
          </div>

          <input
            id="models-search"
            name="models-search"
            type="search"
            class="input sm"
            placeholder="Filter models or tags..."
            value={search}
            onInput={(e) => {
              const val = (e.currentTarget).value
              setSearch(val)
              onNavigate(patchURL('/models', routeSearch, { q: val || null }, hash), true)
            }}
          />

          {(showUpstreamCol || upstreamFilter) && (
            <select
              id="models-upstream"
              class="select sm"
              aria-label="Filter by upstream"
              value={upstreamFilter}
              onChange={(e) => setUpstreamFilter((e.currentTarget).value)}
            >
              <option value="">All upstreams</option>
              {status.upstreams.map((u) => (
                <option key={u.id} value={u.id}>
                  {u.name}
                </option>
              ))}
            </select>
          )}

          {subView === 'catalog' && (
            <div class="seg" role="group" aria-label="Model filter">
              <button type="button" aria-pressed={filter === 'all'} onClick={() => setFilter('all')}>
                All ({status.models.length})
              </button>
              <button type="button" aria-pressed={filter === 'members'} onClick={() => setFilter('members')}>
                Members ({memberCount})
              </button>
              <button type="button" aria-pressed={filter === 'admin'} onClick={() => setFilter('admin')}>
                Admin only ({adminCount})
              </button>
              {status.stale_models.length > 0 && (
                <button type="button" aria-pressed={filter === 'offline'} onClick={() => setFilter('offline')}>
                  Offline ({status.stale_models.length})
                </button>
              )}
            </div>
          )}
        </div>

        <div class="toolbar-group">
          {subView === 'catalog' && (
            <>
              <button
                type="button"
                class="btn sm"
                title="Sets the global default for all discovered models. Per-user exceptions are preserved."
                disabled={busyKey !== null || status.models.length === 0}
                onClick={() => void setAll(true)}
              >
                Default: Members (all)
              </button>
              <button
                type="button"
                class="btn sm"
                title="Sets the global default for all discovered models. Per-user exceptions are preserved."
                disabled={busyKey !== null || status.models.length === 0}
                onClick={() => void setAll(false)}
              >
                Default: Admin only (all)
              </button>
            </>
          )}
          {totalExceptions > 0 && (
            <button
              type="button"
              class="btn sm danger"
              disabled={busyKey !== null}
              onClick={() => void clearAllExceptions()}
            >
              Clear exceptions ({totalExceptions})
            </button>
          )}
        </div>
      </div>

      {subView === 'catalog' ? (
        <section id="models" class="panel">
          <div class="table-wrap">
            <table class="data">
              <thead>
                <tr>
                  <th>Model</th>
                  <th>
                    <span class="th-label">
                      Kind
                      <InfoTip
                        text="Workload type of the model (chat, embedding, image, audio, rerank, or decision)."
                        label="About model kind"
                      />
                    </span>
                  </th>
                  {showUpstreamCol && <th>Upstream</th>}
                  <th>Tags</th>
                  <th>
                    <span class="th-label">
                      Scores
                      <InfoTip
                        text="Optional benchmark scores, see the details of a model. Hover a pill to see the full breakdown, rank, and source."
                        label="About model scores"
                      />
                    </span>
                  </th>
                  <th>
                    <span class="th-label">
                      Default Access
                      <InfoTip
                        text="Baseline access for member users. Admin users can always access every model."
                        label="About default model access"
                      />
                    </span>
                  </th>
                  <th>
                    <span class="th-label">
                      Exceptions
                      <InfoTip
                        text="Per-user Allow or Deny overrides that take precedence over the model default."
                        label="About model access exceptions"
                      />
                    </span>
                  </th>
                  <th class="right">Last Used</th>
                </tr>
              </thead>
              <tbody>
                {filteredModels.length === 0 && filteredStale.length === 0 ? (
                  <tr>
                    <td colSpan={showUpstreamCol ? 8 : 7} class="empty-state">
                      No matching models.
                    </td>
                  </tr>
                ) : (
                  <>
                    {filteredModels.map((m) => {
                      const tip = m.scores ? scoreTooltip(m.scores) : ''
                      const ex = exceptionsByModel.get(m.id)
                      return (
                        <tr
                          key={m.id}
                          class="clickable"
                          title="Show and edit the details"
                          {...rowKeys}
                          onClick={(e) => {
                            if (!(e.target as HTMLElement).closest('a, button')) {
                              setDetails(m.id)
                            }
                          }}
                        >
                          <td>
                            <div class="model-cell">
                              {m.url ? (
                                <a
                                  class="mono"
                                  href={m.url}
                                  target="_blank"
                                  rel="noopener noreferrer"
                                  title={m.url}
                                >
                                  {m.id}
                                </a>
                              ) : (
                                <span class="mono">{m.id}</span>
                              )}
                              <ModelRuntimeBadge runtime={m.runtime} />
                              <button type="button" class="link-btn" onClick={() => setDetails(m.id)}>
                                Details
                              </button>
                            </div>
                          </td>
                          <td>
                            <KindPill kind={m.kind} />
                          </td>
                          {showUpstreamCol && (
                            <td class="mono muted" title={m.upstream}>
                              <a
                                href={appURL(buildURL('/upstreams', { upstream: m.upstream }))}
                                class="link-plain"
                                onClick={(e) => {
                                  e.preventDefault()
                                  onNavigate(buildURL('/upstreams', { upstream: m.upstream }))
                                }}
                              >
                                {upstreamDisplayName(m.upstream, status.upstreams)}
                              </a>
                            </td>
                          )}
                          <td>
                            {m.tags && m.tags.length > 0 ? (
                              <div class="pill-list">
                                {m.tags.map((tag) => (
                                  <span key={tag} class="pill">
                                    {tag}
                                  </span>
                                ))}
                              </div>
                            ) : (
                              <span class="muted">-</span>
                            )}
                          </td>
                          <td title={tip || undefined}>
                            {m.scores ? (
                              m.scores.url ? (
                                <a
                                  class="pill-list scores"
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
                                <div class="pill-list scores">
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
                          <td>
                            <button
                              type="button"
                              class="switch-btn"
                              role="switch"
                              aria-checked={m.member_enabled}
                              aria-label={`Default member access for ${m.id}`}
                              title={
                                m.member_access_changed_at
                                  ? `Changed ${formatAge(m.member_access_changed_at, nowMs)} (${formatTimestamp(m.member_access_changed_at)})`
                                  : undefined
                              }
                              disabled={busyKey === m.id || busyKey === 'all'}
                              onClick={() => void toggleModel(m)}
                            >
                              <span class="switch-track">
                                <span class="switch-thumb" />
                              </span>
                              <span>{m.member_enabled ? 'Members' : 'Only admins'}</span>
                            </button>
                          </td>
                          <td>
                            {ex && (ex.allow > 0 || ex.deny > 0) ? (
                              <button
                                type="button"
                                class="btn sm"
                                onClick={() => {
                                  onNavigate(patchURL('/models', routeSearch, { view: 'matrix', q: m.id }, 'matrix'), true)
                                }}
                              >
                                {ex.allow > 0 && <span class="ok">+{ex.allow} allow</span>}
                                {ex.deny > 0 && <span class="fail">-{ex.deny} deny</span>}
                              </button>
                            ) : (
                              <span class="muted">-</span>
                            )}
                          </td>
                          <td class="right muted num">
                            {m.last_used ? formatAge(m.last_used, nowMs) : '-'}
                          </td>
                        </tr>
                      )
                    })}

                    {filteredStale.map((id) => (
                      <tr key={`stale:${id}`} class="row-offline">
                        <td class="mono">{id}</td>
                        <td>
                          <span class="badge warn">OFFLINE</span>
                        </td>
                        <td colSpan={showUpstreamCol ? 4 : 3} class="muted">
                          Known from before, but its upstream does not have it now
                        </td>
                        <td>
                          <button
                            type="button"
                            class="btn sm danger"
                            disabled={busyKey === `prune:${id}`}
                            onClick={() => void pruneModel(id)}
                          >
                            Prune
                          </button>
                        </td>
                        <td class="right muted">-</td>
                      </tr>
                    ))}
                  </>
                )}
              </tbody>
            </table>
          </div>
        </section>
      ) : (
        <section id="matrix" class="panel">
          <div class="panel-head">
            <h2 class="panel-title">
              Per-User Model Access Matrix
              <InfoTip
                text="Admin users always have access to every model. Default follows the global setting of the model, on or off for members. Allow and Deny override it for one user."
                label="About access matrix"
              />
            </h2>
            <span class="cell-sub">
              Admin users always have access to every model. Click any cell to set Default, Allow, or Deny.
            </span>
          </div>
          {memberUsers.length === 0 ? (
            <div class="empty-state">No member users configured.</div>
          ) : filteredModels.length === 0 ? (
            <div class="empty-state">No matching models.</div>
          ) : (
            <div class="table-wrap">
              <table class="data table-fixed" style={{ minWidth: `${426 + memberUsers.length * 136}px` }}>
                <colgroup>
                  <col />
                  <col style={{ width: '136px' }} />
                  {memberUsers.map((u) => (
                    <col key={u.id} style={{ width: '136px' }} />
                  ))}
                  <col style={{ width: '90px' }} />
                </colgroup>
                <thead>
                  <tr>
                    <th>Model</th>
                    <th>Global Default</th>
                    {memberUsers.map((u) => (
                      <th key={u.id}>
                        <div class="matrix-col-head">
                          <span>{u.name}</span>
                          <Popover
                            open={openUserBulk === u.id}
                            onClose={() => setOpenUserBulk(null)}
                            trigger={
                              <button
                                type="button"
                                class="btn sm"
                                style={{ minHeight: '20px', padding: '0 5px', fontSize: '11px' }}
                                aria-label={`Bulk actions for ${u.name}`}
                                onClick={() => setOpenUserBulk(openUserBulk === u.id ? null : u.id)}
                              >
                                ...
                              </button>
                            }
                          >
                            <div class="popover-title">All models for {u.name}</div>
                            <div class="choice-list">
                              <button
                                type="button"
                                class="choice-btn"
                                disabled={busyKey !== null}
                                onClick={() => void setUserAllModels(u, 'allow')}
                              >
                                <span>Allow all</span>
                                <span class="ok">override</span>
                              </button>
                              <button
                                type="button"
                                class="choice-btn"
                                disabled={busyKey !== null}
                                onClick={() => void setUserAllModels(u, 'deny')}
                              >
                                <span>Deny all</span>
                                <span class="fail">override</span>
                              </button>
                              <button
                                type="button"
                                class="choice-btn"
                                disabled={busyKey !== null}
                                onClick={() => void setUserAllModels(u, 'inherit')}
                              >
                                <span>Default for all</span>
                                <span class="muted">no override</span>
                              </button>
                            </div>
                          </Popover>
                        </div>
                      </th>
                    ))}
                    <th class="right">Row</th>
                  </tr>
                </thead>
                <tbody>
                  {filteredModels.map((m) => {
                    const ex = exceptionsByModel.get(m.id)
                    const hasRowEx = Boolean(ex && (ex.allow > 0 || ex.deny > 0))
                    return (
                      <tr key={m.id}>
                        <td class="mono">{m.id}</td>
                        <td>
                          <span class={`pill ${m.member_enabled ? 'ok' : ''}`}>
                            {m.member_enabled ? 'Members' : 'Only admins'}
                          </span>
                        </td>
                        {memberUsers.map((u) => {
                          const cellKey = `${u.id}\0${m.id}`
                          const override = ruleMap.get(cellKey) ?? 'inherit'
                          const defaultState = m.member_enabled ? 'on' : 'off'
                          const btnClass =
                            override === 'allow'
                              ? 'matrix-cell-btn override-allow'
                              : override === 'deny'
                                ? 'matrix-cell-btn override-deny'
                                : 'matrix-cell-btn'
                          const label =
                            override === 'allow'
                              ? 'Allow'
                              : override === 'deny'
                                ? 'Deny'
                                : `Default (${defaultState})`

                          return (
                            <td key={u.id}>
                              <Popover
                                open={openCell === cellKey}
                                onClose={() => setOpenCell(null)}
                                align="left"
                                trigger={
                                  <button
                                    type="button"
                                    class={btnClass}
                                    disabled={busyKey === cellKey}
                                    onClick={() => setOpenCell(openCell === cellKey ? null : cellKey)}
                                  >
                                    {label}
                                  </button>
                                }
                              >
                                <div class="popover-title">
                                  {u.name} · {m.id}
                                </div>
                                <div class="choice-list">
                                  <button
                                    type="button"
                                    class={`choice-btn ${override === 'inherit' ? 'selected' : ''}`}
                                    disabled={busyKey !== null}
                                    onClick={() =>
                                      void applyRules(
                                        [{ user: u.id, model: m.id, access: 'inherit' }],
                                        `${u.name} uses the default for ${m.id}`,
                                        cellKey,
                                      )
                                    }
                                  >
                                    <span>Default</span>
                                    <span class="muted">{defaultState}</span>
                                  </button>
                                  <button
                                    type="button"
                                    class={`choice-btn ${override === 'allow' ? 'selected' : ''}`}
                                    disabled={busyKey !== null}
                                    onClick={() =>
                                      void applyRules(
                                        [{ user: u.id, model: m.id, access: 'allow' }],
                                        `Allowed ${m.id} for ${u.name}`,
                                        cellKey,
                                      )
                                    }
                                  >
                                    <span>Allow</span>
                                    <span class="ok">override</span>
                                  </button>
                                  <button
                                    type="button"
                                    class={`choice-btn ${override === 'deny' ? 'selected' : ''}`}
                                    disabled={busyKey !== null}
                                    onClick={() =>
                                      void applyRules(
                                        [{ user: u.id, model: m.id, access: 'deny' }],
                                        `Denied ${m.id} for ${u.name}`,
                                        cellKey,
                                      )
                                    }
                                  >
                                    <span>Deny</span>
                                    <span class="fail">override</span>
                                  </button>
                                </div>
                              </Popover>
                            </td>
                          )
                        })}
                        <td class="right">
                          {hasRowEx ? (
                            <button
                              type="button"
                              class="btn sm"
                              disabled={busyKey !== null}
                              onClick={() => void resetModelExceptions(m.id)}
                            >
                              Reset
                            </button>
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
      )}
    </div>
  )
}
