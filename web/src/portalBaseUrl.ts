// "View as" runs on the address of the admin UI, and kapi does not know the one of the portal.
export function portalBaseURL(viewAs: boolean): string {
  return `${viewAs ? 'https://<your-portal-host>' : window.location.origin}/v1`
}

// The address for clients with an API key. Without ui.proxy_url it is the proxy listener on the host of this page.
export function proxyBaseURL(configured: string | undefined, proxyListen: string | undefined): string {
  const url = configured?.trim().replace(/\/+$/, '')
  if (url || !proxyListen) {
    return url ?? ''
  }
  const [, host, port] = /^(.*):(\d+)$/.exec(proxyListen) ?? []
  const anyHost = !host || host === '0.0.0.0' || host === '[::]'
  return port ? `http://${anyHost ? window.location.hostname : host}:${port}/v1` : ''
}

export async function copyTextToClipboard(text: string): Promise<boolean> {
  if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(text)
      return true
    } catch {
      // Fall through to execCommand fallback for non-HTTPS origins.
    }
  }
  if (typeof document === 'undefined') {
    return false
  }
  const textarea = document.createElement('textarea')
  textarea.value = text
  textarea.setAttribute('readonly', '')
  textarea.style.position = 'fixed'
  textarea.style.opacity = '0'
  textarea.style.pointerEvents = 'none'
  document.body.appendChild(textarea)
  textarea.select()
  let copied = false
  try {
    // oxlint-disable-next-line typescript/no-deprecated -- the only way without HTTPS
    copied = document.execCommand('copy')
  } catch {
    copied = false
  } finally {
    document.body.removeChild(textarea)
  }
  return copied
}
