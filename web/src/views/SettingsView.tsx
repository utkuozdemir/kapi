import { useState } from 'preact/hooks'

import type { ConfigSummary, Status } from '../api'
import { appURL } from '../base'
import { InfoTip } from '../components/InfoTip'
import { formatBytes } from '../format'
import { copyTextToClipboard } from '../portalBaseUrl'
import { useHashScroll } from '../router'

interface SettingsViewProps {
  status: Status
  config: ConfigSummary | null
  configError: string | null
  hash?: string
  onNavigate: (to: string) => void
}

export function SettingsView({ status, config: cfg, configError, hash = '', onNavigate }: SettingsViewProps) {
  const [copiedProxy, setCopiedProxy] = useState(false)
  useHashScroll(hash, Boolean(cfg))

  const copyProxyURL = async (url: string) => {
    if (await copyTextToClipboard(url)) {
      setCopiedProxy(true)
      window.setTimeout(() => setCopiedProxy(false), 1500)
    }
  }

  if (!cfg) {
    return (
      <section class="panel">
        <div class={`empty-state${configError ? ' fail' : ''}`}>
          {configError ? `Failed to load the settings: ${configError}` : 'Loading the settings...'}
        </div>
      </section>
    )
  }

  const pageLink = (to: string, label: string) => (
    <a
      href={appURL(to)}
      onClick={(e) => {
        e.preventDefault()
        onNavigate(to)
      }}
    >
      {label}
    </a>
  )
  const instancePanel = (
    <section id="instance" class="panel">
      <div class="panel-head">
        <h2 class="panel-title">
          Instance &amp; Listeners
          <InfoTip
            text="Split listener addresses: proxy for API keys, optional trusted proxy for identity headers, and admin for the admin UI and /metrics."
            label="About listeners"
          />
        </h2>
        <div class="row-actions">
          <a class="btn sm" href={appURL('/api/v1/openapi.yaml')} target="_blank" rel="noopener noreferrer">
            OpenAPI spec
          </a>
          <a class="btn sm" href={appURL('/metrics')} target="_blank" rel="noopener noreferrer">
            Metrics
          </a>
        </div>
      </div>
      <div class="panel-body">
        <dl class="dl" style={{ marginBottom: 0 }}>
          <dt>Version</dt>
          <dd class="mono">{status.version}</dd>
          <dt>Proxy listen</dt>
          <dd class="mono">{cfg.proxy_listen}</dd>
          <dt>Trusted proxy</dt>
          <dd class="mono">{cfg.trusted_proxy_listen || 'disabled'}</dd>
          <dt>Trusted header</dt>
          <dd class="mono">{cfg.trusted_header || '-'}</dd>
          <dt>Trusted name header</dt>
          <dd class="mono">{cfg.trusted_name_header || '-'}</dd>
          <dt>Auto-provision</dt>
          <dd>
            <span class={`pill ${cfg.trusted_auto_provision && cfg.trusted_auto_provision !== 'disabled' ? 'info' : ''}`}>
              {cfg.trusted_auto_provision || 'disabled'}
            </span>
          </dd>
          <dt>MCP role</dt>
          <dd class="mono">{cfg.mcp?.role || 'none (MCP is off)'}</dd>
          <dt>Max body</dt>
          <dd class="mono num">{formatBytes(cfg.max_body_bytes)}</dd>
          <dt>Admin listen</dt>
          <dd class="mono">{cfg.admin_listen}</dd>
          {cfg.admin_hosts && cfg.admin_hosts.length > 0 && (
            <>
              <dt>Admin host names</dt>
              <dd class="mono">{cfg.admin_hosts.join(', ')}</dd>
            </>
          )}
          <dt>State file</dt>
          <dd class="mono">{cfg.state_file || 'in-memory'}</dd>
          <dt>Event storage</dt>
          <dd class="mono">{cfg.storage?.path || 'in-memory (:memory:)'}</dd>
          <dt>Activity buffer</dt>
          <dd class="mono num">{cfg.storage.activity_buffer_size} events</dd>
          <dt>Event retention</dt>
          <dd class="mono">{cfg.storage?.retention || 'none'}</dd>
          {(cfg.ui.proxy_url || status.ui?.proxy_url) && (
            <>
              <dt>Proxy URL</dt>
              <dd class="mono">
                <span style={{ marginRight: '8px' }}>{cfg.ui.proxy_url || status.ui?.proxy_url}</span>
                <button
                  type="button"
                  class="btn sm"
                  onClick={() => void copyProxyURL(cfg.ui.proxy_url || status.ui?.proxy_url || '')}
                >
                  {copiedProxy ? 'Copied' : 'Copy'}
                </button>
              </dd>
            </>
          )}
          {(cfg.ui.dashboard_url || status.ui?.dashboard_url) && (
            <>
              <dt>Dashboard URL</dt>
              <dd class="mono">
                <a
                  href={cfg.ui.dashboard_url || status.ui?.dashboard_url}
                  target="_blank"
                  rel="noopener noreferrer"
                >
                  {cfg.ui.dashboard_url || status.ui?.dashboard_url}
                </a>
              </dd>
            </>
          )}
        </dl>
      </div>
    </section>
  )

  const policyPanel = (
    <section id="policy" class="panel">
      <div class="panel-head">
        <h2 class="panel-title">
          Defaults
          <InfoTip
            text="From the config files, the environment variables and the flags. The changes which you make in the admin UI are in state.yaml."
            label="About defaults"
          />
        </h2>
      </div>
      <div class="panel-body">
        <dl class="dl" style={{ marginBottom: 0 }}>
          <dt>Who can use new models</dt>
          <dd>{cfg.policy.default_member_access === 'allow' ? 'Members' : 'Only admins'}</dd>
          {!cfg.default_upstreams_managed && (
            <>
              <dt>
                Short model names
                <InfoTip
                  text="A model name without an upstream, such as qwen3, leads to the first upstream in this list which has the model."
                  label="About short model names"
                />
              </dt>
              <dd class="mono">
                {cfg.default_upstreams && cfg.default_upstreams.length > 0 ? cfg.default_upstreams.join(', ') : 'none'}
              </dd>
            </>
          )}
          {cfg.strip_model_prefixes && cfg.strip_model_prefixes.length > 0 && (
            <>
              <dt>Strip prefixes</dt>
              <dd class="mono">{cfg.strip_model_prefixes.join(', ')}</dd>
            </>
          )}
          <dt>API keys per portal user</dt>
          <dd class="mono num">
            {cfg.policy.max_user_api_keys && cfg.policy.max_user_api_keys > 0
              ? cfg.policy.max_user_api_keys
              : 'disabled'}
          </dd>
        </dl>
      </div>
    </section>
  )

  return (
    <div>
      <p class="page-lead">
        kapi reads these settings when it starts, or they protect the admin UI itself. They can only be changed in the
        config file. You find the rest under {pageLink('/upstreams', 'Upstreams')}, {pageLink('/users', 'Users')} and{' '}
        {pageLink('/models', 'Models')}.
      </p>
      <div class="settings-grid">
        {instancePanel}
        {policyPanel}
      </div>
    </div>
  )
}
