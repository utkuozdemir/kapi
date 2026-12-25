import { Fragment } from 'preact'

import { formatDurationSeconds } from '../format'

const WEEKDAYS = ['Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat', 'Sun']
const HOURS = Array.from({ length: 24 }, (_, i) => i)

interface ActivityHeatmapProps {
  cells?: number[]
  title?: string
  showQuietest?: boolean
}

function levelFor(val: number, maxVal: number): number {
  if (val <= 0 || maxVal <= 0) {
    return 0
  }
  const ratio = val / maxVal
  if (ratio < 0.2) return 1
  if (ratio < 0.45) return 2
  if (ratio < 0.72) return 3
  return 4
}

function formatHourRange(h: number): string {
  const start = String(h).padStart(2, '0')
  const end = String((h + 1) % 24).padStart(2, '0')
  return `${start}:00-${end}:00`
}

export function ActivityHeatmap({ cells, showQuietest = false }: ActivityHeatmapProps) {
  if (!cells || cells.length !== 168) {
    return <div class="empty-state">Not enough data yet.</div>
  }

  let maxVal = 0
  let total = 0
  let peakIdx = -1
  for (let i = 0; i < cells.length; i++) {
    const v = cells[i] ?? 0
    total += v
    if (v > maxVal) {
      maxVal = v
      peakIdx = i
    }
  }

  if (total <= 0) {
    return <div class="empty-state">No active compute recorded in this range.</div>
  }

  // Compute hourly average across the 7 days to find quietest 3-hour window for shared view.
  let quietestStart = -1
  if (showQuietest) {
    const byHour = HOURS.map((h) => {
      let sum = 0
      for (let d = 0; d < 7; d++) {
        sum += cells[d * 24 + h] ?? 0
      }
      return sum
    })
    let minSum = Number.POSITIVE_INFINITY
    for (let h = 0; h < 24; h++) {
      const win = [h, h + 1, h + 2].reduce((sum, i) => sum + (byHour[i % 24] ?? 0), 0)
      if (win < minSum) {
        minSum = win
        quietestStart = h
      }
    }
  }

  const peakDay = peakIdx >= 0 ? WEEKDAYS[Math.floor(peakIdx / 24)] : ''
  const peakHour = peakIdx >= 0 ? peakIdx % 24 : 0

  return (
    <div class="heatmap-wrap">
      <div class="heatmap-meta">
        <span class="muted">
          Peak: <strong class="num">{peakDay} {formatHourRange(peakHour)}</strong> (
          {formatDurationSeconds(maxVal)})
        </span>
        {showQuietest && quietestStart >= 0 && (
          <span class="muted">
            Quietest window:{' '}
            <strong class="num">
              {String(quietestStart).padStart(2, '0')}:00-
              {String((quietestStart + 3) % 24).padStart(2, '0')}:00
            </strong>
          </span>
        )}
      </div>
      <div class="heatmap-scroll">
        <div class="heatmap-grid" role="img" aria-label="Weekday by local hour active time heatmap">
          <div class="heatmap-corner" />
          {HOURS.map((h) => (
            <div key={h} class="heatmap-hour-lbl num">
              {h % 3 === 0 ? String(h).padStart(2, '0') : ''}
            </div>
          ))}
          {WEEKDAYS.map((day, d) => (
            <Fragment key={day}>
              <div class="heatmap-day-lbl">
                {day}
              </div>
              {HOURS.map((h) => {
                const val = cells[d * 24 + h] ?? 0
                const lvl = levelFor(val, maxVal)
                const tip = `${day} ${formatHourRange(h)}: ${
                  val > 0 ? `${formatDurationSeconds(val)} active compute` : 'idle'
                }`
                return (
                  <div
                    key={`${d}-${h}`}
                    class={`heatmap-cell lvl-${lvl}`}
                    title={tip}
                    aria-label={tip}
                  />
                )
              })}
            </Fragment>
          ))}
        </div>
      </div>
      <div class="heatmap-legend">
        <span class="muted">Less</span>
        {[0, 1, 2, 3, 4].map((lvl) => (
          <span key={lvl} class={`heatmap-cell lvl-${lvl}`} />
        ))}
        <span class="muted">More (local time)</span>
      </div>
    </div>
  )
}
