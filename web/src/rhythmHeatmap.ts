export interface DayCount {
  key: string
  label: string
  count: number
}

interface TimeseriesLike {
  timestamps: string[]
  series: { key?: string; requests: number[] }[]
}

const pad = (n: number) => String(n).padStart(2, '0')

// dayKey shifts an instant by the caller's timezone offset and reads the UTC
// calendar fields, so a bucket start that the server aligned to local
// midnight lands on that local day regardless of the process timezone.
function dayKey(instant: Date, tzOffsetMinutes: number): string {
  const shifted = new Date(instant.getTime() + tzOffsetMinutes * 60_000)
  return `${shifted.getUTCFullYear()}-${pad(shifted.getUTCMonth() + 1)}-${pad(shifted.getUTCDate())}`
}

function dayLabel(key: string): string {
  const [y, m, d] = key.split('-').map(Number)
  return new Date(Date.UTC(y, m - 1, d)).toLocaleDateString([], {
    weekday: 'short',
    month: 'short',
    day: 'numeric',
    timeZone: 'UTC',
  })
}

export function heatLevel(count: number, max: number): 0 | 1 | 2 | 3 | 4 {
  if (count <= 0 || max <= 0) return 0
  const ratio = count / max
  if (ratio > 0.75) return 4
  if (ratio > 0.5) return 3
  if (ratio > 0.25) return 2
  return 1
}

// buildDayCounts returns the last `days` local days ending on the local day
// of `now`, with request counts summed across the series that match
// `seriesKey` when one is given. Timestamps are bucket starts aligned to the
// caller's timezone offset, so each bucket belongs to the local day the
// server already assigned it to.
export function buildDayCounts(
  timeseries: TimeseriesLike | undefined,
  now: Date = new Date(),
  days = 30,
  tzOffsetMinutes = -now.getTimezoneOffset(),
  seriesKey?: string,
): DayCount[] {
  const byKey = new Map<string, number>()
  if (timeseries) {
    const series = seriesKey
      ? timeseries.series.filter((s) => s.key === seriesKey)
      : timeseries.series
    for (let i = 0; i < timeseries.timestamps.length; i++) {
      const d = new Date(timeseries.timestamps[i])
      if (Number.isNaN(d.getTime())) continue
      let count = 0
      for (const s of series) count += s.requests[i] ?? 0
      if (count > 0) byKey.set(dayKey(d, tzOffsetMinutes), (byKey.get(dayKey(d, tzOffsetMinutes)) ?? 0) + count)
    }
  }
  const out: DayCount[] = []
  for (let offset = days - 1; offset >= 0; offset--) {
    const shifted = new Date(now.getTime() + tzOffsetMinutes * 60_000 - offset * 86_400_000)
    const key = `${shifted.getUTCFullYear()}-${pad(shifted.getUTCMonth() + 1)}-${pad(shifted.getUTCDate())}`
    out.push({ key, label: dayLabel(key), count: byKey.get(key) ?? 0 })
  }
  return out
}
