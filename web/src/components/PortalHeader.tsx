import { useState } from 'preact/hooks'

import { appURL } from '../base'
import { READ_ONLY_TITLE, usePortal } from '../portal'
import type { MemberStatus } from '../portalApi'
import { copyTextToClipboard, portalBaseURL } from '../portalBaseUrl'
import { buildURL } from '../urlState'
import { ThemeToggle } from './ThemeToggle'
import { UpstreamChip } from './UpstreamChip'

interface PortalHeaderProps {
  status: MemberStatus
  onNavigate: (to: string) => void
  onNotify: (kind: 'ok' | 'info' | 'err', message: string) => void
}

function compactURL(raw: string): string {
  return raw.replace(/^https?:\/\//i, '').replace(/\/$/, '')
}

export function PortalHeader({ status, onNavigate, onNotify }: PortalHeaderProps) {
  const [copied, setCopied] = useState(false)

  const { readOnly, href } = usePortal()
  const proxyURL = portalBaseURL(readOnly)

  const poolNames = Object.fromEntries(status.pools.map((g) => [g.id, g.name]))
  const showPools = status.pools.length > 1

  const copyProxyURL = async () => {
    if (!proxyURL) {
      return
    }
    const ok = await copyTextToClipboard(proxyURL)
    if (ok) {
      setCopied(true)
      onNotify('ok', `Copied ${proxyURL}`)
      window.setTimeout(() => setCopied(false), 1500)
    } else {
      onNotify('err', 'Failed to copy proxy URL to clipboard')
    }
  }

  return (
    <header class="header">
      <div class="brand-group">
        <a
          class="brand"
          href={href('/')}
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
          onSelectUpstream={(id) => onNavigate(buildURL('/', { upstream: id }, 'models'))}
        />
        {proxyURL && (
          <button
            type="button"
            class={`proxy-chip ${copied ? 'copied' : ''}`}
            onClick={() => void copyProxyURL()}
            disabled={readOnly}
            title={readOnly ? READ_ONLY_TITLE : `Copy proxy URL: ${proxyURL}`}
            aria-label={`Copy proxy URL ${proxyURL}`}
          >
            <span class="proxy-chip-text">{compactURL(proxyURL)}</span>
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
        <span class="pill" title={status.me.client ? `Client: ${status.me.client}` : undefined}>
          You · {status.me.name}
        </span>
      </div>
    </header>
  )
}
