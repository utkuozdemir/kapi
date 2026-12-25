import { useState } from 'preact/hooks'

import { formatGiB, upstreamTypeLabel } from '../format'
import { buildMemorySegments, type MemorySegment } from '../memorySegments'
import { usePortal } from '../portal'
import { buildURL } from '../urlState'
import { InfoTip } from './InfoTip'
import { LiveHoverCard } from './LiveHoverCard'

interface UpstreamRuntimePanelProps {
  status: {
    upstreams: {
      id: string
      name: string
      type?: string
      runtime?: { memory_used_bytes?: number; memory_limit_bytes?: number; error?: string }
    }[]
    models: {
      id: string
      upstream: string
      runtime?: { state: 'loaded' | 'loading' | 'unloaded'; memory_bytes?: number }
    }[]
  }
  portal?: boolean
  onNavigate?: (to: string) => void
}

export function UpstreamRuntimePanel({ status, portal = false, onNavigate }: UpstreamRuntimePanelProps) {
  const { href } = usePortal()
  const upstreamURL = (id: string) =>
    portal ? buildURL('/', { upstream: id }, 'models') : buildURL('/upstreams', { upstream: id })
  const modelsURL = (id: string) => (portal ? upstreamURL(id) : buildURL('/models', { upstream: id }))
  const modelURL = (id: string) => (portal ? buildURL('/', { model: id }) : buildURL('/models', { q: id }))
  const [hovered, setHovered] = useState<{ key: string; from: 'bar' | 'legend' } | null>(null)
  const hoveredKey = hovered?.key ?? null
  const highlight = (key: string, from: 'bar' | 'legend', on: boolean) =>
    setHovered((prev) => (on ? { key, from } : prev?.key === key && prev.from === from ? null : prev))
  const reporting = status.upstreams.filter((u) => Boolean(u.runtime))
  if (reporting.length === 0) {
    return null
  }

  return (
    <section id="runtime" class="panel" aria-label="Memory">
      <div class="panel-head">
        <h2 class="panel-title">
          Memory
          <InfoTip
            text={
              portal
                ? 'Your models which are loaded, and the memory of the upstreams which report it. "Other" is everything else in memory, for example the KV cache.'
                : 'Loaded models and their memory, read from the upstreams which report them (oMLX, Ollama, LM Studio, llama.cpp). The queue uses the sizes to decide which models fit together.'
            }
            label="About memory"
          />
        </h2>
      </div>
      <div class="upstream-runtime-list">
        {reporting.map((u) => {
          const rt = u.runtime
          if (!rt) {
            return null
          }
          const { id, name: label } = u
          const modelsForUpstream = status.models.filter((m) => m.upstream === id)
          const knownModels = modelsForUpstream.filter((m) => Boolean(m.runtime))
          const allKnown =
            modelsForUpstream.length > 0 && knownModels.length === modelsForUpstream.length
          const loadedCount = knownModels.filter((m) => m.runtime?.state === 'loaded').length
          const loadingCount = knownModels.filter((m) => m.runtime?.state === 'loading').length
          const used = rt.memory_used_bytes
          const limit = rt.memory_limit_bytes
          const cpuOnly = used === 0 && loadedCount > 0 && u.type === 'ollama'
          const hasLimit = !cpuOnly && used !== undefined && limit !== undefined && limit > 0
          const rawPct = hasLimit ? (used / limit) * 100 : 0
          const barPct = hasLimit ? Math.max(0, Math.min(100, rawPct)) : 0
          const memUnit = u.type === 'ollama' ? 'VRAM' : 'memory'

          const segLayout = hasLimit
            ? buildMemorySegments(
                used,
                limit,
                knownModels.map((m) => ({
                  id: m.id,
                  state: m.runtime?.state ?? 'unloaded',
                  memoryBytes: m.runtime?.memory_bytes,
                })),
                portal ? 'Other' : undefined, // members must not learn that a model exists which they cannot use
              )
            : null
          const useSegmented = Boolean(segLayout && segLayout.segments.length > 0)

          return (
            <div key={id} class="upstream-runtime-row">
              <div class="upstream-runtime-meta">
                <div class="upstream-runtime-name">
                  {onNavigate ? (
                    <a
                      href={href(upstreamURL(id))}
                      class="cell-main link-plain"
                      onClick={(e) => {
                        e.preventDefault()
                        onNavigate(upstreamURL(id))
                      }}
                    >
                      {label}
                    </a>
                  ) : (
                    <span class="cell-main">{label}</span>
                  )}
                  {u.type && <span class="pill">{upstreamTypeLabel(u.type)}</span>}
                </div>
                {!rt.error && knownModels.length > 0 ? (
                  onNavigate ? (
                    <a
                      href={href(modelsURL(id))}
                      class="muted upstream-runtime-sub num link-plain"
                      onClick={(e) => {
                        e.preventDefault()
                        onNavigate(modelsURL(id))
                      }}
                    >
                      {allKnown
                        ? `${loadedCount} / ${modelsForUpstream.length} loaded`
                        : `${loadedCount} reported loaded`}
                      {loadingCount > 0 ? ` · ${loadingCount} loading` : ''}
                    </a>
                  ) : (
                    <span class="muted upstream-runtime-sub num">
                      {allKnown
                        ? `${loadedCount} / ${modelsForUpstream.length} loaded`
                        : `${loadedCount} reported loaded`}
                      {loadingCount > 0 ? ` · ${loadingCount} loading` : ''}
                    </span>
                  )
                ) : null}
              </div>

              <div class="upstream-runtime-meter-wrap">
                <div class="upstream-runtime-meter">
                  {rt.error ? (
                    <span class="muted mono upstream-runtime-err" title={rt.error}>
                      {rt.error}
                    </span>
                  ) : hasLimit ? (
                    <>
                      {useSegmented && segLayout ? (
                        <div
                          class="memory-track segmented"
                          role="progressbar"
                          aria-label={`${label} memory breakdown`}
                          aria-valuemin={0}
                          aria-valuemax={100}
                          aria-valuenow={Math.round(barPct)}
                        >
                          {segLayout.segments.map((seg) => {
                            const segKey = `${id}:${seg.key}`
                            const dimmed = hoveredKey !== null && hoveredKey !== segKey
                            const active = hoveredKey === segKey
                            const targetURL =
                              seg.kind === 'model' && seg.modelId
                                ? modelURL(seg.modelId)
                                : null
                            const segEl = (
                              <div
                                class={`memory-seg${dimmed ? ' dimmed' : ''}${active ? ' active' : ''}${targetURL && onNavigate ? ' clickable' : ''}`}
                                style={{
                                  width: `${seg.widthPct}%`,
                                  background: seg.colorVar,
                                }}
                                onClick={
                                  targetURL && onNavigate
                                    ? () => onNavigate(targetURL)
                                    : undefined
                                }
                              />
                            )
                            return (
                              <LiveHoverCard
                                key={segKey}
                                triggerClass="memory-seg-wrap"
                                trigger={segEl}
                                onOpenChange={(isOpen) => highlight(segKey, 'bar', isOpen)}
                                content={<SegmentDetails seg={seg} />}
                              />
                            )
                          })}
                          {segLayout.freeBytes > 0 && (
                            <LiveHoverCard
                              triggerClass="memory-seg-free-wrap"
                              trigger={<div class="memory-seg-free" />}
                              content={
                                <div class="live-hover-rows">
                                  <div class="live-hover-title">Free memory</div>
                                  <div class="live-hover-row">
                                    <span class="muted">Available</span>
                                    <span class="num">
                                      {formatGiB(segLayout.freeBytes)} ({segLayout.freePct.toFixed(1)}%)
                                    </span>
                                  </div>
                                </div>
                              }
                            />
                          )}
                        </div>
                      ) : (
                        <LiveHoverCard
                          triggerClass="memory-track-hover"
                          trigger={
                            <div
                              class="memory-track"
                              role="progressbar"
                              aria-label={`${label} memory`}
                              aria-valuemin={0}
                              aria-valuemax={100}
                              aria-valuenow={Math.round(barPct)}
                            >
                              <div class="memory-fill" style={{ width: `${barPct}%` }} />
                            </div>
                          }
                          content={
                            <div class="live-hover-rows">
                              <div class="live-hover-title">{label} memory</div>
                              <div class="live-hover-row">
                                <span class="muted">Used</span>
                                <span class="num">{formatGiB(used)}</span>
                              </div>
                              <div class="live-hover-row">
                                <span class="muted">Free</span>
                                <span class="num">{formatGiB(Math.max(0, limit - used))}</span>
                              </div>
                            </div>
                          }
                        />
                      )}
                      <span class="upstream-runtime-mem num">
                        {formatGiB(used)} / {formatGiB(limit)}{' '}
                        <span class="muted">({Math.round(rawPct)}%)</span>
                      </span>
                    </>
                  ) : used !== undefined ? (
                    cpuOnly ? (
                      <span class="upstream-runtime-mem muted">CPU only</span>
                    ) : (
                      <span class="upstream-runtime-mem num">
                        {formatGiB(used)} <span class="muted">{memUnit}</span>
                      </span>
                    )
                  ) : null}
                </div>

                {useSegmented && segLayout && (
                  <div class="memory-legend">
                    {segLayout.segments.map((seg) => {
                      const segKey = `${id}:${seg.key}`
                      const dimmed = hoveredKey !== null && hoveredKey !== segKey
                      const targetURL =
                        seg.kind === 'model' && seg.modelId
                          ? modelURL(seg.modelId)
                          : null
                      const itemClass = `memory-legend-item num${dimmed ? ' dimmed' : ''}`
                      const item = (
                        <>
                          <span class="memory-dot" style={{ background: seg.colorVar }} />
                          <span>{seg.label}</span>
                          <span class="muted">{formatGiB(seg.bytes)}</span>
                        </>
                      )
                      return (
                        <LiveHoverCard
                          key={segKey}
                          trigger={
                            targetURL && onNavigate ? (
                              <button
                                type="button"
                                class={`${itemClass} clickable`}
                                onClick={() => onNavigate(targetURL)}
                              >
                                {item}
                              </button>
                            ) : (
                              <span class={itemClass}>{item}</span>
                            )
                          }
                          onOpenChange={(isOpen) => highlight(segKey, 'legend', isOpen)}
                          content={<SegmentDetails seg={seg} />}
                        />
                      )
                    })}
                  </div>
                )}
              </div>
            </div>
          )
        })}
      </div>
    </section>
  )
}

function SegmentDetails({ seg }: { seg: MemorySegment }) {
  return (
    <div class="live-hover-rows">
      <div class="live-hover-title">
        <span class="memory-dot" style={{ background: seg.colorVar }} />
        <span class={seg.kind === 'model' ? 'mono' : ''}>{seg.modelId ?? seg.label}</span>
      </div>
      <div class="live-hover-row">
        <span class="muted">Memory</span>
        <span class="num">
          {formatGiB(seg.bytes)} ({seg.shareOfLimitPct.toFixed(1)}%)
        </span>
      </div>
      {seg.state && (
        <div class="live-hover-row">
          <span class="muted">State</span>
          <span>{seg.state === 'loading' ? 'Loading' : 'Loaded'}</span>
        </div>
      )}
    </div>
  )
}
