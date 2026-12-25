import { useState } from 'preact/hooks'

import {
  deleteUpstream,
  type ConfigPool,
  type ConfigSummary,
  type ConfigUpstream,
  type Status,
  type Upstream,
} from '../api'
import { appURL } from '../base'
import { Drawer } from '../components/Drawer'
import { InfoTip } from '../components/InfoTip'
import { KindPill } from '../components/KindPill'
import { OwnerChip } from '../components/OwnerChip'
import { PoolSheet } from '../components/PoolSheet'
import { rowKeys } from '../components/rowKeys'
import { UpstreamSheet, UpstreamTiles } from '../components/UpstreamSheet'
import { Confirm, Sheet } from '../components/Sheet'
import { durationWords, parseDuration } from '../durations'
import { formatAge, formatGiB, upstreamTypeLabel } from '../format'
import { memoryLimit } from '../memorySegments'
import { useHashScroll } from '../router'
import { isProvider, upstreamKind, type UpstreamType } from '../upstreams'
import { useAction } from '../state'
import { buildURL, patchURL } from '../urlState'

interface UpstreamsViewProps {
  status: Status
  config: ConfigSummary | null
  configError: string | null
  search: string
  hash: string
  nowMs: number
  onNavigate: (to: string, replace?: boolean) => void
  onRefresh: () => Promise<void>
  onNotify: (kind: 'ok' | 'info' | 'err', message: string) => void
}

function compactURL(raw: string): string {
  return raw.replace(/^https?:\/\//i, '').replace(/\/$/, '')
}

function upstreamState(live: Upstream | undefined): { tone: string; label: string } {
  if (!live?.checked_at) {
    return { tone: '', label: 'Connecting...' }
  }
  return live.healthy ? { tone: 'ok', label: 'Online' } : { tone: 'fail', label: 'Not reachable' }
}

function modelCount(live: Upstream | undefined): string {
  const n = live?.model_count ?? 0
  return `${n} ${n === 1 ? 'model' : 'models'}`
}

export function UpstreamsView({
  status,
  config,
  configError,
  search,
  hash,
  nowMs,
  onNavigate,
  onRefresh,
  onNotify,
}: UpstreamsViewProps) {
  const params = new URLSearchParams(search)
  const adding = params.get('add')
  const selected = config?.upstreams.find((u) => u.id === params.get('upstream')) ?? null
  const editing = Boolean(selected?.managed && params.get('edit'))
  const editedPool = config?.pools.find((p) => p.id === params.get('pool')) ?? null
  const [removing, setRemoving] = useState<ConfigUpstream | null>(null)
  const removal = useAction()
  useHashScroll(hash, Boolean(config))

  const go = (patch: Record<string, string | null>, replace = false) =>
    onNavigate(patchURL('/upstreams', search, patch), replace)

  if (!config) {
    return (
      <section class="panel">
        <div class={`empty-state${configError ? ' fail' : ''}`}>
          {configError ? `Failed to load the upstreams: ${configError}` : 'Loading the upstreams...'}
        </div>
      </section>
    )
  }

  const liveUpstreams = Object.fromEntries(status.upstreams.map((u) => [u.id, u]))
  const livePools = Object.fromEntries(status.pools.map((p) => [p.id, p]))
  const membersOf = (pool: ConfigPool) => config.upstreams.filter((u) => u.pool === pool.id)
  const pools = config.pools.filter((p) => membersOf(p).length > 0)

  const saved = async (id: string, name: string) => {
    await onRefresh()
    onNotify('ok', adding ? `Added ${name}` : `Saved ${name}`)
    onNavigate(buildURL('/upstreams', { upstream: id }), true)
  }

  const remove = (upstream: ConfigUpstream) =>
    removal.run(async () => {
      await deleteUpstream(upstream.id)
      setRemoving(null)
      onNotify('ok', `Removed ${upstream.name}`)
      onNavigate('/upstreams', true)
      await onRefresh()
    })

  const limitsText = (pool: ConfigPool) => {
    const live = livePools[pool.id]
    const max = live?.concurrency.max ?? pool.max_concurrent_requests
    const wait = parseDuration(live ? live.queue_timeout : pool.queue_timeout)
    const parts = [
      max > 0 ? `${max} ${max === 1 ? 'request' : 'requests'} at the same time` : 'No limit on requests',
      wait > 0 ? `waits up to ${durationWords(wait)}` : 'no waiting',
    ]
    if (pool.memory_bytes) {
      parts.push(`${formatGiB(pool.memory_bytes)} for models`)
    }
    return parts.join(' · ')
  }

  return (
    <div>
      {config.upstreams.length === 0 ? (
        <section class="panel welcome">
          <h2>Add your first upstream</h2>
          <p>
            An upstream is an AI server or the API of a provider. Pick what you use, and kapi finds the models by itself.
          </p>
          <UpstreamTiles onPick={(type) => go({ add: type })} />
        </section>
      ) : (
        <>
          <div class="toolbar">
            <p class="page-lead">An upstream is an AI server or the API of a provider. Upstreams in one pool share a queue and memory.</p>
            <button type="button" class="btn primary" onClick={() => go({ add: 'choose' })}>
              Add upstream
            </button>
          </div>
          {pools.map((pool) => {
            const members = membersOf(pool)
            return (
              <section key={pool.id} id={`pool-${pool.id}`} class="panel upstream-card">
                {members.length > 1 && (
                  <div class="upstream-card-head">
                    <strong>{pool.name}</strong>
                    <span class="muted">Pool</span>
                    <InfoTip
                      label="About pools"
                      text="A pool is for upstreams on the same machine. They share one queue, the settings below and the memory."
                    />
                  </div>
                )}
                {members.map((u) => {
                  const live = liveUpstreams[u.id]
                  const state = upstreamState(live)
                  return (
                    <div
                      key={u.id}
                      class="upstream-row clickable"
                      role="button"
                      aria-label={`Show ${u.name}`}
                      {...rowKeys}
                      onClick={() => go({ upstream: u.id })}
                    >
                      <span class={`dot ${state.tone}`} title={state.label} />
                      <div class="upstream-main">
                        <div class="upstream-name">
                          {u.name}{' '}
                          {u.name !== upstreamTypeLabel(u.type) && (
                            <span class="upstream-type">{upstreamTypeLabel(u.type)}</span>
                          )}
                        </div>
                        <div class={`upstream-sub ${state.tone === 'fail' ? 'fail' : ''}`}>
                          {state.tone === 'fail'
                            ? `Not reachable${live?.error ? `: ${live.error}` : ''}`
                            : compactURL(u.url)}
                        </div>
                      </div>
                      <div class="upstream-facts num">
                        <span>{modelCount(live)}</span>
                        <span class="muted">{u.default_member_access === 'allow' ? 'Members by default' : 'Only admins by default'}</span>
                      </div>
                      <svg class="row-chevron" viewBox="0 0 12 12" width="12" height="12" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                        <path d="M4.5 2.5L8 6l-3.5 3.5" />
                      </svg>
                    </div>
                  )
                })}
                <div class="upstream-card-foot">
                  <span class="num">{limitsText(pool)}</span>
                  {livePools[pool.id]?.capacity_overridden && <span class="pill info">Changed here</span>}
                  <button type="button" class="link-btn" onClick={() => go({ pool: pool.id })}>
                    Edit pool
                  </button>
                </div>
              </section>
            )
          })}
        </>
      )}

      <Drawer
        open={selected !== null}
        title={selected?.name ?? ''}
        subtitle={selected && selected.name !== upstreamTypeLabel(selected.type) ? upstreamTypeLabel(selected.type) : ''}
        onClose={() => {
          if (!editing && !removing) {
            go({ upstream: null })
          }
        }}
      >
        {selected && (
          <UpstreamDetails
            upstream={selected}
            live={liveUpstreams[selected.id]}
            pools={config.pools}
            poolmates={config.upstreams.filter((u) => u.pool === selected.pool && u.id !== selected.id)}
            nowMs={nowMs}
            onEdit={() => go({ edit: '1' })}
            onRemove={() => setRemoving(selected)}
            onNavigate={onNavigate}
          />
        )}
      </Drawer>

      {adding && !upstreamKind(adding) && config.upstreams.length > 0 && (
        <Sheet
          title="Add an upstream"
          subtitle="Where do the models run?"
          closeLabel="Cancel"
          onClose={() => go({ add: null })}
        >
          <UpstreamTiles onPick={(type) => go({ add: type }, true)} />
        </Sheet>
      )}
      {upstreamKind(adding) && (
        <UpstreamSheet
          key={adding}
          initialType={adding as UpstreamType}
          config={config}
          onBack={() => go({ add: 'choose' }, true)}
          onSaved={saved}
          onClose={() => go({ add: null })}
        />
      )}
      {editing && selected && (
        <UpstreamSheet
          key={selected.id}
          initialType={selected.type as UpstreamType}
          upstream={selected}
          config={config}
          onSaved={saved}
          onClose={() => go({ edit: null }, true)}
        />
      )}
      {editedPool && (
        <PoolSheet
          key={editedPool.id}
          pool={editedPool}
          live={livePools[editedPool.id]}
          upstreamNames={membersOf(editedPool).map((u) => u.name)}
          hasMemory={membersOf(editedPool).some((u) => !isProvider(u.type))}
          onSaved={async () => {
            await onRefresh()
            onNotify('ok', 'Saved the pool')
          }}
          onClose={() => go({ pool: null })}
        />
      )}
      {removing && (
        <Confirm
          title={`Remove ${removing.name}?`}
          action="Remove"
          busy={removal.busy}
          error={removal.error}
          onConfirm={() => void remove(removing)}
          onClose={() => setRemoving(null)}
        >
          Its {modelCount(liveUpstreams[removing.id])} disappear from kapi, together with who may use them and their details.
          Running requests to it stop. The activity history stays.
        </Confirm>
      )}
    </div>
  )
}

interface UpstreamDetailsProps {
  upstream: ConfigUpstream
  live?: Upstream
  pools: ConfigPool[]
  poolmates: ConfigUpstream[]
  nowMs: number
  onEdit: () => void
  onRemove: () => void
  onNavigate: (to: string) => void
}

function UpstreamDetails({
  upstream,
  live,
  pools,
  poolmates,
  nowMs,
  onEdit,
  onRemove,
  onNavigate,
}: UpstreamDetailsProps) {
  const state = upstreamState(live)
  const runtime = live?.runtime
  const limit = memoryLimit(upstream.id, runtime?.memory_limit_bytes, pools)
  const modelsURL = buildURL('/models', { upstream: upstream.id })
  return (
    <div>
      <div class="drawer-actions">
        {upstream.managed ? (
          <>
            <button type="button" class="btn sm" onClick={onEdit}>
              Edit
            </button>
            <button type="button" class="btn sm danger" onClick={onRemove}>
              Remove
            </button>
          </>
        ) : (
          <OwnerChip what="upstream" />
        )}
      </div>
      <dl class="dl">
        <dt>Status</dt>
        <dd>
          <span class={state.tone}>{state.label}</span>
          {live?.checked_at && <span class="muted num"> · checked {formatAge(live.checked_at, nowMs)}</span>}
          {live?.error && <div class="cell-sub fail">{live.error}</div>}
        </dd>
        <dt>Address</dt>
        <dd class="mono">{upstream.url}</dd>
        <dt>API key</dt>
        <dd>{upstream.has_api_key ? 'Saved' : 'None'}</dd>
        <dt>Models</dt>
        <dd>
          <a
            href={appURL(modelsURL)}
            onClick={(e) => {
              e.preventDefault()
              onNavigate(modelsURL)
            }}
          >
            {modelCount(live)}
          </a>
          {upstream.models.length > 0 && (
            <div class="pill-list" style={{ marginTop: '4px' }}>
              {upstream.models.map((p) => (
                <span key={p} class="pill mono">
                  {p}
                </span>
              ))}
            </div>
          )}
        </dd>
        <dt>Who can use them by default</dt>
        <dd>
          {upstream.default_member_access === 'allow' ? 'Members' : 'Only admins'}
          <div class="cell-sub">Single models can differ, see the Models page.</div>
        </dd>
        <dt>Model names</dt>
        <dd>
          <span class="mono">{upstream.id}/...</span>
          {upstream.short_names && <div class="cell-sub">Clients can leave out this part.</div>}
        </dd>
        <dt>Pool</dt>
        <dd>
          {poolmates.length > 0 ? `Shared with ${poolmates.map((u) => u.name).join(', ')}` : 'Its own'}
        </dd>
        {runtime?.memory_used_bytes !== undefined && !runtime.error && (
          <>
            <dt>Memory in use</dt>
            <dd class="num">
              {formatGiB(runtime.memory_used_bytes)}
              {limit ? ` of ${formatGiB(limit)}` : ''}
            </dd>
          </>
        )}
        {upstream.default_model_kind && (
          <>
            <dt>Default model kind</dt>
            <dd>
              <KindPill kind={upstream.default_model_kind} />
            </dd>
          </>
        )}
      </dl>
      <details class="more">
        <summary>Settings of the connection</summary>
        <dl class="dl">
          <dt>First answer within</dt>
          <dd class="num">{durationWords(parseDuration(upstream.header_timeout))}</dd>
          <dt>Waits for a slow client</dt>
          <dd class="num">{durationWords(parseDuration(upstream.stream_write_timeout))}</dd>
          <dt>Token counts in streams</dt>
          <dd>{upstream.inject_stream_usage ? 'Asked for by kapi' : 'Only when the client asks'}</dd>
          {upstream.retry_on_status.length > 0 && (
            <>
              <dt>Tried again after</dt>
              <dd class="num">HTTP {upstream.retry_on_status.join(', ')}</dd>
            </>
          )}
        </dl>
        <p class="field-hint">These are only in the config file.</p>
      </details>
    </div>
  )
}
