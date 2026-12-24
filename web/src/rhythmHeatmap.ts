export interface DayCount {
  key: string
  label: string
  count: number
}

interface TimeseriesLike {
  timestamps: string[]
  series: { requests: number[] }[]
}

function dayKey(d: Date): string {
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`
}

export function heatLevel(count: number, max: number): 0 | 1 | 2 | 3 | 4 {
  if (count <= 0 || max <= 0) return 0
  const ratio = count / max
  if (ratio > 0.75) return 4
  if (ratio > 0.5) return 3
  if (ratio > 0.25) return 2
  return 1
}

// buildDayCounts returns the last `days` local days ending today, with the
// request count summed across every series bucket that falls on that day.
// Timestamps are bucket starts aligned to the caller's timezone offset, so a
// bucket belongs to the local day the server already assigned it to.
export function buildDayCounts(
  timeseries: TimeseriesLike | undefined,
  today: Date = new Date(),
  days = 30,
): DayCount[] {
  const byKey = new Map<string, number>()
  if (timeseries) {
    for (let i = 0; i < timeseries.timestamps.length; i++) {
      const d = new Date(timeseries.timestamps[i])
      if (Number.isNaN(d.getTime())) continue
      let count = 0
      for (const s of timeseries.series) count += s.requests[i] ?? 0
      if (count > 0) byKey.set(dayKey(d), (byKey.get(dayKey(d)) ?? 0) + count)
    }
  }
  const out: DayCount[] = []
  for (let offset = days - 1; offset >= 0; offset--) {
    const d = new Date(today.getFullYear(), today.getMonth(), today.getDate() - offset)
    out.push({
      key: dayKey(d),
      label: d.toLocaleDateString([], { weekday: 'short', month: 'short', day: 'numeric' }),
      count: byKey.get(dayKey(d)) ?? 0,
    })
  }
  return out
}
