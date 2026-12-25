import { useCallback, useEffect, useRef, useState } from 'preact/hooks'

import { APIError, getConfig, getStatus, type ConfigSummary, type Status } from './api'
import type { Portal } from './portal'
import type { MemberStatus } from './portalApi'

const POLL_INTERVAL_MS = 5000
const POLL_TIMEOUT_MS = 15_000

export function useNow(intervalMs = 1000): number {
  const [now, setNow] = useState(() => Date.now())

  useEffect(() => {
    const id = window.setInterval(() => setNow(Date.now()), intervalMs)
    return () => window.clearInterval(id)
  }, [intervalMs])

  return now
}

export function usePoller<T extends { now: string }>(
  fetcher: (signal: AbortSignal) => Promise<T>,
  clearWithoutUser = false, // the user is signed out or removed
  pollWhenHidden?: () => boolean,
) {
  const [status, setStatus] = useState<T | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [version, setVersion] = useState(0)
  const [serverOffsetMs, setServerOffsetMs] = useState(0)
  const genRef = useRef(0)
  const inflightRef = useRef<AbortController | null>(null)

  const refresh = useCallback(async () => {
    const gen = ++genRef.current
    inflightRef.current?.abort()
    const controller = new AbortController()
    inflightRef.current = controller
    let timedOut = false
    const timeout = window.setTimeout(() => {
      timedOut = true
      controller.abort()
    }, POLL_TIMEOUT_MS)

    try {
      const next = await fetcher(controller.signal)
      if (gen !== genRef.current) {
        return
      }
      const parsedNow = Date.parse(next.now)
      if (!Number.isNaN(parsedNow)) {
        setServerOffsetMs(parsedNow - Date.now())
      }
      setStatus(next)
      setError(null)
      setVersion((v) => v + 1)
    } catch (err: unknown) {
      if (gen !== genRef.current || (controller.signal.aborted && !timedOut)) {
        return
      }
      if (clearWithoutUser && err instanceof APIError && (err.status === 401 || err.code === 'not_found')) {
        setStatus(null)
      }
      if (timedOut) {
        setError(`No answer from the server within ${POLL_TIMEOUT_MS / 1000} seconds`)
        return
      }
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      window.clearTimeout(timeout)
      if (inflightRef.current === controller) {
        inflightRef.current = null
      }
    }
  }, [fetcher, clearWithoutUser])

  useEffect(() => {
    void refresh()

    const tick = () => {
      if (!inflightRef.current && (!document.hidden || pollWhenHidden?.())) {
        void refresh()
      }
    }

    const timer = window.setInterval(tick, POLL_INTERVAL_MS)
    document.addEventListener('visibilitychange', tick)

    return () => {
      window.clearInterval(timer)
      document.removeEventListener('visibilitychange', tick)
      inflightRef.current?.abort()
    }
  }, [refresh, pollWhenHidden])

  return { status, error, version, serverOffsetMs, refresh }
}

export function useStatusPoller() {
  return usePoller<Status>(getStatus, false)
}

function isPortalAlertArmed(): boolean {
  try {
    return window.localStorage.getItem('kapi_notify_open') === '1'
  } catch {
    return false
  }
}

export function usePortalStatusPoller({ api, readOnly }: Portal) {
  return usePoller<MemberStatus>(api.getMyStatus, true, readOnly ? undefined : isPortalAlertArmed)
}

// The objects with their settings and owners. They change rarely, so they are loaded for every page and after every change
// instead of being polled.
export function useConfig(page: string) {
  const [config, setConfig] = useState<ConfigSummary | null>(null)
  const [configError, setConfigError] = useState<string | null>(null)
  const latestRef = useRef(0)

  const reloadConfig = useCallback(async () => {
    const request = ++latestRef.current
    try {
      const next = await getConfig()
      if (request === latestRef.current) {
        setConfig(next)
        setConfigError(null)
      }
    } catch (err: unknown) {
      if (request === latestRef.current) {
        setConfigError(err instanceof Error ? err.message : String(err))
      }
    }
  }, [])

  useEffect(() => {
    void reloadConfig()
  }, [reloadConfig, page])

  return { config, configError, reloadConfig }
}

// The state of a form or a button which changes something: whether it is running and why it failed.
export function useAction() {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)

  const run = useCallback(async (action: () => Promise<void>) => {
    setBusy(true)
    setError(null)
    try {
      await action()
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }, [])

  return { busy, error, run }
}
