import { Fragment } from 'preact'
import { useCallback, useEffect, useMemo, useRef, useState } from 'preact/hooks'

import type { Status } from './api'
import { appURL } from './base'
import { Header } from './components/Header'
import { PortalHeader } from './components/PortalHeader'
import { PortalStatusStrip } from './components/PortalStatusStrip'
import { PortalTabs } from './components/PortalTabs'
import { StatusStrip } from './components/StatusStrip'
import { Tabs } from './components/Tabs'
import { ToastStack, type ToastItem } from './components/Toast'
import { PortalContext, usePortal, type Portal } from './portal'
import { portalAPI, type MemberStatus } from './portalApi'
import { normalizePath, scrollToHash, useRoute, type RouteState } from './router'
import { isPortalScope } from './scope'
import { useConfig, usePortalStatusPoller, useStatusPoller } from './state'
import { buildPreviewURL, forOtherUser, parsePreviewParams } from './urlState'
import { ActivityView } from './views/ActivityView'
import { ConnectView } from './views/ConnectView'
import { ModelsView } from './views/ModelsView'
import { OverviewView } from './views/OverviewView'
import { PortalOverviewView } from './views/PortalOverviewView'
import { UpstreamsView } from './views/UpstreamsView'
import { SettingsView } from './views/SettingsView'
import { UsersView } from './views/UsersView'

type UsageComp = (props: {
  status?: Status
  portalStatus?: MemberStatus
  search: string
  onNavigate: (to: string, replace?: boolean) => void
}) => preact.JSX.Element

function LazyUsageView(props: {
  status?: Status
  portalStatus?: MemberStatus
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

interface PortalPagesProps {
  route: RouteState
  navigate: (to: string, replace?: boolean) => void
}

function PortalPages({ route, navigate }: PortalPagesProps) {
  const { status, error, serverOffsetMs, refresh } = usePortalStatusPoller(usePortal())
  const { toasts, dismissToast, notify } = useToasts()

  if (!status) {
    return (
      <div class="panel">
        <div class="empty-state">
          {error ? <span class="fail">Failed to load kapi portal: {error}</span> : 'Loading kapi...'}
        </div>
      </div>
    )
  }

  return (
    <Fragment key={status.me.id}>
      <PortalHeader status={status} onNavigate={navigate} onNotify={notify} />
      <PortalStatusStrip status={status} serverOffsetMs={serverOffsetMs} onNotify={notify} onNavigate={navigate} />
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
          serverOffsetMs={serverOffsetMs}
          onRefresh={refresh}
          onNotify={notify}
          onNavigate={navigate}
        />
      )}
      {route.path === '/activity' && (
        <ActivityView portalStatus={status} search={route.search} serverOffsetMs={serverOffsetMs} onNavigate={navigate} />
      )}
      {route.path === '/usage' && (
        <LazyUsageView portalStatus={status} search={route.search} onNavigate={navigate} />
      )}
      {route.path === '/connect' && (
        <ConnectView
          status={status}
          search={route.search}
          hash={route.hash}
          serverOffsetMs={serverOffsetMs}
          onRefresh={refresh}
          onNotify={notify}
          onNavigate={navigate}
        />
      )}

      <footer class="footer">kapi {status.version}</footer>
      <ToastStack items={toasts} onDismiss={dismissToast} />
    </Fragment>
  )
}

function PortalApp() {
  const { route, navigate } = useRoute(true)

  return (
    <main class="shell">
      <PortalPages route={route} navigate={navigate} />
    </main>
  )
}

interface ViewAsProps {
  userId: string
  to: string // the page of the portal, with its search and hash
  users: Status['users']
  onNavigate: (to: string, replace?: boolean) => void
  onExit: () => void
}

// Shows the portal of a user with the pages and the API which the user gets, but read-only.
function ViewAs({ userId, to, users, onNavigate, onExit }: ViewAsProps) {
  const portal = useMemo<Portal>(
    () => ({
      api: portalAPI(`/users/${encodeURIComponent(userId)}/portal`),
      readOnly: true,
      href: (page) => appURL(buildPreviewURL(userId, page)),
    }),
    [userId],
  )
  const url = new URL(to, window.location.origin)
  const navigate = useCallback(
    (page: string, replace = false) => {
      const target = buildPreviewURL(userId, page)
      if (page.includes('#') && target === buildPreviewURL(userId, to)) {
        scrollToHash(new URL(page, window.location.origin).hash) // the route stays the same, so useHashScroll does not run
        return
      }
      onNavigate(target, replace)
    },
    [userId, to, onNavigate],
  )

  return (
    <main class="shell">
      <div class="preview-bar" role="region" aria-label="View as">
        <div class="toolbar-group">
          <span class="badge purple">VIEW AS</span>
          <select
            id="preview-switch-user"
            class="select sm"
            aria-label="View as another user"
            value={userId}
            onChange={(e) => onNavigate(buildPreviewURL(e.currentTarget.value, forOtherUser(to)), true)}
          >
            {!users.some((u) => u.id === userId) && <option value={userId}>{userId}</option>}
            {users.map((u) => (
              <option key={u.id} value={u.id}>
                {u.name}
                {u.role === 'admin' ? ' (admin)' : ''}
              </option>
            ))}
          </select>
          <span class="muted">The portal as this user sees it, read-only</span>
        </div>
        <button type="button" class="btn sm" onClick={onExit}>
          Back to Admin
        </button>
      </div>
      <PortalContext.Provider value={portal}>
        <PortalPages
          key={userId}
          route={{ path: normalizePath(url.pathname, true), search: url.search, hash: url.hash }}
          navigate={navigate}
        />
      </PortalContext.Provider>
    </main>
  )
}

function AdminApp() {
  const { route, navigate } = useRoute(false)
  const { previewUser, previewTo } = parsePreviewParams(route.search)
  const { status, error, version, serverOffsetMs, refresh: refreshStatus } = useStatusPoller(Boolean(previewUser))
  // Another admin or an agent can change these at any time.
  const objects = useMemo(
    () =>
      status
        ? JSON.stringify([status.upstreams, status.pools, status.users].map((l) => l.map((o) => [o.id, o.name])))
        : '',
    [status],
  )
  const { config, configError, reloadConfig } = useConfig(
    status && !previewUser ? `${route.path} ${objects}` : null,
  )
  const { toasts, dismissToast, notify } = useToasts()
  const refresh = useCallback(async () => {
    await Promise.all([refreshStatus(), reloadConfig()])
  }, [refreshStatus, reloadConfig])
  const adminPageRef = useRef('/')
  if (!previewUser) {
    adminPageRef.current = `${route.path}${route.search}${route.hash}`
  }
  const viewAs = useCallback((userId: string) => navigate(buildPreviewURL(userId)), [navigate])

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

  if (previewUser) {
    return (
      <ViewAs
        userId={previewUser}
        to={previewTo}
        users={status.users}
        onNavigate={navigate}
        onExit={() => navigate(adminPageRef.current)}
      />
    )
  }

  return (
    <main class="shell">
      <Header
        status={status}
        onNavigate={navigate}
        onRefresh={refresh}
        onNotify={notify}
        onViewAs={viewAs}
      />
      {status.upstreams.length > 0 && (
        <StatusStrip status={status} serverOffsetMs={serverOffsetMs} onRefresh={refresh} onNotify={notify} onNavigate={navigate} />
      )}
      <Tabs
        active={route.path}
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
          search={route.search}
          hash={route.hash}
          serverOffsetMs={serverOffsetMs}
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
          serverOffsetMs={serverOffsetMs}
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
          serverOffsetMs={serverOffsetMs}
          onNavigate={navigate}
          onRefresh={refresh}
          onNotify={notify}
          onViewAs={viewAs}
        />
      )}
      {route.path === '/models' && (
        <ModelsView
          status={status}
          config={config}
          search={route.search}
          hash={route.hash}
          serverOffsetMs={serverOffsetMs}
          onNavigate={navigate}
          onRefresh={refresh}
          onNotify={notify}
        />
      )}
      {route.path === '/activity' && (
        <ActivityView status={status} search={route.search} serverOffsetMs={serverOffsetMs} onNavigate={navigate} />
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
          serverOffsetMs={serverOffsetMs}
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
