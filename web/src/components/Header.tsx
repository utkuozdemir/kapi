import { useState } from 'preact/hooks'

import { apiRequest, type Status } from '../api'
import { appURL } from '../base'
import { copyTextToClipboard } from '../portalBaseUrl'
import { buildURL } from '../urlState'
import { Popover } from './Popover'
import { ThemeToggle } from './ThemeToggle'
import { UpstreamChip } from './UpstreamChip'

interface HeaderProps {
  status: Status
  onNavigate: (to: string) => void
  onRefresh: () => Promise<void>
  onNotify: (kind: 'ok' | 'info' | 'err', message: string) => void
  onViewAs: (userId: string) => void
}

function compactURL(raw: string): string {
  return raw.replace(/^https?:\/\//i, '').replace(/\/$/, '')
}

export function Header({ status, onNavigate, onRefresh, onNotify, onViewAs }: HeaderProps) {
  const [maintOpen, setMaintOpen] = useState(false)
  const [reason, setReason] = useState('')
  const [busy, setBusy] = useState(false)
  const [copied, setCopied] = useState(false)

  const poolNames = Object.fromEntries(status.pools.map((g) => [g.id, g.name]))
  const showPools = status.pools.length > 1

  const copyProxyURL = async () => {
    const url = status.ui?.proxy_url
    if (!url) {
      return
    }
    if (await copyTextToClipboard(url)) {
      setCopied(true)
      onNotify('ok', `Copied ${url}`)
      window.setTimeout(() => setCopied(false), 1500)
    } else {
      onNotify('err', 'Failed to copy proxy URL to clipboard')
    }
  }

  const enableMaintenance = async (e: Event) => {
    e.preventDefault()
    setBusy(true)
    try {
      const payload = reason.trim() ? { reason: reason.trim() } : {}
      await apiRequest('PUT', '/maintenance', payload)
      setReason('')
      setMaintOpen(false)
      onNotify('info', 'Maintenance mode enabled')
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  const disableMaintenance = async () => {
    setBusy(true)
    try {
      await apiRequest('DELETE', '/maintenance')
      onNotify('ok', 'Maintenance mode ended')
      await onRefresh()
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <header class="header">
      <div class="brand-group">
        <a
          class="brand"
          href={appURL('/')}
          onClick={(e) => {
            e.preventDefault()
            onNavigate('/')
          }}
        >
          <img src={appURL('/static/logo-small.svg')} alt="kapi logo" />
          <span>kapi</span>
        </a>
        <UpstreamChip
          upstreams={status.upstreams}
          poolNames={poolNames}
          showPools={showPools}
          onSelectUpstream={(id) => onNavigate(buildURL('/upstreams', { upstream: id }))}
        />
        {status.ui?.proxy_url && (
          <button
            type="button"
            class={`proxy-chip ${copied ? 'copied' : ''}`}
            onClick={() => void copyProxyURL()}
            title={`Copy proxy URL: ${status.ui.proxy_url}`}
            aria-label={`Copy proxy URL ${status.ui.proxy_url}`}
          >
            <span class="proxy-chip-text">{compactURL(status.ui.proxy_url)}</span>
            {copied ? (
              <svg viewBox="0 0 16 16" width="12" height="12" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                <path d="M3.25 8.5L6.5 11.75L12.75 4.75" />
              </svg>
            ) : (
              <svg viewBox="0 0 16 16" width="12" height="12" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                <rect x="5.5" y="5.5" width="8" height="8" rx="1.5" />
                <path d="M10.5 5.5V3.75A1.25 1.25 0 0 0 9.25 2.5h-5.5A1.25 1.25 0 0 0 2.5 3.75v5.5a1.25 1.25 0 0 0 1.25 1.25H5.5" />
              </svg>
            )}
          </button>
        )}
      </div>

      <div class="header-actions">
        <a class="btn sm" href="https://github.com/utkuozdemir/kapi" target="_blank" rel="noopener noreferrer">
          GitHub
        </a>
        <ThemeToggle />
        {status.users.length > 0 && (
          <select
            id="admin-view-as"
            class="select sm"
            aria-label="View portal as user"
            value=""
            onChange={(e) => {
              const sel = e.currentTarget
              if (sel.value) {
                onViewAs(sel.value)
                sel.value = ''
              }
            }}
          >
            <option value="">View as...</option>
            {status.users.map((u) => (
              <option key={u.id} value={u.id}>
                {u.name}
                {u.role === 'admin' ? ' (admin)' : ''}
              </option>
            ))}
          </select>
        )}
        {status.maintenance.enabled ? (
          <button type="button" class="btn sm danger solid" disabled={busy} onClick={() => void disableMaintenance()}>
            End maintenance
          </button>
        ) : (
          <Popover
            open={maintOpen}
            onClose={() => setMaintOpen(false)}
            trigger={
              <button
                type="button"
                class="btn sm danger"
                disabled={busy}
                aria-expanded={maintOpen}
                onClick={() => setMaintOpen((v) => !v)}
              >
                Maintenance
              </button>
            }
          >
            <form onSubmit={(e) => void enableMaintenance(e)}>
              <div class="popover-title">Enable maintenance drain</div>
              <div class="popover-field">
                <label htmlFor="maint-reason">Reason (optional)</label>
                <input
                  id="maint-reason"
                  class="input"
                  type="text"
                  maxLength={120}
                  placeholder="Swapping models"
                  value={reason}
                  onInput={(e) => setReason((e.currentTarget).value)}
                />
              </div>
              <div class="popover-actions">
                <button type="button" class="btn sm" onClick={() => setMaintOpen(false)}>
                  Cancel
                </button>
                <button type="submit" class="btn sm danger solid" disabled={busy}>
                  Enable
                </button>
              </div>
            </form>
          </Popover>
        )}
      </div>
    </header>
  )
}
