import type { ActivityEvent } from './api'
import type { PortalActivityEvent } from './portalApi'

type ExportEvent = ActivityEvent | PortalActivityEvent

function sanitizeCSVCell(raw: string | number | boolean | null | undefined): string {
  if (raw === undefined || raw === null) {
    return ''
  }
  let text = String(raw)
  if (/^[=+\-@\t\r]/.test(text)) {
    text = `'${text}`
  }
  if (/[",\r\n]/.test(text)) {
    return `"${text.replace(/"/g, '""')}"`
  }
  return text
}

export function triggerFileDownload(filename: string, content: string, mimeType: string): void {
  const blob = new Blob([content], { type: mimeType })
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = filename
  document.body.appendChild(a)
  a.click()
  a.remove()
  window.setTimeout(() => URL.revokeObjectURL(url), 1000)
}

export function exportActivityCSV(events: ExportEvent[], filename = 'kapi-activity.csv'): void {
  const headers = [
    'id',
    'at',
    'upstream',
    'listener',
    'user',
    'client',
    'model',
    'kind',
    'endpoint',
    'stream',
    'status',
    'denied',
    'reason',
    'runtime_state',
    'duration_ms',
    'ttft_ms',
    'decode_seconds',
    'input_tokens',
    'cache_read_tokens',
    'output_tokens',
  ]
  const lines = [headers.join(',')]
  for (const ev of events) {
    lines.push(
      [
        ev.id,
        ev.at,
        ev.upstream,
        ev.listener ?? '',
        'user' in ev ? ev.user : '',
        ev.client,
        ev.model,
        ev.kind,
        ev.endpoint,
        ev.stream ? 'true' : 'false',
        ev.status,
        ev.denied ? 'true' : 'false',
        ev.reason ?? '',
        ev.runtime_state ?? '',
        ev.duration_ms ?? '',
        ev.ttft_ms ?? '',
        ev.decode_seconds ?? '',
        ev.input_tokens ?? '',
        ev.cache_read_tokens ?? '',
        ev.output_tokens ?? '',
      ]
        .map(sanitizeCSVCell)
        .join(','),
    )
  }
  triggerFileDownload(filename, `${lines.join('\n')}\n`, 'text/csv;charset=utf-8')
}

export function exportJSON(data: unknown, filename: string): void {
  triggerFileDownload(filename, `${JSON.stringify(data, null, 2)}\n`, 'application/json;charset=utf-8')
}
