import { useCallback, useEffect, useState } from 'preact/hooks'

import { basePath, currentPath } from './base'
import { normalizeHash } from './urlState'

export type RoutePath = '/' | '/upstreams' | '/users' | '/models' | '/activity' | '/usage' | '/settings' | '/connect'

export interface RouteState {
  path: RoutePath
  search: string
  hash: string
}

export function normalizePath(raw: string, isPortal: boolean): RoutePath {
  if (isPortal) {
    switch (raw) {
      case '/activity':
        return '/activity'
      case '/usage':
        return '/usage'
      case '/connect':
        return '/connect'
      default:
        return '/'
    }
  }
  switch (raw) {
    case '/upstreams':
      return '/upstreams'
    case '/users':
      return '/users'
    case '/models':
      return '/models'
    case '/activity':
      return '/activity'
    case '/usage':
      return '/usage'
    case '/connect':
      return '/connect'
    case '/settings':
      return '/settings'
    default:
      return '/'
  }
}

export function useRoute(isPortal = false) {
  const [route, setRoute] = useState<RouteState>(() => ({
    path: normalizePath(currentPath(), isPortal),
    search: window.location.search,
    hash: normalizeHash(window.location.hash),
  }))

  useEffect(() => {
    const normalized = normalizePath(currentPath(), isPortal)
    const curHash = normalizeHash(window.location.hash)
    if (window.location.pathname !== basePath + normalized) {
      window.history.replaceState(null, '', `${basePath}${normalized}${window.location.search}${curHash}`)
    }
    const sync = () => {
      setRoute({
        path: normalizePath(currentPath(), isPortal),
        search: window.location.search,
        hash: normalizeHash(window.location.hash),
      })
    }
    window.addEventListener('popstate', sync)
    window.addEventListener('hashchange', sync)
    return () => {
      window.removeEventListener('popstate', sync)
      window.removeEventListener('hashchange', sync)
    }
  }, [isPortal])

  const navigate = useCallback(
    (to: string, replace = false) => {
      const url = new URL(to, window.location.origin)
      const next: RouteState = {
        path: normalizePath(url.pathname, isPortal),
        search: url.search,
        hash: normalizeHash(url.hash),
      }
      const target = `${basePath}${next.path}${next.search}${next.hash}`
      const { pathname, search, hash } = window.location
      if (next.hash && target === `${pathname}${search}${hash}`) {
        scrollToHash(next.hash) // the route stays the same, so useHashScroll does not run
        return
      }
      if (replace) {
        window.history.replaceState(null, '', target)
      } else {
        window.history.pushState(null, '', target)
      }
      setRoute(next)
    },
    [isPortal],
  )

  return { route, navigate }
}

export function scrollToHash(hash: string) {
  const id = hash.startsWith('#') ? hash.slice(1) : hash
  if (id) {
    document.getElementById(id)?.scrollIntoView({ behavior: 'smooth', block: 'start' })
  }
}

// Leaves a click with a modifier key to the browser. Otherwise the click handlers of the links open them in this tab.
export function openLinksInNewTabs() {
  document.addEventListener(
    'click',
    (e) => {
      const modified = e.metaKey || e.ctrlKey || e.shiftKey
      if (modified && e.target instanceof Element && e.target.closest('a[href]')) {
        e.stopPropagation()
      }
    },
    true,
  )
}

export function useHashScroll(hash: string, ready = true) {
  useEffect(() => {
    if (!ready || !hash) {
      return
    }
    const raf = window.requestAnimationFrame(() => scrollToHash(hash))
    return () => window.cancelAnimationFrame(raf)
  }, [hash, ready])
}
