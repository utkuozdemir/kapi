export type URLParamValue = string | null | undefined

export function normalizeHash(raw?: string | null): string {
  if (!raw) {
    return ''
  }
  const trimmed = raw.trim()
  if (!trimmed || trimmed === '#') {
    return ''
  }
  return trimmed.startsWith('#') ? trimmed : `#${trimmed}`
}

export function buildURL(
  path: string,
  params?: Record<string, URLParamValue>,
  hash?: string,
): string {
  const sp = new URLSearchParams()
  if (params) {
    for (const [key, value] of Object.entries(params)) {
      if (value !== null && value !== undefined && value !== '') {
        sp.set(key, value)
      }
    }
  }
  const qs = sp.toString()
  const h = normalizeHash(hash)
  return `${path}${qs ? `?${qs}` : ''}${h}`
}

export function patchURL(
  path: string,
  currentSearch: string,
  patch: Record<string, URLParamValue>,
  hash?: string,
): string {
  const sp = new URLSearchParams(currentSearch)
  for (const [key, value] of Object.entries(patch)) {
    if (value === null || value === undefined || value === '') {
      sp.delete(key)
    } else {
      sp.set(key, value)
    }
  }
  const qs = sp.toString()
  const h = normalizeHash(hash)
  return `${path}${qs ? `?${qs}` : ''}${h}`
}

// The parameters of "View as" in the admin UI.
export interface PreviewParams {
  previewUser: string | null
  previewTo: string
}

export function parsePreviewParams(search: string): PreviewParams {
  const sp = new URLSearchParams(search)
  const rawUser = sp.get('preview')?.trim() ?? ''
  const previewUser = rawUser || null
  const rawTo = sp.get('preview_to')?.trim() ?? ''
  const previewTo = /^\/(?![/\\])/.test(rawTo) ? rawTo : '/'
  return { previewUser, previewTo }
}

export function buildPreviewURL(userId: string, previewTo?: string): string {
  const trimmedTo = previewTo?.trim() ?? ''
  return buildURL('/', {
    preview: userId,
    preview_to: trimmedTo && trimmedTo !== '/' ? trimmedTo : undefined,
  })
}

// Returns the same page for another user, without the client and the request of the previous one.
export function forOtherUser(previewTo: string): string {
  const url = new URL(previewTo, 'http://kapi')
  return url.pathname === '/activity' || url.pathname === '/usage'
    ? patchURL(url.pathname, url.search, { client: null, id: null }, url.hash)
    : previewTo
}
