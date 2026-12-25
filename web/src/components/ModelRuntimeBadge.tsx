import { formatGiB } from '../format'
import { LiveHoverCard } from './LiveHoverCard'

interface ModelRuntimeLike {
  state: 'loaded' | 'loading' | 'unloaded'
  memory_bytes?: number
}

interface ModelRuntimeBadgeProps {
  runtime?: ModelRuntimeLike
  upstream?: string
}

export function ModelRuntimeBadge({ runtime, upstream }: ModelRuntimeBadgeProps) {
  if (!runtime) {
    return null
  }

  if (runtime.state === 'loaded') {
    const hasMem = runtime.memory_bytes !== undefined && runtime.memory_bytes >= 0
    const memLabel =
      hasMem && runtime.memory_bytes === 0
        ? ' · CPU'
        : hasMem
          ? ` · ${formatGiB(runtime.memory_bytes as number)}`
          : ''
    const memDetail =
      hasMem && runtime.memory_bytes === 0
        ? 'System memory (0 bytes VRAM reported)'
        : hasMem
          ? formatGiB(runtime.memory_bytes as number)
          : 'Loaded in memory'

    return (
      <LiveHoverCard
        trigger={
          <span class="runtime-pill loaded num">
            <span class="runtime-dot loaded" aria-hidden="true" />
            <span>Loaded{memLabel}</span>
          </span>
        }
        content={
          <div class="live-hover-rows">
            <div class="live-hover-title">Loaded</div>
            <div class="live-hover-row">
              <span class="muted">Footprint</span>
              <span class="num">{memDetail}</span>
            </div>
            {upstream && (
              <div class="live-hover-row">
                <span class="muted">Upstream</span>
                <span class="mono">{upstream}</span>
              </div>
            )}
          </div>
        }
      />
    )
  }

  if (runtime.state === 'loading') {
    return (
      <LiveHoverCard
        trigger={
          <span class="runtime-pill loading">
            <span class="runtime-dot loading" aria-hidden="true" />
            <span>Loading</span>
          </span>
        }
        content={
          <div class="live-hover-rows">
            <div class="live-hover-title">Loading into memory</div>
            {upstream && (
              <div class="live-hover-row">
                <span class="muted">Upstream</span>
                <span class="mono">{upstream}</span>
              </div>
            )}
          </div>
        }
      />
    )
  }

  return (
    <span class="runtime-pill unloaded" title="Not currently loaded in upstream memory">
      Cold
    </span>
  )
}
