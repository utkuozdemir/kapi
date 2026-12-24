import { useEffect, useState } from 'preact/hooks'

import { buildDayCounts, heatLevel, type DayCount } from '../rhythmHeatmap'
import { getUsage } from '../api'
import { getMyUsage } from '../portalApi'

interface RhythmHeatmapProps {
  previewMode?: boolean
  userId?: string
}

export function RhythmHeatmap({ previewMode = false, userId }: RhythmHeatmapProps) {
  const [days, setDays] = useState<DayCount[] | null>(null)
  const [streak, setStreak] = useState(0)
  const [activeDays, setActiveDays] = useState(0)

  useEffect(() => {
    const ctrl = new AbortController()
    const tzOffsetMinutes = -new Date().getTimezoneOffset()
    const load = previewMode && userId
      ? getUsage({ range: '30d', group_by: 'user', user: userId, tz_offset_minutes: tzOffsetMinutes }, ctrl.signal)
      : getMyUsage({ range: '30d', tz_offset_minutes: tzOffsetMinutes }, ctrl.signal)
    void load
      .then((rep) => {
        if (ctrl.signal.aborted) return
        setDays(buildDayCounts(rep.timeseries))
        setStreak(rep.records?.current_streak_days ?? 0)
        setActiveDays(rep.records?.active_days ?? 0)
      })
      .catch(() => {
        if (!ctrl.signal.aborted) setDays([])
      })
    return () => ctrl.abort()
  }, [previewMode, userId])

  if (!days || days.length === 0) return null

  const max = Math.max(1, ...days.map((d) => d.count))
  const firstMondayOffset = (new Date(`${days[0].key}T12:00:00`).getDay() + 6) % 7
  const cells: (DayCount | null)[] = [...Array<null>(firstMondayOffset).fill(null), ...days]
  const activeCount = days.filter((d) => d.count > 0).length
  const summary =
    activeCount === 0
      ? 'No requests yet. Your first day lights up here.'
      : `${activeCount} day${activeCount === 1 ? '' : 's'} with requests${
          streak > 0 ? `, ${streak} day${streak === 1 ? '' : 's'} streak` : ''
        }${activeDays > 0 ? `, ${activeDays} active days in this window` : ''}`

  return (
    <section class="panel" aria-label="Your rhythm, last 30 days">
      <div class="panel-head">
        <h2 class="panel-title">Your rhythm, last 30 days</h2>
        <span class="muted num">{summary}</span>
      </div>
      <div class="panel-body">
        <div
          class="rhythm-grid"
          role="img"
          aria-label={days.map((d) => `${d.label}: ${d.count} requests`).join(', ')}
        >
          {cells.map((d, i) =>
            d ? (
              <span
                key={d.key}
                class={`heatmap-cell lvl-${heatLevel(d.count, max)}`}
                title={`${d.label}: ${d.count} request${d.count === 1 ? '' : 's'}`}
              />
            ) : (
              <span key={`pad-${i}`} class="heatmap-cell rhythm-pad" />
            ),
          )}
        </div>
        <div class="rhythm-foot">
          <span class="muted">Monday to Sunday, local time</span>
          <span class="heatmap-legend">
            <span class="muted">Less</span>
            {[0, 1, 2, 3, 4].map((level) => (
              <span key={level} class={`heatmap-cell lvl-${level}`} />
            ))}
            <span class="muted">More</span>
          </span>
        </div>
      </div>
    </section>
  )
}
