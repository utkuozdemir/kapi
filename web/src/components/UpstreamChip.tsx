import { useState } from 'preact/hooks'

import { upstreamTypeLabel } from '../format'
import { Popover } from './Popover'

export interface UpstreamChipItem {
  id: string
  name: string
  type: string
  pool: string
  url?: string
  healthy: boolean
  checked_at?: string
  error?: string
  model_count?: number
}

interface UpstreamChipProps {
  upstreams: UpstreamChipItem[]
  poolNames: Record<string, string>
  showPools: boolean
  onSelectUpstream?: (upstreamId: string) => void
}

function compactURL(raw: string): string {
  return raw.replace(/^https?:\/\//i, '').replace(/\/$/, '')
}

function formatModelCount(count = 0): string {
  return `${count} ${count === 1 ? 'model' : 'models'}`
}

export function UpstreamChip({
  upstreams,
  poolNames,
  showPools,
  onSelectUpstream,
}: UpstreamChipProps) {
  const [open, setOpen] = useState(false)

  if (upstreams.length === 0) {
    return null
  }

  if (upstreams.length === 1) {
    const single = upstreams[0]
    const typeLabel = upstreamTypeLabel(single.type)
    const label = typeLabel === single.name ? single.name : `${typeLabel} · ${single.name}`
    const modelCount = single.model_count
    const title = single.error
      ? `Unreachable: ${single.error}`
      : single.checked_at && !single.healthy
        ? 'Upstream unavailable'
        : single.url
          ? `${single.url} (${formatModelCount(modelCount)})`
          : formatModelCount(modelCount)

    if (onSelectUpstream) {
      return (
        <button
          type="button"
          class="upstream-chip interactive"
          title={title}
          onClick={() => onSelectUpstream(single.id)}
        >
          <span class={`dot ${single.checked_at ? (single.healthy ? 'ok' : 'fail') : ''}`} />
          <span>{label}</span>
          {!single.healthy && single.checked_at && <span class="fail">down</span>}
        </button>
      )
    }

    return (
      <span class="upstream-chip" title={title}>
        <span class={`dot ${single.checked_at ? (single.healthy ? 'ok' : 'fail') : ''}`} />
        <span>{label}</span>
        {!single.healthy && single.checked_at && <span class="fail">down</span>}
      </span>
    )
  }

  const total = upstreams.length
  const checkedCount = upstreams.filter((u) => Boolean(u.checked_at)).length
  const healthyCount = upstreams.filter((u) => u.healthy).length

  let dotTone = ''
  if (checkedCount > 0) {
    if (healthyCount === total) {
      dotTone = 'ok'
    } else if (healthyCount > 0) {
      dotTone = 'warn'
    } else {
      dotTone = 'fail'
    }
  }

  const degraded = checkedCount > 0 && healthyCount < total
  const chipLabel = degraded ? `${healthyCount}/${total} upstreams` : `${total} upstreams`
  const chipTone = degraded ? (healthyCount === 0 ? 'fail' : 'warn') : ''
  const summaryLabel = checkedCount > 0 ? `${healthyCount}/${total} healthy` : `${total} configured`

  return (
    <Popover
      open={open}
      onClose={() => setOpen(false)}
      align="left"
      trigger={
        <button
          type="button"
          class={`upstream-chip interactive ${open ? 'open' : ''}`}
          aria-expanded={open}
          aria-haspopup="dialog"
          onClick={() => setOpen((v) => !v)}
        >
          <span class={`dot ${dotTone}`} />
          <span class={`num ${chipTone}`}>{chipLabel}</span>
          <svg
            class="upstream-chip-chevron"
            viewBox="0 0 12 12"
            width="10"
            height="10"
            fill="none"
            stroke="currentColor"
            stroke-width="1.6"
            stroke-linecap="round"
            stroke-linejoin="round"
            aria-hidden="true"
          >
            <path d="M2.5 4.5L6 8l3.5-3.5" />
          </svg>
        </button>
      }
    >
      <div class="upstream-popover-body">
        <div class="upstream-popover-head">
          <span class="popover-title" style={{ margin: 0 }}>Upstreams</span>
          <span class="muted num">{summaryLabel}</span>
        </div>
        <div class="upstream-popover-list">
          {upstreams.map((u) => {
            const poolLabel = showPools ? (poolNames[u.pool] ?? u.pool) : null
            const urlLabel = u.url ? compactURL(u.url) : null
            const subParts = [poolLabel, urlLabel].filter(Boolean) as string[]
            const rowDot = u.checked_at ? (u.healthy ? 'ok' : 'fail') : ''

            const inner = (
              <>
                <span class={`upstream-pop-dot ${rowDot}`} />
                <div class="upstream-popover-meta">
                  <div class="upstream-popover-main">
                    <span class="upstream-popover-name">{u.name}</span>
                    <span class="upstream-popover-type">{upstreamTypeLabel(u.type)}</span>
                    <span class="upstream-popover-count muted num">{formatModelCount(u.model_count)}</span>
                  </div>
                  {subParts.length > 0 && (
                    <div class="upstream-popover-sub muted mono">{subParts.join(' · ')}</div>
                  )}
                  {!u.healthy && u.checked_at && (
                    <div class="upstream-popover-err fail">{u.error || 'Unavailable'}</div>
                  )}
                </div>
                {onSelectUpstream && (
                  <svg
                    class="upstream-pop-chevron"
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
                )}
              </>
            )

            if (onSelectUpstream) {
              return (
                <button
                  key={u.id}
                  type="button"
                  class="upstream-popover-row interactive"
                  onClick={() => {
                    setOpen(false)
                    onSelectUpstream(u.id)
                  }}
                >
                  {inner}
                </button>
              )
            }

            return (
              <div key={u.id} class="upstream-popover-row">
                {inner}
              </div>
            )
          })}
        </div>
      </div>
    </Popover>
  )
}
