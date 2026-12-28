import type { ModelScores } from './api'

export function formatAge(iso: string | undefined, nowMs: number): string {
  if (!iso) {
    return ''
  }
  const ts = Date.parse(iso)
  if (Number.isNaN(ts)) {
    return ''
  }
  const secs = Math.max(0, Math.floor((nowMs - ts) / 1000))
  if (secs < 60) {
    return `${secs}s ago`
  }
  if (secs < 3600) {
    return `${Math.floor(secs / 60)}m ago`
  }
  if (secs < 86400) {
    return `${Math.floor(secs / 3600)}h ago`
  }
  return `${Math.floor(secs / 86400)}d ago`
}

export function formatElapsedSince(iso: string, nowMs: number): string {
  const ts = Date.parse(iso)
  if (Number.isNaN(ts)) {
    return '0s'
  }
  return formatElapsedMs(Math.max(0, nowMs - ts))
}

export function formatElapsedMs(ms: number | undefined): string {
  if (ms === undefined || ms < 0) {
    return ''
  }
  if (ms < 1000) {
    return `${Math.round(ms)}ms`
  }
  const secs = Math.floor(ms / 1000)
  if (secs < 60) {
    return `${secs}s`
  }
  if (secs < 3600) {
    const mins = Math.floor(secs / 60)
    const rem = secs % 60
    return `${mins}m${rem < 10 ? '0' : ''}${rem}s`
  }
  const hours = Math.floor(secs / 3600)
  const mins = Math.floor((secs % 3600) / 60)
  return `${hours}h${mins < 10 ? '0' : ''}${mins}m`
}

export function formatCompactDuration(ms: number): string {
  const mins = Math.max(1, Math.round(ms / 60000))
  if (mins < 60) {
    return `${mins}m`
  }
  const hours = Math.floor(mins / 60)
  const remMins = mins % 60
  if (remMins === 0) {
    return `${hours}h`
  }
  return `${hours}h ${remMins}m`
}

export function formatClockWithRemaining(iso: string | undefined, nowMs: number): string {
  if (!iso) {
    return ''
  }
  const ts = Date.parse(iso)
  if (Number.isNaN(ts)) {
    return ''
  }
  const date = new Date(ts)
  const clock = date.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', hour12: false })
  const rem = ts - nowMs
  if (rem < 60000) {
    return clock
  }
  return `${clock} (in ${formatCompactDuration(rem)})`
}

// The end of something which is not far away, so without the year.
export function formatUntil(iso: string): string {
  return new Date(iso).toLocaleString([], {
    weekday: 'short',
    month: 'short',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit',
  })
}

export function formatTimestamp(iso: string | undefined): string {
  if (!iso) {
    return ''
  }
  const date = new Date(iso)
  if (Number.isNaN(date.getTime())) {
    return iso
  }
  return date.toLocaleString([], {
    year: 'numeric',
    month: 'short',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    hour12: false,
  })
}

export function formatTokens(n: number | undefined): string {
  if (n === undefined || n === null) {
    return '0'
  }
  if (n >= 999_950) {
    return `${(n / 1_000_000).toFixed(1)}M`
  }
  if (n >= 1_000) {
    return `${(n / 1_000).toFixed(1)}K`
  }
  return String(n)
}

export function formatBytes(bytes: number): string {
  if (bytes >= 1024 * 1024) {
    return `${(bytes / (1024 * 1024)).toFixed(bytes % (1024 * 1024) === 0 ? 0 : 1)} MiB`
  }
  if (bytes >= 1024) {
    return `${(bytes / 1024).toFixed(0)} KiB`
  }
  return `${bytes} B`
}

export function formatGiB(bytes: number): string {
  const gib = 1024 * 1024 * 1024
  if (bytes >= gib) {
    return `${(bytes / gib).toFixed(1)} GiB`
  }
  return formatBytes(bytes)
}

export function upstreamTypeLabel(t: string | undefined): string {
  switch (t) {
    case 'omlx':
      return 'oMLX'
    case 'ollama':
      return 'Ollama'
    case 'vllm':
      return 'vLLM'
    case 'llamacpp':
      return 'llama.cpp'
    case 'lmstudio':
      return 'LM Studio'
    case 'sglang':
      return 'SGLang'
    case 'openrouter':
      return 'OpenRouter'
    case 'openai':
      return 'OpenAI'
    case 'anthropic':
      return 'Anthropic'
    case 'google':
      return 'Google'
    default:
      return 'OpenAI-compatible'
  }
}

export function upstreamDisplayName(
  id: string | undefined,
  upstreams?: ReadonlyArray<{ id?: string; name?: string }>,
): string {
  if (!id) {
    return '-'
  }
  const found = upstreams?.find((u) => u.id === id)
  return found?.name?.trim() || id
}

export interface ScoreRange {
  min: number
  max: number
}

export interface ScoreRanges {
  overall?: ScoreRange
  coding?: ScoreRange
  general?: ScoreRange
}

function updateRange(cur: ScoreRange | undefined, v: number | undefined): ScoreRange | undefined {
  if (v === undefined) {
    return cur
  }
  if (!cur) {
    return { min: v, max: v }
  }
  return { min: Math.min(cur.min, v), max: Math.max(cur.max, v) }
}

export function computeScoreRanges(models: ReadonlyArray<{ scores?: ModelScores }>): ScoreRanges {
  const ranges: ScoreRanges = {}
  for (const m of models) {
    if (!m.scores) {
      continue
    }
    ranges.overall = updateRange(ranges.overall, m.scores.overall)
    ranges.coding = updateRange(ranges.coding, m.scores.coding)
    ranges.general = updateRange(ranges.general, m.scores.general)
  }
  return ranges
}

export function scoreTone(score: number, range?: ScoreRange): 'ok' | 'info' | 'warn' | 'muted' {
  if (range) {
    if (range.max <= range.min) {
      return 'info'
    }
    const ratio = (score - range.min) / (range.max - range.min)
    if (ratio >= 0.75) {
      return 'ok'
    }
    if (ratio >= 0.45) {
      return 'info'
    }
    if (ratio >= 0.2) {
      return 'warn'
    }
    return 'muted'
  }
  if (score >= 80) {
    return 'ok'
  }
  if (score >= 65) {
    return 'info'
  }
  if (score >= 50) {
    return 'warn'
  }
  return 'muted'
}

export function scoreTooltip(sc: ModelScores): string {
  const parts: string[] = []
  if (sc.overall !== undefined) {
    parts.push(`Overall ${sc.overall}/100`)
  }
  if (sc.coding !== undefined) {
    parts.push(`Coding ${sc.coding}/100`)
  }
  if (sc.general !== undefined) {
    parts.push(`General ${sc.general}/100`)
  }
  if (sc.rank && sc.scored_total && sc.scored_total >= 2) {
    parts.push(`Rank #${sc.rank} of ${sc.scored_total}`)
  }
  if (sc.source?.trim()) {
    parts.push(`Source: ${sc.source.trim()}`)
  }
  if (sc.url?.trim()) {
    parts.push('Click to open source')
  }
  return parts.join(' · ')
}

export function waitReasonLabel(reason: 'memory' | 'slot' | 'exclusive'): string {
  switch (reason) {
    case 'memory':
      return 'Waiting for memory'
    case 'exclusive':
      return 'Waiting for exclusive to end'
    default:
      return 'Waiting for a free slot'
  }
}

export function waitReasonDescription(reason: 'memory' | 'slot' | 'exclusive', own = false): string {
  switch (reason) {
    case 'memory':
      return 'The memory for this model is in use, or another request gets it first. Users take turns.'
    case 'exclusive':
      return 'Another user has exclusive access. The request starts after it ends.'
    default:
      return `All slots are taken, or ${own ? 'you already run as many requests as your share allows' : 'this user already runs as many requests as their share allows'}. Active users share the slots.`
  }
}

// Only for members: the API does not tell them who the other user is.
export function blockedByText(blockedBy: 'own' | 'running' | 'recent' | 'kept' | 'next'): string {
  switch (blockedBy) {
    case 'own':
      return 'Your other requests use the memory'
    case 'running':
      return 'The model of another user is in use'
    case 'recent':
      return 'Another user has just used their model'
    case 'kept':
      return 'Kept for a user with a higher access level'
    case 'next':
      return 'Another user is next'
  }
}

// Empty when the time is over or unknown.
export function timeUntil(iso: string | undefined, nowMs: number): string {
  const left = iso ? Date.parse(iso) - nowMs : 0
  return left > 0 ? `in ${formatElapsedMs(left)}` : ''
}

export function denialReasonLabel(reason: string | undefined): string {
  switch (reason) {
    case 'exclusive':
      return 'Exclusive access'
    case 'paused':
      return 'Paused'
    case 'maintenance':
      return 'Maintenance'
    case 'model_not_found':
      return 'Model not found'
    case 'model_disabled':
      return 'Model disabled'
    case 'budget_exceeded':
      return 'Budget exceeded'
    case 'pool_busy':
      return 'Pool busy'
    case 'upstream_capacity':
      return 'Upstream capacity'
    case 'upstream_response_too_large':
      return 'Response too large'
    case 'upstream_stream_error':
      return 'Stream error'
    case 'stream_interrupted':
      return 'Stream interrupted'
    case 'request_canceled':
      return 'Canceled by admin'
    case 'client_canceled':
      return 'Canceled'
    case 'upstream_error':
      return 'Upstream error'
    case 'upstream_timeout':
      return 'Upstream timeout'
    case 'upstream_account_error':
      return 'Upstream account'
    case 'upstream_refused':
      return 'Upstream refused'
    case 'upstream_rate_limit':
      return 'Upstream rate limit'
    case 'request_error':
      return 'Request error'
    default:
      return reason || ''
  }
}

export function denialReasonDescription(reason: string | undefined): string {
  switch (reason) {
    case 'exclusive':
      return 'Another user had exclusive access, and it was not going to end within the longest wait of the queue.'
    case 'paused':
      return 'This user account was paused by an admin or is waiting for approval.'
    case 'maintenance':
      return 'Maintenance drain mode was enabled, stopping new inference requests.'
    case 'model_not_found':
      return 'The model does not exist, or it is not enabled for this account.'
    case 'model_disabled':
      return 'This model was not enabled for this member account.'
    case 'budget_exceeded':
      return 'This user hit a rolling active-time budget.'
    case 'pool_busy':
      return 'The request could not start within the longest wait of the queue, or the queue was off or full. The request can be retried.'
    case 'upstream_capacity':
      return 'The upstream rejected the request for lack of memory, also when no other request was running.'
    case 'upstream_response_too_large':
      return 'A non-streaming upstream response exceeded kapi size limits.'
    case 'upstream_stream_error':
      return 'The upstream emitted an error event mid-stream.'
    case 'stream_interrupted':
      return 'The upstream stream closed unexpectedly before finishing.'
    case 'request_canceled':
      return 'An admin or the request owner canceled this in-flight request.'
    case 'client_canceled':
      return 'The caller disconnected before the request finished.'
    case 'upstream_error':
      return 'kapi could not reach the upstream or received an unexpected transport error.'
    case 'upstream_timeout':
      return 'The upstream did not start to answer within header_timeout.'
    case 'upstream_account_error':
      return 'The upstream does not accept requests from kapi. An admin sees the reason in the activity.'
    case 'upstream_refused':
      return 'The upstream does not allow this request for the account which kapi uses.'
    case 'upstream_rate_limit':
      return 'The account which kapi uses at the upstream sent too many requests. The request can be retried later.'
    default:
      return reason ? `Request stopped with reason "${reason}".` : ''
  }
}

export function formatDurationSeconds(sec: number | undefined): string {
  if (sec === undefined || sec === null || Number.isNaN(sec) || sec <= 0) {
    return '0s'
  }
  if (sec < 10) {
    return `${sec.toFixed(1)}s`
  }
  if (sec < 60) {
    const rounded = Math.round(sec)
    return rounded === 60 ? '1m' : `${rounded}s`
  }
  if (sec < 3600) {
    const totalSecs = Math.round(sec)
    if (totalSecs >= 3600) {
      return '1h'
    }
    const mins = Math.floor(totalSecs / 60)
    const rem = totalSecs % 60
    return rem > 0 ? `${mins}m ${rem}s` : `${mins}m`
  }
  const hourSec = 3600
  const daySec = 86400
  if (sec < daySec) {
    const totalMins = Math.round(sec / 60)
    if (totalMins >= 1440) {
      return '1d'
    }
    const hours = Math.floor(totalMins / 60)
    const mins = totalMins % 60
    return mins > 0 ? `${hours}h ${mins}m` : `${hours}h`
  }
  if (sec < 30 * daySec) {
    const totalHours = Math.round(sec / hourSec)
    if (totalHours >= 720) {
      return '1mo'
    }
    const days = Math.floor(totalHours / 24)
    const hours = totalHours % 24
    return hours > 0 ? `${days}d ${hours}h` : `${days}d`
  }
  const totalDays = Math.round(sec / daySec)
  if (totalDays < 365) {
    const months = Math.floor(totalDays / 30)
    const days = totalDays % 30
    return days > 0 ? `${months}mo ${days}d` : `${months}mo`
  }
  const years = Math.floor(totalDays / 365)
  const months = Math.floor((totalDays % 365) / 30)
  return months > 0 ? `${years}y ${months}mo` : `${years}y`
}

export function formatPercent(ratio: number | undefined, digits = 1): string {
  if (ratio === undefined || ratio === null || Number.isNaN(ratio)) {
    return '0%'
  }
  const pct = Math.max(0, Math.min(100, ratio * 100))
  return `${pct.toFixed(pct === 0 || pct === 100 ? 0 : digits)}%`
}

export function formatNumber(n: number | undefined): string {
  if (n === undefined || n === null || Number.isNaN(n)) {
    return '0'
  }
  return n.toLocaleString()
}

export interface DeltaInfo {
  label: string
  tone: 'up' | 'down' | 'flat'
}

export function formatDelta(cur: number, prev: number, isPoints = false): DeltaInfo | null {
  if (isPoints) {
    if (cur === 0 && prev === 0) {
      return null
    }
    const diff = (cur - prev) * 100
    if (Math.abs(diff) < 0.2) {
      return { label: 'flat', tone: 'flat' }
    }
    const sign = diff > 0 ? '+' : ''
    return { label: `${sign}${diff.toFixed(1)} pts`, tone: diff > 0 ? 'up' : 'down' }
  }

  if (prev <= 0) {
    if (cur <= 0) {
      return null
    }
    return { label: 'new', tone: 'up' }
  }
  const pct = ((cur - prev) / prev) * 100
  if (Math.abs(pct) < 0.5) {
    return { label: 'flat', tone: 'flat' }
  }
  const sign = pct > 0 ? '+' : ''
  const rounded = Math.abs(pct) >= 100 ? Math.round(pct) : Number(pct.toFixed(1))
  return { label: `${sign}${rounded}%`, tone: pct > 0 ? 'up' : 'down' }
}
