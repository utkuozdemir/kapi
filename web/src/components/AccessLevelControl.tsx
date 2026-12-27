import { useState } from 'preact/hooks'

import {
  ACCESS_LEVELS,
  accessLevelHint,
  accessLevelLabel,
  accessLevelOf,
  isRaised,
  type AccessLevel,
} from '../accessLevels'
import { apiRequest, type PoolStatus, type Status, type User } from '../api'
import { formatClockWithRemaining } from '../format'
import { InfoTip } from './InfoTip'
import { Popover } from './Popover'

interface AccessLevelControlProps {
  user: User
  status: Status
  nowMs: number
  onRefresh: () => Promise<void>
  onNotify: (kind: 'ok' | 'info' | 'err', message: string) => void
}

const DEFAULT_DURATION = '2h'
const DURATIONS = ['30m', '1h', '2h', '4h', '8h']
const KEEP_END = 'keep'
const INDEFINITE = 'indefinite'

// One button per pool in which the user has another level than normal, or a single one for a user with normal access.
export function AccessLevelControl(props: AccessLevelControlProps) {
  const pools = props.status.pools
  const changed = pools.filter((g) => accessLevelOf(g, props.user.id))
  const shown = changed.length > 0 ? changed : pools.slice(0, 1)

  return (
    <div class="access-level-cell">
      {shown.map((g) => (
        <AccessLevelButton key={g.id} {...props} pool={g} />
      ))}
    </div>
  )
}

function AccessLevelButton({
  user,
  status,
  pool: shownPool,
  nowMs,
  onRefresh,
  onNotify,
}: AccessLevelControlProps & { pool: PoolStatus }) {
  const pools = status.pools
  const isMultiPool = pools.length > 1
  const shown = accessLevelOf(shownPool, user.id)
  const shownLevel = shown?.level ?? 'normal'

  const [open, setOpen] = useState(false)
  const [busy, setBusy] = useState(false)
  const [level, setLevel] = useState<AccessLevel>(shownLevel)
  const [chosenDuration, setDuration] = useState(DEFAULT_DURATION)
  const [poolId, setPoolId] = useState(shownPool.id) // empty until a pool is chosen

  const pool = pools.find((g) => g.id === poolId) ?? shownPool
  const current = accessLevelOf(pool, user.id)
  const currentLevel = current?.level ?? 'normal'
  const until = current?.until
  const raised = isRaised(level)
  const noPool = poolId === ''
  const canBeIndefinite = level === 'high' || level === 'top'
  const duration = chosenDuration === INDEFINITE && !canBeIndefinite ? DEFAULT_DURATION : chosenDuration
  const unchanged =
    level === currentLevel && (!raised || duration === KEEP_END || (duration === INDEFINITE && !until))
  const otherExclusive = pool.access_levels?.find((l) => l.level === 'exclusive' && l.user !== user.id)

  const startFrom = (g: PoolStatus) => {
    const now = accessLevelOf(g, user.id)
    setPoolId(g.id)
    setLevel(now?.level ?? 'normal')
    setDuration(now?.until ? KEEP_END : now && isRaised(now.level) ? INDEFINITE : DEFAULT_DURATION)
  }

  const apply = async (e: Event) => {
    e.preventDefault()
    if (unchanged) {
      return
    }
    const body: { level: AccessLevel; pool: string; duration?: string; indefinite?: boolean } = { level, pool: pool.id }
    if (raised && duration === INDEFINITE) {
      body.indefinite = true
    } else if (raised) {
      body.duration =
        duration === KEEP_END && until
          ? `${Math.max(1, Math.round((Date.parse(until) - nowMs) / 1000))}s`
          : duration
    }
    setBusy(true)
    try {
      await apiRequest('PUT', `/users/${encodeURIComponent(user.id)}/access-level`, body)
      setOpen(false)
      onNotify('ok', `${user.name} has ${level} access${isMultiPool ? ` to ${pool.name}` : ''}`)
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  const buttonName = `Access level of ${user.name}${isMultiPool && shown ? ` in ${shownPool.name}` : ''}: ${accessLevelLabel(shownLevel)}`

  return (
    <Popover
      open={open}
      onClose={() => setOpen(false)}
      align="left"
      ariaLabel={`Access level of ${user.name}`}
      trigger={
        <>
          <button
            type="button"
            class={`level-button level-${shownLevel}`}
            disabled={Boolean(user.pause)}
            title={user.pause ? 'Resume the user first' : 'Change the access level'}
            aria-label={buttonName}
            aria-haspopup="dialog"
            aria-expanded={open}
            onClick={() => {
              startFrom(shownPool)
              if (isMultiPool && !shown) {
                setPoolId('')
              }
              setOpen((v) => !v)
            }}
          >
            {accessLevelLabel(shownLevel)}
            <span class="capacity-chevron" aria-hidden="true">⌄</span>
          </button>
          {shown && (isMultiPool || shown.until) && (
            <div class="cell-sub num">
              {[isMultiPool && shownPool.name, shown.until && `until ${formatClockWithRemaining(shown.until, nowMs)}`]
                .filter(Boolean)
                .join(', ')}
            </div>
          )}
        </>
      }
    >
      <form class="capacity-popover level-popover" onSubmit={(e) => void apply(e)}>
        <div class="capacity-label-row">
          <div class="popover-title" style={{ marginBottom: 0 }}>Access level of {user.name}</div>
          <InfoTip
            label="About access levels"
            text={`Any number of users can have the same level, but only one can have exclusive. A request which has waited for half of the longest wait${pool.queue_timeout ? ` (${pool.queue_timeout})` : ''} goes next, at any level.`}
          />
        </div>
        {isMultiPool && (
          <div class="popover-field">
            <label htmlFor={`access-pool-${user.id}`}>Pool</label>
            <select
              id={`access-pool-${user.id}`}
              class="select"
              value={poolId}
              data-autofocus={noPool ? '' : undefined}
              onChange={(e) => {
                const id = (e.currentTarget).value
                startFrom(pools.find((g) => g.id === id) ?? shownPool)
              }}
            >
              {noPool && <option value="">Choose a pool</option>}
              {pools.map((g) => (
                <option key={g.id} value={g.id}>
                  {g.name}
                </option>
              ))}
            </select>
          </div>
        )}
        {!noPool && <div class="popover-field">
          <div class="capacity-segmented levels" role="radiogroup" aria-label="Access level">
            {ACCESS_LEVELS.map((l) => (
              <label key={l} class={`capacity-seg-btn level-${l}${level === l ? ' selected' : ''}`}>
                <input
                  type="radio"
                  class="sr-only"
                  name={`access-level-${user.id}`}
                  checked={level === l}
                  data-autofocus={level === l ? '' : undefined}
                  onChange={() => setLevel(l)}
                />
                {accessLevelLabel(l)}
              </label>
            ))}
          </div>
          <div class="capacity-hint level-hint">{accessLevelHint(level)}</div>
        </div>}
        {raised && (
          <div class="popover-field">
            <label htmlFor={`access-dur-${user.id}`}>Duration</label>
            <select
              id={`access-dur-${user.id}`}
              class="select"
              value={duration}
              onChange={(e) => setDuration((e.currentTarget).value)}
            >
              {until && <option value={KEEP_END}>until {formatClockWithRemaining(until, nowMs)}, as it is now</option>}
              {DURATIONS.map((d) => (
                <option key={d} value={d}>
                  {d}
                </option>
              ))}
              {canBeIndefinite && <option value={INDEFINITE}>Indefinite</option>}
            </select>
            {duration !== INDEFINITE && (
              <div class="capacity-hint">Ends earlier after 15 minutes without requests.</div>
            )}
          </div>
        )}
        {otherExclusive && level === 'exclusive' && (
          <div class="capacity-note">
            <p>Replaces the exclusive access of {otherExclusive.user_name}.</p>
          </div>
        )}
        <div class="popover-actions">
          <button type="button" class="btn sm" disabled={busy} onClick={() => setOpen(false)}>
            Cancel
          </button>
          <button type="submit" class="btn sm primary" disabled={busy || unchanged}>
            Apply
          </button>
        </div>
      </form>
    </Popover>
  )
}
