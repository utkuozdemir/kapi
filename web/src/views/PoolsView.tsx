import type { ConfigSummary, Status } from '../api'
import { PoolsPanel } from '../components/PoolsPanel'
import { useHashScroll } from '../router'

interface PoolsViewProps {
  status: Status
  config: ConfigSummary | null
  hash: string
  nowMs: number
  onNavigate: (to: string) => void
  onRefresh: () => Promise<void>
  onNotify: (kind: 'ok' | 'info' | 'err', message: string) => void
}

export function PoolsView({ status, config, hash, nowMs, onNavigate, onRefresh, onNotify }: PoolsViewProps) {
  useHashScroll(hash)
  return (
    <div>
      <div class="toolbar">
        <p class="page-lead">
          A pool is for upstreams on the same machine. Upstreams in one pool share one queue, the capacity
          limits below and the memory.
        </p>
      </div>
      <div aria-label="Pools">
        <PoolsPanel
          status={status}
          config={config}
          nowMs={nowMs}
          onNavigate={onNavigate}
          onRefresh={onRefresh}
          onNotify={onNotify}
        />
      </div>
    </div>
  )
}
