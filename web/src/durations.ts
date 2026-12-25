const UNIT_SECONDS: Record<string, number> = { h: 3600, m: 60, s: 1, ms: 1e-3, us: 1e-6, 'µs': 1e-6, ns: 1e-9 }

// Reads the durations of the API, such as "168h0m0s", "4m" or "500ms".
export function parseDuration(raw: string | undefined): number {
  let total = 0
  for (const [, value, unit = ''] of (raw ?? '').matchAll(/(\d+(?:\.\d+)?)(ns|us|µs|ms|h|m|s)/g)) {
    total += Number(value) * (UNIT_SECONDS[unit] ?? 0)
  }
  return total
}

export function apiDuration(seconds: number): string {
  const total = Math.round(seconds)
  if (total > 0 && total % 3600 === 0) {
    return `${total / 3600}h`
  }
  if (total > 0 && total % 60 === 0) {
    return `${total / 60}m`
  }
  return `${total}s`
}

const count = (n: number, unit: string) => `${Number(n.toFixed(2))} ${unit}${n === 1 ? '' : 's'}`

export function durationWords(seconds: number): string {
  if (seconds >= 86400 && seconds % 86400 === 0) {
    return count(seconds / 86400, 'day')
  }
  if (seconds >= 3600) {
    return count(seconds / 3600, 'hour')
  }
  if (seconds >= 60) {
    return count(seconds / 60, 'minute')
  }
  return seconds > 0 && seconds < 1 ? count(seconds * 1000, 'millisecond') : count(seconds, 'second')
}

// The usual ID of a budget, which is also its short name in the tables, such as "5h" or "7d".
export function windowID(seconds: number): string {
  return seconds % 86400 === 0 ? `${seconds / 86400}d` : apiDuration(seconds)
}
