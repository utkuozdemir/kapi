import { useCallback, useRef, useState, useEffect } from 'preact/hooks'

import { getUserPortalPreview, type Status } from './api'
import { Header } from './components/Header'
import { PortalHeader } from './components/PortalHeader'
import { PortalStatusStrip } from './components/PortalStatusStrip'
import { PortalTabs } from './components/PortalTabs'
import { StatusStrip } from './components/StatusStrip'
import { Tabs } from './components/Tabs'
import { ToastStack, type ToastItem } from './components/Toast'
import type { MemberStatus } from './portalApi'
import { normalizePath, useRoute } from './router'
import { isPortalScope } from './scope'
import { useConfig, useNow, usePortalStatusPoller, useStatusPoller } from './state'
import { buildPreviewURL, parsePreviewParams } from './urlState'
import { ActivityView } from './views/ActivityView'
import { ConnectView } from './views/ConnectView'
import { ModelsView } from './views/ModelsView'
import { OverviewView } from './views/OverviewView'
import { PoolsView } from './views/PoolsView'
import { PortalOverviewView } from './views/PortalOverviewView'
import { UpstreamsView } from './views/UpstreamsView'
import { SettingsView } from './views/SettingsView'
import { UsersView } from './views/UsersView'

type UsageComp = (props: {
  status?: Status
  portalStatus?: MemberStatus
  previewMode?: boolean
  search: string
  onNavigate: (to: string, replace?: boolean) => void
}) => preact.JSX.Element

function LazyUsageView(props: {
  status?: Status
  portalStatus?: MemberStatus
  previewMode?: boolean
  search: string
  onNavigate: (to: string, replace?: boolean) => void
}) {
  const [Comp, setComp] = useState<UsageComp | null>(null)
  const [failed, setFailed] = useState(false)
  useEffect(() => {
    let active = true
    import('./views/UsageView')
      .then((mod) => {
        if (active) {
          setComp(() => mod.UsageView)
        }
      })
      .catch(() => {
        if (active) {
          setFailed(true)
        }
      })
    return () => {
      active = false
    }
  }, [])
  if (failed) {
    // After an upgrade, the server no longer has the file which this page asks for.
    return (
      <section class="panel">
        <div class="empty-state">
          <p>Could not load Usage analytics. The server may have been upgraded.</p>
          <button type="button" class="btn sm" onClick={() => window.location.reload()}>
            Reload page
          </button>
        </div>
      </section>
    )
  }
  if (!Comp) {
    return (
      <section class="panel">
        <div class="empty-state">Loading Usage analytics...</div>
      </section>
    )
  }
  return <Comp {...props} />
}

function useToasts() {
  const [toasts, setToasts] = useState<ToastItem[]>([])
  const toastIdRef = useRef(0)

  const dismissToast = useCallback((id: number) => {
    setToasts((prev) => prev.filter((item) => item.id !== id))
  }, [])

  const notify = useCallback((kind: 'ok' | 'info' | 'err', message: string) => {
    const id = ++toastIdRef.current
    setToasts((prev) => [...prev.slice(-3), { id, kind, message }])
    window.setTimeout(() => {
      setToasts((prev) => prev.filter((item) => item.id !== id))
    }, 4500)
  }, [])

  return { toasts, dismissToast, notify }
}

function PortalApp() {
  const { route, navigate } = useRoute(true)
  const { status, error, serverOffsetMs, refresh } = usePortalStatusPoller()
  const nowMs = useNow(1000) + serverOffsetMs
  const { toasts, dismissToast, notify } = useToasts()

  if (!status) {
    return (
      <main class="shell">
        <div class="panel">
          <div class="empty-state">
            {error ? (
              <span class="fail">Failed to load kapi portal: {error}</span>
            ) : (
              'Loading kapi...'
            )}
          </div>
        </div>
      </main>
    )
  }

  return (
    <main class="shell" key={status.me.id}>
      <PortalHeader status={status} onNavigate={navigate} onNotify={notify} />
      <PortalStatusStrip status={status} nowMs={nowMs} onNotify={notify} onNavigate={navigate} />
      <PortalTabs active={route.path} onNavigate={navigate} />

      {error && (
        <div class="holds-strip" role="alert">
          <div class="hold-chip">
            <span class="badge fail">OFFLINE</span>
            <span>Lost contact with kapi: {error}</span>
          </div>
        </div>
      )}

      {route.path === '/' && (
        <PortalOverviewView
          status={status}
          search={route.search}
          hash={route.hash}
          nowMs={nowMs}
          onRefresh={refresh}
          onNotify={notify}
          onNavigate={navigate}
        />
      )}
      {route.path === '/activity' && (
        <ActivityView portalStatus={status} search={route.search} nowMs={nowMs} onNavigate={navigate} />
      )}
      {route.path === '/usage' && (
        <LazyUsageView portalStatus={status} search={route.search} onNavigate={navigate} />
      )}
      {route.path === '/connect' && (
        <ConnectView
          status={status}
          search={route.search}
          hash={route.hash}
          nowMs={nowMs}
          onRefresh={refresh}
          onNotify={notify}
          onNavigate={navigate}
        />
      )}

      <footer class="footer">kapi {status.version}</footer>
      <ToastStack items={toasts} onDismiss={dismissToast} />
    </main>
  )
}

function AdminApp() {
  const { route, navigate } = useRoute(false)
  const { status, error, version, serverOffsetMs, refresh: refreshStatus } = useStatusPoller()
  // Another admin or an agent can change these at any time.
  const objects = JSON.stringify([status?.upstreams, status?.pools, status?.users].map((l) => l?.map((o) => [o.id, o.name])))
  const { config, configError, reloadConfig } = useConfig(`${route.path} ${objects}`)
  const nowMs = useNow(1000) + serverOffsetMs
  const { toasts, dismissToast, notify } = useToasts()
  const refresh = useCallback(async () => {
    await Promise.all([refreshStatus(), reloadConfig()])
  }, [refreshStatus, reloadConfig])
  const [previewStatus, setPreviewStatus] = useState<MemberStatus | null>(null)
  const [previewError, setPreviewError] = useState<string | null>(null)

  const { previewUser: previewUserId, previewTo } = parsePreviewParams(route.search)
  const previewParsedURL = new URL(previewTo, window.location.origin)
  const previewRoute = {
    path: normalizePath(previewParsedURL.pathname, true),
    search: previewParsedURL.search,
    hash: previewParsedURL.hash,
  }

  const enterPreview = useCallback(
    (userId: string) => {
      setPreviewStatus(null)
      setPreviewError(null)
      navigate(buildPreviewURL(userId))
    },
    [navigate],
  )

  const exitPreview = useCallback(() => {
    setPreviewStatus(null)
    setPreviewError(null)
    navigate('/')
  }, [navigate])

  useEffect(() => {
    if (!previewUserId) {
      setPreviewStatus(null)
      setPreviewError(null)
      return
    }
    const controller = new AbortController()
    getUserPortalPreview(previewUserId, controller.signal)
      .then((data) => {
        if (!controller.signal.aborted) {
          setPreviewStatus(data)
          setPreviewError(null)
        }
      })
      .catch((err: unknown) => {
        if (!controller.signal.aborted) {
          setPreviewError(err instanceof Error ? err.message : String(err))
        }
      })
    return () => controller.abort()
  }, [previewUserId, version])

  const previewNavigate = useCallback(
    (to: string, replace = false) => {
      if (!previewUserId) {
        return
      }
      navigate(buildPreviewURL(previewUserId, to), replace)
    },
    [navigate, previewUserId],
  )

  if (!status) {
    return (
      <main class="shell">
        <div class="panel">
          <div class="empty-state">
            {error ? (
              <span class="fail">Failed to load kapi status: {error}</span>
            ) : (
              'Loading kapi...'
            )}
          </div>
        </div>
      </main>
    )
  }

  if (previewUserId) {
    if (!previewStatus) {
      return (
        <main class="shell" key={`preview-loading:${previewUserId}`}>
          <div class="preview-bar" role="region" aria-label="Portal preview banner">
            <div class="toolbar-group">
              <span class="badge purple">PREVIEW</span>
              <span class="cell-main">Viewing portal as {previewUserId}</span>
            </div>
            <button type="button" class="btn sm" onClick={exitPreview}>
              Back to Admin
            </button>
          </div>
          <div class="panel">
            <div class="empty-state">
              {previewError ? (
                <span class="fail">Failed to load portal preview: {previewError}</span>
              ) : (
                'Loading portal preview...'
              )}
            </div>
          </div>
        </main>
      )
    }
    return (
      <main class="shell" key={`preview:${previewUserId}`}>
        <div class="preview-bar" role="region" aria-label="Portal preview banner">
          <div class="toolbar-group">
            <span class="badge purple">PREVIEW</span>
            <span class="cell-main">Viewing portal as</span>
            <select
              id="preview-switch-user"
              class="select sm"
              aria-label="Switch previewed user"
              value={previewUserId}
              onChange={(e) => {
                const next = (e.currentTarget).value
                if (next) {
                  setPreviewStatus(null)
                  setPreviewError(null)
                  navigate(buildPreviewURL(next, previewTo), true)
                }
              }}
            >
              {status.users.map((u) => (
                <option key={u.id} value={u.id}>
                  {u.name}
                  {u.role === 'admin' ? ' (admin)' : ''}
                </option>
              ))}
            </select>
            <span class="muted">Read-only preview</span>
          </div>
          <button type="button" class="btn sm" onClick={exitPreview}>
            Back to Admin
          </button>
        </div>

        <PortalHeader status={previewStatus} previewMode onNavigate={previewNavigate} onNotify={notify} />
        <PortalStatusStrip
          status={previewStatus}
          nowMs={nowMs}
          readOnly
          onNotify={notify}
          onNavigate={previewNavigate}
        />
        <PortalTabs active={previewRoute.path} onNavigate={previewNavigate} />

        {error && (
          <div class="holds-strip" role="alert">
            <div class="hold-chip">
              <span class="badge fail">OFFLINE</span>
              <span>Lost contact with kapi: {error}</span>
            </div>
          </div>
        )}

        {previewRoute.path === '/' && (
          <PortalOverviewView
            status={previewStatus}
            search={previewRoute.search}
            hash={previewRoute.hash}
            nowMs={nowMs}
            previewMode
            onRefresh={refresh}
            onNotify={notify}
            onNavigate={previewNavigate}
          />
        )}
        {previewRoute.path === '/activity' && (
          <ActivityView
            portalStatus={previewStatus}
            previewMode
            search={previewRoute.search}
            nowMs={nowMs}
            onNavigate={previewNavigate}
          />
        )}
        {previewRoute.path === '/usage' && (
          <LazyUsageView
            portalStatus={previewStatus}
            previewMode
            search={previewRoute.search}
            onNavigate={previewNavigate}
          />
        )}
        {previewRoute.path === '/connect' && (
          <ConnectView
            status={previewStatus}
            search={previewRoute.search}
            hash={previewRoute.hash}
            nowMs={nowMs}
            previewMode
            onNotify={notify}
            onNavigate={previewNavigate}
          />
        )}

        <footer class="footer">kapi {status.version}</footer>
        <ToastStack items={toasts} onDismiss={dismissToast} />
      </main>
    )
  }

  return (
    <main class="shell">
      <Header
        status={status}
        onNavigate={navigate}
        onRefresh={refresh}
        onNotify={notify}
        onPreviewUser={enterPreview}
      />
      {status.upstreams.length > 0 && (
        <StatusStrip status={status} config={config} nowMs={nowMs} onRefresh={refresh} onNotify={notify} onNavigate={navigate} />
      )}
      <Tabs
        active={route.path}
        poolCount={status.pools.length}
        upstreamCount={status.upstreams.length}
        upstreamsDown={status.upstreams.some((u) => u.checked_at && !u.healthy)}
        userCount={status.users.length}
        modelCount={status.models.length}
        staleCount={status.stale_models.length}
        dashboardUrl={status.ui?.dashboard_url}
        onNavigate={navigate}
      />

      {error && (
        <div class="holds-strip" role="alert">
          <div class="hold-chip">
            <span class="badge fail">OFFLINE</span>
            <span>Lost contact with kapi: {error}</span>
          </div>
        </div>
      )}

      {route.path === '/' && (
        <OverviewView
          status={status}
          config={config}
          version={version}
          hash={route.hash}
          nowMs={nowMs}
          onNavigate={navigate}
          onRefresh={refresh}
          onNotify={notify}
        />
      )}
      {route.path === '/pools' && (
        <PoolsView
          status={status}
          config={config}
          hash={route.hash}
          nowMs={nowMs}
          onNavigate={navigate}
          onRefresh={refresh}
          onNotify={notify}
        />
      )}
      {route.path === '/upstreams' && (
        <UpstreamsView
          status={status}
          config={config}
          configError={configError}
          search={route.search}
          hash={route.hash}
          nowMs={nowMs}
          onNavigate={navigate}
          onRefresh={refresh}
          onNotify={notify}
        />
      )}
      {route.path === '/users' && (
        <UsersView
          status={status}
          config={config}
          search={route.search}
          hash={route.hash}
          nowMs={nowMs}
          onNavigate={navigate}
          onRefresh={refresh}
          onNotify={notify}
          onPreviewUser={enterPreview}
        />
      )}
      {route.path === '/models' && (
        <ModelsView
          status={status}
          config={config}
          search={route.search}
          hash={route.hash}
          nowMs={nowMs}
          onNavigate={navigate}
          onRefresh={refresh}
          onNotify={notify}
        />
      )}
      {route.path === '/activity' && (
        <ActivityView status={status} search={route.search} nowMs={nowMs} onNavigate={navigate} />
      )}
      {route.path === '/usage' && (
        <LazyUsageView status={status} search={route.search} onNavigate={navigate} />
      )}
      {route.path === '/connect' && (
        <ConnectView
          adminStatus={status}
          proxyListen={config?.proxy_listen}
          search={route.search}
          hash={route.hash}
          nowMs={nowMs}
          onNotify={notify}
          onNavigate={navigate}
        />
      )}
      {route.path === '/settings' && (
        <SettingsView status={status} config={config} configError={configError} hash={route.hash} onNavigate={navigate} />
      )}

      <footer class="footer">kapi {status.version}</footer>
      <ToastStack items={toasts} onDismiss={dismissToast} />
    </main>
  )
}

const PORTAL = isPortalScope()

export function App() {
  return PORTAL ? <PortalApp /> : <AdminApp />
}
