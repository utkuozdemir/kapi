import { useState } from 'preact/hooks'

import {
  resetPoolCapacity,
  setPool,
  setPoolCapacity,
  type ConfigPool,
  type PoolStatus,
} from '../api'
import { apiDuration, durationWords, parseDuration } from '../durations'
import { useAction } from '../state'
import { Choices, Field, Switch } from './Field'
import { Sheet } from './Sheet'

interface PoolSheetProps {
  pool: ConfigPool
  live?: PoolStatus
  upstreamNames: string[]
  hasMemory: boolean // false when the pool has only providers
  onSaved: () => Promise<void>
  onClose: () => void
}

const GIB = 1024 ** 3
const WAITS = [120, 240, 480, 900]
const TURNS = [15, 30, 60, 120]

export function PoolSheet({ pool, live, upstreamNames, hasMemory, onSaved, onClose }: PoolSheetProps) {
  const max = live?.concurrency.max ?? pool.max_concurrent_requests
  const rawWait = live ? live.queue_timeout : pool.queue_timeout
  const wait = parseDuration(rawWait)
  const turn = parseDuration(pool.turn_duration)
  const shared = upstreamNames.length > 1

  const [name, setName] = useState(pool.name)
  const [limited, setLimited] = useState(max > 0)
  const [slots, setSlots] = useState(String(max > 0 ? max : 4))
  const [queue, setQueue] = useState(wait > 0)
  const [longestWait, setLongestWait] = useState(wait > 0 ? wait : 240)
  const [savedMemory] = useState(pool.memory_bytes ? String(Number((pool.memory_bytes / GIB).toFixed(1))) : '')
  const [memoryGB, setMemoryGB] = useState(savedMemory)
  const [turnSeconds, setTurnSeconds] = useState(turn > 0 ? turn : 30)
  const { busy, error, run } = useAction()

  const parallel = limited ? Number(slots) : 0
  const valid = (!limited || (Number.isInteger(parallel) && parallel > 0)) && (memoryGB === '' || Number(memoryGB) >= 0)

  const finish = async () => {
    await onSaved()
    onClose()
  }
  const save = () =>
    run(async () => {
      const queueTimeout = !queue ? '0s' : longestWait === wait ? (rawWait ?? '0s') : apiDuration(longestWait)
      if (pool.managed) {
        await setPool(pool.id, {
          name: name.trim() || pool.name,
          max_concurrent_requests: parallel,
          queue_timeout: queueTimeout,
          turn_duration: turnSeconds === turn ? (pool.turn_duration ?? apiDuration(turn)) : apiDuration(turnSeconds),
          memory_bytes: memoryGB === savedMemory ? (pool.memory_bytes ?? 0) : Math.round(Number(memoryGB) * GIB),
        })
      } else {
        await setPoolCapacity(pool.id, parallel, queueTimeout)
      }
      await finish()
    })
  const reset = () =>
    run(async () => {
      await resetPoolCapacity(pool.id)
      await finish()
    })

  const options = (presets: number[], current: number) =>
    [...new Set([...presets, current])]
      .sort((a, b) => a - b)
      .map((s) => (
        <option key={s} value={s}>
          {durationWords(s)}
        </option>
      ))

  return (
    <Sheet
      title={`Pool: ${shared ? pool.name : (upstreamNames[0] ?? pool.name)}`}
      subtitle={shared ? `Shared by ${upstreamNames.join(', ')}` : undefined}
      submitLabel="Save"
      submitDisabled={!valid}
      busy={busy}
      error={error}
      aside={
        live?.capacity_overridden ? (
          <button type="button" class="link-btn" disabled={busy} onClick={() => void reset()}>
            Use the values of the config file
          </button>
        ) : undefined
      }
      onSubmit={() => void save()}
      onClose={onClose}
    >
      {!pool.managed && (
        <p class="sheet-note">
          This pool is in a config file. The values below replace the ones in the file until you reset them. The other
          settings can only be changed there.
        </p>
      )}
      <div class="sheet-section">
        {pool.managed && shared && (
          <Field label="Name" htmlFor="pool-name">
            <input
              id="pool-name"
              type="text"
              class="input"
              maxLength={64}
              value={name}
              onInput={(e) => setName((e.currentTarget as HTMLInputElement).value)}
            />
          </Field>
        )}
        <Field label="Requests at the same time">
          <Choices
            name="pool-parallel"
            label="Requests at the same time"
            value={limited ? 'limit' : 'none'}
            onChange={(v) => setLimited(v === 'limit')}
            options={[
              {
                value: 'none',
                label: 'No limit',
                hint: hasMemory ? 'As many as the memory allows. Many at once are slower for everyone.' : undefined,
              },
              { value: 'limit', label: 'A fixed number', hint: 'Active users share it equally.' },
            ]}
          />
          {limited && (
            <div class="inline-input">
              <input
                type="number"
                class="input num"
                min={1}
                aria-label="Requests at the same time"
                value={slots}
                onInput={(e) => setSlots((e.currentTarget as HTMLInputElement).value)}
              />
              <span class="muted">for all users together</span>
            </div>
          )}
        </Field>
      </div>
      <div class="sheet-section">
        <div class="field">
          <Switch label="Let requests wait for their turn" checked={queue} onChange={setQueue} />
          <div class="field-hint">
            {queue
              ? 'A request which cannot start yet waits instead of failing.'
              : 'A request which cannot start gets a "pool busy" error.'}
          </div>
        </div>
        {queue && (
          <Field label="Longest wait" htmlFor="pool-wait" hint="Some clients give up after five minutes.">
            <select
              id="pool-wait"
              class="select"
              value={longestWait}
              onChange={(e) => setLongestWait(Number((e.currentTarget as HTMLSelectElement).value))}
            >
              {options(WAITS, longestWait)}
            </select>
          </Field>
        )}
      </div>
      {pool.managed && hasMemory && (
        <div class="sheet-section">
          <Field
            label="Memory for models"
            htmlFor="pool-memory"
            hint="kapi starts a request only when its model fits. Leave it empty to use what the upstreams report."
          >
            <div class="inline-input">
              <input
                id="pool-memory"
                type="number"
                class="input num"
                min={0}
                step="any"
                placeholder="Reported"
                value={memoryGB}
                onInput={(e) => setMemoryGB((e.currentTarget as HTMLInputElement).value)}
              />
              <span class="muted">GiB</span>
            </div>
          </Field>
          <Field
            label="Turns"
            htmlFor="pool-turn"
            hint="When the models of two users do not fit together, they take turns. This is how long one turn is at least."
          >
            <select
              id="pool-turn"
              class="select"
              value={turnSeconds}
              onChange={(e) => setTurnSeconds(Number((e.currentTarget as HTMLSelectElement).value))}
            >
              {options(TURNS, turnSeconds)}
            </select>
          </Field>
        </div>
      )}
    </Sheet>
  )
}
