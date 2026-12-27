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
          <svg viewBox="0 0 24 24" width="14" height="14" fill="currentColor" aria-hidden="true">
            <path d="M12 .297c-6.63 0-12 5.373-12 12 0 5.303 3.438 9.8 8.205 11.385.6.113.82-.258.82-.577 0-.285-.01-1.04-.015-2.04-3.338.724-4.042-1.61-4.042-1.61C4.422 18.07 3.633 17.7 3.633 17.7c-1.087-.744.084-.729.084-.729 1.205.084 1.838 1.236 1.838 1.236 1.07 1.835 2.809 1.305 3.495.998.108-.776.417-1.305.76-1.605-2.665-.3-5.466-1.332-5.466-5.93 0-1.31.465-2.38 1.235-3.22-.135-.303-.54-1.523.105-3.176 0 0 1.005-.322 3.3 1.23.96-.267 1.98-.399 3-.405 1.02.006 2.04.138 3 .405 2.28-1.552 3.285-1.23 3.285-1.23.645 1.653.24 2.873.12 3.176.765.84 1.23 1.91 1.23 3.22 0 4.61-2.805 5.625-5.475 5.92.42.36.81 1.096.81 2.22 0 1.606-.015 2.896-.015 3.286 0 .315.21.69.825.57C20.565 22.092 24 17.592 24 12.297c0-6.627-5.373-12-12-12" />
          </svg>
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
