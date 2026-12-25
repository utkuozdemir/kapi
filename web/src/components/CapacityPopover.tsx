import { useState } from 'preact/hooks'

import { apiRequest, type PoolStatus } from '../api'
import { InfoTip } from './InfoTip'
import { Popover } from './Popover'

interface CapacityPopoverProps {
  pool: PoolStatus
  managed: boolean // the pool is not in the config files
  isMultiPool: boolean
  align?: 'left' | 'right'
  onRefresh: () => Promise<void>
  onNotify: (kind: 'ok' | 'info' | 'err', message: string) => void
}

// Same as maxQueuedRequests in internal/policy/queue.go.
const QUEUE_PLACES = 32

const TIMEOUT_PRESETS = ['2m', '4m', '8m']

export function formatCapacityTriggerLabel(pool: PoolStatus): string {
  const { in_flight: inFlight, counted, max } = pool.concurrency
  const queued = pool.queued_requests ?? 0

  let base: string
  if (max === 0) {
    base = inFlight > 0 ? `Capacity · ${inFlight} active · Unlimited` : 'Capacity · Unlimited'
  } else if (counted > max) {
    base = `Capacity · ${counted} running · limit ${max}`
  } else {
    base = `Capacity · ${counted}/${max}`
  }

  if (queued > 0) {
    return !pool.queue_timeout ? `${base} · ${queued} queued (draining)` : `${base} · ${queued} queued`
  }

  return base
}

export function CapacityPopover({
  pool,
  managed,
  isMultiPool,
  align = 'right',
  onRefresh,
  onNotify,
}: CapacityPopoverProps) {
  const [open, setOpen] = useState(false)
  const [busy, setBusy] = useState(false)
  const [unlimited, setUnlimited] = useState(pool.concurrency.max === 0)
  const [maxConc, setMaxConc] = useState(pool.concurrency.max > 0 ? pool.concurrency.max : 2)
  const [queueEnabled, setQueueEnabled] = useState(Boolean(pool.queue_timeout))
  const [queueTimeout, setQueueTimeout] = useState(pool.queue_timeout || '4m')

  const syncDraft = () => {
    const curMax = pool.concurrency.max
    setUnlimited(curMax === 0)
    setMaxConc(curMax > 0 ? curMax : 2)
    setQueueEnabled(Boolean(pool.queue_timeout))
    setQueueTimeout(pool.queue_timeout || '4m')
  }

  const toggleOpen = () => {
    if (!open) {
      syncDraft()
    }
    setOpen((v) => !v)
  }

  const timeoutOptions = TIMEOUT_PRESETS.includes(queueTimeout)
    ? TIMEOUT_PRESETS
    : [...TIMEOUT_PRESETS, queueTimeout]

  const applyLimits = async (e: Event) => {
    e.preventDefault()
    const nextMax = unlimited ? 0 : draftMax
    const payload: {
      max_concurrent_requests: number
      queue_timeout: string
    } = {
      max_concurrent_requests: nextMax,
      queue_timeout: queueEnabled ? queueTimeout : '0s',
    }

    setBusy(true)
    try {
      await apiRequest('PUT', `/pools/${encodeURIComponent(pool.id)}/capacity`, payload)
      setOpen(false)
      onNotify('ok', isMultiPool ? `Updated capacity for ${pool.name}` : 'Capacity limits updated')
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  const resetLimits = async () => {
    setBusy(true)
    try {
      await apiRequest('DELETE', `/pools/${encodeURIComponent(pool.id)}/capacity`)
      setOpen(false)
      onNotify('info', isMultiPool ? `Restored configured limits for ${pool.name}` : 'Restored configured limits')
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  const label = formatCapacityTriggerLabel(pool)
  const hasActive = pool.concurrency.in_flight > 0
  const hasQueued = (pool.queued_requests ?? 0) > 0
  const queued = pool.queued_requests ?? 0
  const runningText =
    pool.concurrency.max > 0
      ? `${pool.concurrency.counted} of ${pool.concurrency.max} running`
      : `${pool.concurrency.in_flight} running, no limit`
  const nowText = `Right now: ${runningText}${queued > 0 ? `, ${queued} waiting` : ''}`
  const draftMax = Math.max(1, Math.round(maxConc) || 1)
  const title = isMultiPool ? `Capacity · ${pool.name}` : 'Capacity'

  return (
    <Popover
      open={open}
      onClose={() => setOpen(false)}
      align={align}
      ariaLabel={title}
      trigger={
        <button
          type="button"
          class={`capacity-trigger num${hasActive ? ' active' : ''}${hasQueued ? ' queued' : ''}`}
          aria-expanded={open}
          aria-haspopup="dialog"
          onClick={toggleOpen}
        >
          {hasActive && <span class="live-pulse-dot" aria-hidden="true" />}
          <span>{label}</span>
          <span class="capacity-chevron" aria-hidden="true">⌄</span>
        </button>
      }
    >
      <form class="capacity-popover" onSubmit={(e) => void applyLimits(e)}>
        <div class="capacity-head">
          <div class="capacity-label-row">
            <div class="popover-title" style={{ marginBottom: 0 }}>{title}</div>
            <InfoTip
              label="About capacity"
              text="Maximum number of parallel requests. More parallel requests make each one slower."
            />
          </div>
          <div class="capacity-now num">{nowText}</div>
        </div>

        <div class="popover-field">
          <div class="capacity-label-row">
            <span class="capacity-label">Parallel requests</span>
            <InfoTip
              label="About parallel requests"
              text="Counts requests from all users together. Embedding requests are not counted. Active users share the limit equally, and a user who is alone can use all of it. Lowering the limit does not stop requests that are already running."
            />
          </div>
          <div class="capacity-segmented" role="group" aria-label="Parallel requests">
            <button
              type="button"
              class={`capacity-seg-btn${unlimited ? ' selected' : ''}`}
              aria-pressed={unlimited}
              data-autofocus={unlimited ? '' : undefined}
              onClick={() => setUnlimited(true)}
            >
              No limit
            </button>
            <button
              type="button"
              class={`capacity-seg-btn${!unlimited ? ' selected' : ''}`}
              aria-pressed={!unlimited}
              data-autofocus={unlimited ? undefined : ''}
              onClick={() => setUnlimited(false)}
            >
              Limit
            </button>
          </div>
          {!unlimited && (
            <div class="capacity-stepper">
              <button
                type="button"
                class="btn sm"
                aria-label="Decrease parallel requests"
                onClick={() => setMaxConc((v) => Math.max(1, v - 1))}
              >
                -
              </button>
              <input
                aria-label="Maximum parallel requests"
                class="input num capacity-num-input"
                type="number"
                min={1}
                value={maxConc}
                onInput={(e) => setMaxConc(Number((e.currentTarget as HTMLInputElement).value))}
              />
              <button
                type="button"
                class="btn sm"
                aria-label="Increase parallel requests"
                onClick={() => setMaxConc((v) => v + 1)}
              >
                +
              </button>
              <span class="capacity-hint">total for all users</span>
            </div>
          )}
          {unlimited && (
            <div class="capacity-hint">
              Any number of requests can run while their models fit into memory. When many run at once, they all get slower.
            </div>
          )}
        </div>

        <div class="popover-field">
          <div class="capacity-switch-row">
            <div class="capacity-label-row">
              <span class="capacity-label">Queue</span>
              <InfoTip
                label="About the queue"
                text={`A request waits here when its model does not fit into memory beside the models in use, or when the limit is reached. Users take turns of ${pool.turn_duration} while models compete for memory. The next free slot goes to the user with the fewest running requests. Users with a higher access level go first. Up to ${QUEUE_PLACES} requests can wait. Some clients time out after five minutes.`}
              />
            </div>
            <button
              type="button"
              class="switch-btn"
              role="switch"
              aria-checked={queueEnabled}
              aria-label="Queue"
              onClick={() => setQueueEnabled((v) => !v)}
            >
              <span class="switch-track">
                <span class="switch-thumb" />
              </span>
              <span class="switch-state">{queueEnabled ? 'On' : 'Off'}</span>
            </button>
          </div>
          <div class="capacity-hint">
            {queueEnabled
              ? `Requests which cannot start yet wait. A request that waits longer than ${queueTimeout} gets a "pool busy" error (503).`
              : `Requests are not queued. Only exclusive access has an effect. ${unlimited ? '' : `When ${draftMax} ${draftMax === 1 ? 'is' : 'are'} running, the next request gets a "pool busy" error (503). `}When models do not fit into memory together, the upstream decides, and requests can fail.`}
          </div>
          {queueEnabled && (
            <div class="capacity-queue-grid">
              <div>
                <label htmlFor={`cap-qwait-${pool.id}`}>Longest wait</label>
                <select
                  id={`cap-qwait-${pool.id}`}
                  class="select"
                  value={queueTimeout}
                  onChange={(e) => setQueueTimeout((e.currentTarget as HTMLSelectElement).value)}
                >
                  {timeoutOptions.map((opt) => (
                    <option key={opt} value={opt}>
                      {opt}
                    </option>
                  ))}
                </select>
              </div>
            </div>
          )}
        </div>

        {!managed && (
          <div class="capacity-note">
            <p>
              {pool.capacity_overridden
                ? 'These limits were changed here. They replace the ones in the config file and survive restarts.'
                : 'These limits come from the config file. Changes you apply here replace them and survive restarts.'}
            </p>
          </div>
        )}

        <div class="capacity-actions">
          <div>
            {pool.capacity_overridden && (
              <button type="button" class="btn sm" disabled={busy} onClick={() => void resetLimits()}>
                Use config file limits
              </button>
            )}
          </div>
          <div class="capacity-actions-right">
            <button type="button" class="btn sm" disabled={busy} onClick={() => setOpen(false)}>
              Cancel
            </button>
            <button type="submit" class="btn sm primary" disabled={busy}>
              Apply
            </button>
          </div>
        </div>
      </form>
    </Popover>
  )
}
