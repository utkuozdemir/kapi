import { appURL } from '../base'
import type { RoutePath } from '../router'

interface TabsProps {
  active: RoutePath
  poolCount: number
  upstreamCount: number
  upstreamsDown: boolean
  userCount: number
  modelCount: number
  staleCount: number
  dashboardUrl?: string
  onNavigate: (to: string) => void
}

interface TabDef {
  path: RoutePath
  label: string
  count?: number
  warn?: boolean
}

export function Tabs({ active, poolCount, upstreamCount, upstreamsDown, userCount, modelCount, staleCount, dashboardUrl, onNavigate }: TabsProps) {
  const tabs: TabDef[] = [
    { path: '/', label: 'Overview' },
    { path: '/pools', label: 'Pools', count: poolCount },
    { path: '/upstreams', label: 'Upstreams', count: upstreamCount, warn: upstreamsDown },
    { path: '/users', label: 'Users', count: userCount },
    { path: '/models', label: 'Models', count: modelCount + staleCount, warn: staleCount > 0 },
    { path: '/activity', label: 'Activity' },
    { path: '/usage', label: 'Usage' },
    { path: '/connect', label: 'Connect' },
    { path: '/settings', label: 'Settings' },
  ]

  return (
    <nav class="tabs" aria-label="Console sections">
      {tabs.map((tab) => {
        const isActive = active === tab.path
        return (
          <a
            key={tab.path}
            href={appURL(tab.path)}
            class={`tab ${isActive ? 'active' : ''}`}
            aria-current={isActive ? 'page' : undefined}
            onClick={(e) => {
              e.preventDefault()
              onNavigate(tab.path)
            }}
          >
            <span>{tab.label}</span>
            {tab.count !== undefined && (
              <span class={`tab-count num ${tab.warn ? 'warn' : ''}`}>{tab.count}</span>
            )}
          </a>
        )
      })}
      {dashboardUrl && (
        <a
          href={dashboardUrl}
          target="_blank"
          rel="noopener noreferrer"
          class="tab tab-ext"
          title="Open external Grafana dashboard"
        >
          <span>Grafana</span>
          <svg viewBox="0 0 16 16" width="12" height="12" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
            <path d="M6.5 3.5H3.75A1.25 1.25 0 0 0 2.5 4.75v7.5A1.25 1.25 0 0 0 3.75 13.5h7.5a1.25 1.25 0 0 0 1.25-1.25V9.5" />
            <path d="M9.5 2.5h4v4" />
            <path d="M13.5 2.5L7.5 8.5" />
          </svg>
        </a>
      )}
    </nav>
  )
}
