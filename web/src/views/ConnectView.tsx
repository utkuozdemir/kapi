import { useEffect, useMemo, useRef, useState } from 'preact/hooks'

import type { Status } from '../api'
import { APIKeysPanel } from '../components/APIKeysPanel'
import { KindPill } from '../components/KindPill'
import {
  buildClaudeCodeSettings,
  buildClaudeCodeShell,
  buildCodexConfig,
  buildOpenCodeConfig,
  buildQuickTestCommands,
  connectModelName,
  defaultChatModelId,
  eligibleChatModels,
  formatContextWindow,
  isOcrTagged,
  makeConnectTarget,
  nonChatEndpointRows,
  reconcileSelectedIds,
  type ConnectModel,
} from '../connectTemplates'
import {
  computeScoreRanges,
  denialReasonDescription,
  formatAge,
  formatElapsedMs,
  formatTimestamp,
  scoreTone,
} from '../format'
import { listMyActivity, type MemberStatus, type PortalActivityEvent } from '../portalApi'
import { copyTextToClipboard, portalOrigin, PREVIEW_PORTAL_ORIGIN } from '../portalBaseUrl'
import { useHashScroll } from '../router'
import { patchURL } from '../urlState'

interface ConnectViewProps {
  status?: MemberStatus
  adminStatus?: Status
  search?: string
  hash?: string
  nowMs?: number
  previewMode?: boolean
  onRefresh?: () => Promise<void>
  onNotify: (kind: 'ok' | 'info' | 'err', message: string) => void
  onNavigate?: (to: string, replace?: boolean) => void
}

type ClientTab = 'opencode' | 'other' | 'claude' | 'codex' | 'curl'

const CLIENT_TABS: Array<{ id: ClientTab; label: string; subtitle: string }> = [
  { id: 'opencode', label: 'OpenCode', subtitle: 'Config snippet (v2)' },
  { id: 'other', label: 'Other apps', subtitle: 'Base URL, key, model' },
  { id: 'claude', label: 'Claude Code', subtitle: 'Anthropic Messages' },
  { id: 'codex', label: 'Codex CLI', subtitle: 'OpenAI Responses' },
  { id: 'curl', label: 'Quick test', subtitle: 'Verify with curl' },
]

interface CopyButtonProps {
  value: string
  label?: string
  disabled?: boolean
  disabledTitle?: string
  onNotify: (kind: 'ok' | 'info' | 'err', message: string) => void
}

function CopyButton({ value, label = 'Copy', disabled, disabledTitle, onNotify }: CopyButtonProps) {
  const [copied, setCopied] = useState(false)

  const handleCopy = async () => {
    if (disabled || !value) {
      return
    }
    const ok = await copyTextToClipboard(value)
    if (ok) {
      setCopied(true)
      onNotify('ok', 'Copied to clipboard')
      window.setTimeout(() => setCopied(false), 1500)
    } else {
      onNotify('err', 'Failed to copy to clipboard')
    }
  }

  return (
    <button
      type="button"
      class="btn sm"
      disabled={disabled || !value}
      title={disabled ? disabledTitle : undefined}
      onClick={() => void handleCopy()}
    >
      {copied ? 'Copied' : label}
    </button>
  )
}

function downloadJSON(filename: string, contents: string) {
  const blob = new Blob([contents], { type: 'application/json;charset=utf-8' })
  const url = URL.createObjectURL(blob)
  const link = document.createElement('a')
  link.href = url
  link.download = filename
  document.body.appendChild(link)
  link.click()
  document.body.removeChild(link)
  URL.revokeObjectURL(url)
}

interface CodeBlockCardProps {
  title: string
  hint?: string
  code: string
  actionsDisabled?: boolean
  disabledTitle?: string
  downloadFilename?: string
  onNotify: (kind: 'ok' | 'info' | 'err', message: string) => void
}

function CodeBlockCard({
  title,
  hint,
  code,
  actionsDisabled,
  disabledTitle,
  downloadFilename,
  onNotify,
}: CodeBlockCardProps) {
  return (
    <div class="connect-block">
      <div class="connect-block-head">
        <div>
          <span class="connect-block-title">{title}</span>
          {hint && <span class="muted"> {hint}</span>}
        </div>
        <div class="connect-block-actions">
          {downloadFilename && (
            <button
              type="button"
              class="btn sm"
              disabled={actionsDisabled || !code}
              title={actionsDisabled ? disabledTitle : `Download ${downloadFilename}`}
              onClick={() => {
                downloadJSON(downloadFilename, code)
                onNotify('ok', `Downloaded ${downloadFilename}`)
              }}
            >
              Download
            </button>
          )}
          <CopyButton
            value={code}
            disabled={actionsDisabled}
            disabledTitle={disabledTitle}
            onNotify={onNotify}
          />
        </div>
      </div>
      <pre class="code-block">{code}</pre>
    </div>
  )
}

function formatModelOption(m: ConnectModel): string {
  const parts = [connectModelName(m)]
  if (m.kind) {
    parts.push(`[${m.kind}]`)
  }
  const ctxLabel = formatContextWindow(m.context_window)
  if (ctxLabel) {
    parts.push(`(${ctxLabel})`)
  } else if (m.tags && m.tags.length > 0) {
    parts.push(`(${m.tags.join(', ')})`)
  }
  return parts.join(' ')
}

function capabilityLabels(m: ConnectModel): string[] {
  const labels: string[] = []
  if (m.capabilities?.tools) {
    labels.push('tools')
  }
  if (m.capabilities?.reasoning) {
    labels.push('reasoning')
  }
  if (m.capabilities?.vision) {
    labels.push('vision')
  }
  return labels
}

export function ConnectView({
  status,
  adminStatus,
  search = '',
  hash = '',
  nowMs,
  previewMode,
  onRefresh,
  onNotify,
  onNavigate,
}: ConnectViewProps) {
  const urlParams = useMemo(() => new URLSearchParams(search), [search])
  const rawClient = urlParams.get('client')
  const client: ClientTab =
    rawClient === 'other' || rawClient === 'claude' || rawClient === 'codex' || rawClient === 'curl'
      ? rawClient
      : 'opencode'
  const portalAuthTab: 'trusted' | 'api_key' = urlParams.get('auth') === 'api_key' ? 'api_key' : 'trusted'
  const openCodeMode: 'merge' | 'full' = urlParams.get('opencode') === 'full' ? 'full' : 'merge'
  const claudeMode: 'shell' | 'settings' = urlParams.get('claude') === 'settings' ? 'settings' : 'shell'
  const [selectedOpenCodeIds, setSelectedOpenCodeIds] = useState<string[] | null>(null)
  const [selectedChatModel, setSelectedChatModel] = useState<string>('')
  const [selectedAnyModel, setSelectedAnyModel] = useState<string>('')
  const [watchingSince, setWatchingSince] = useState<string | null>(null)
  const [detectedEvent, setDetectedEvent] = useState<PortalActivityEvent | null>(null)

  useHashScroll(hash)

  const setClient = (next: ClientTab) => {
    if (onNavigate) {
      onNavigate(patchURL('/connect', search, { client: next === 'opencode' ? null : next }, hash), true)
    }
  }

  const setPortalAuthTab = (next: 'trusted' | 'api_key') => {
    if (onNavigate) {
      onNavigate(patchURL('/connect', search, { auth: next === 'trusted' ? null : next }, hash), true)
    }
  }

  const setOpenCodeMode = (next: 'merge' | 'full') => {
    if (onNavigate) {
      onNavigate(patchURL('/connect', search, { opencode: next === 'merge' ? null : next }, hash), true)
    }
  }

  const setClaudeMode = (next: 'shell' | 'settings') => {
    if (onNavigate) {
      onNavigate(patchURL('/connect', search, { claude: next === 'shell' ? null : next }, hash), true)
    }
  }

  const updateChatModel = (next: string) => {
    setSelectedChatModel(next)
    if (onNavigate) {
      onNavigate(patchURL('/connect', search, { model: next || null }, hash), true)
    }
  }

  const requestedModel = useMemo(() => {
    if (!search) {
      return ''
    }
    const name = new URLSearchParams(search).get('model') ?? ''
    const models: ConnectModel[] = (adminStatus ?? status)?.models ?? []
    return models.find((m) => m.id === name || m.short_name === name)?.id ?? name
  }, [search, adminStatus, status])

  const isAdminAPIKeyMode = Boolean(adminStatus) && !previewMode
  const adminProxyURL = adminStatus?.ui?.proxy_url?.trim().replace(/\/+$/, '') || ''
  const portalProxyURL = status?.proxy_url?.trim().replace(/\/+$/, '') || ''
  const hasPortalKeys =
    Boolean(status) &&
    !isAdminAPIKeyMode &&
    (status!.max_api_keys > 0 || status!.me.clients.some((c) => Boolean(c.key)))
  const showPortalAuthToggle = hasPortalKeys && Boolean(portalProxyURL)
  const useAPIKeySnippets = isAdminAPIKeyMode || (showPortalAuthToggle && portalAuthTab === 'api_key')
  const missingAdminProxyURL = isAdminAPIKeyMode && !adminProxyURL
  const actionsDisabled = Boolean(previewMode) || missingAdminProxyURL
  const disabledTitle = previewMode
    ? 'Copy is disabled in admin preview mode'
    : 'Set ui.proxy_url in config.yaml to enable copy and download'

  const target = useMemo(() => {
    if (isAdminAPIKeyMode) {
      return makeConnectTarget(adminProxyURL || 'https://<your-proxy-host>/v1', 'api_key')
    }
    if (showPortalAuthToggle && portalAuthTab === 'api_key') {
      return makeConnectTarget(portalProxyURL, 'api_key')
    }
    const origin = portalOrigin(previewMode) ?? PREVIEW_PORTAL_ORIGIN
    return makeConnectTarget(`${origin}/v1`, 'trusted')
  }, [isAdminAPIKeyMode, adminProxyURL, showPortalAuthToggle, portalAuthTab, portalProxyURL, previewMode])

  const allModels: ConnectModel[] = useMemo(
    () => (adminStatus ? adminStatus.models : (status?.models.filter((m) => m.enabled) ?? [])),
    [adminStatus, status],
  )
  const scoreRanges = useMemo(() => computeScoreRanges(allModels), [allModels])
  const chatModels = useMemo(() => eligibleChatModels(allModels), [allModels])
  const nonChatRows = useMemo(() => nonChatEndpointRows(allModels), [allModels])

  const openCodeIds = useMemo(
    () => reconcileSelectedIds(selectedOpenCodeIds, chatModels),
    [selectedOpenCodeIds, chatModels],
  )

  useEffect(() => {
    setSelectedOpenCodeIds((prev) => {
      const next = reconcileSelectedIds(prev, chatModels)
      if (prev && prev.length === next.length && prev.every((id, i) => id === next[i])) {
        return prev
      }
      return next
    })
  }, [chatModels])

  const appliedRequestedRef = useRef('')
  useEffect(() => {
    const fallbackChat = defaultChatModelId(allModels)
    const shouldApplyRequested =
      Boolean(requestedModel) &&
      appliedRequestedRef.current !== requestedModel &&
      allModels.some((m) => m.id === requestedModel)
    const wantedChat =
      shouldApplyRequested && chatModels.some((m) => m.id === requestedModel) ? requestedModel : ''
    const wantedAny = shouldApplyRequested ? requestedModel : ''
    if (shouldApplyRequested) {
      appliedRequestedRef.current = requestedModel
    } else if (!requestedModel) {
      appliedRequestedRef.current = ''
    }
    setSelectedChatModel((prev) => {
      if (wantedChat) {
        return wantedChat
      }
      if (prev && chatModels.some((m) => m.id === prev)) {
        return prev
      }
      return fallbackChat
    })
    setSelectedAnyModel((prev) => {
      if (wantedAny) {
        return wantedAny
      }
      if (prev && allModels.some((m) => m.id === prev)) {
        return prev
      }
      return fallbackChat || allModels[0]?.id || ''
    })
    if (wantedChat) {
      setSelectedOpenCodeIds((prev) => {
        const current = reconcileSelectedIds(prev, chatModels)
        return current.includes(wantedChat) ? current : [wantedChat, ...current]
      })
    }
  }, [allModels, chatModels, requestedModel])

  const hasStatus = Boolean(status)
  useEffect(() => {
    if (!watchingSince || previewMode || !hasStatus) {
      return
    }
    let active = true
    const ctrl = new AbortController()
    const poll = () => {
      listMyActivity({ since: watchingSince, limit: 1, sort: 'newest' }, ctrl.signal)
        .then((page) => {
          if (!active) return
          if (page.events.length > 0) {
            setDetectedEvent(page.events[0])
            setWatchingSince(null)
            onNotify(
              page.events[0].denied || page.events[0].status >= 400 ? 'err' : 'ok',
              `Received request on ${page.events[0].model || page.events[0].endpoint} (HTTP ${page.events[0].status})`,
            )
          }
        })
        .catch(() => {})
    }
    poll()
    const timer = window.setInterval(poll, 2500)
    return () => {
      active = false
      ctrl.abort()
      window.clearInterval(timer)
    }
  }, [watchingSince, previewMode, hasStatus, onNotify])

  const selectedOpenCodeModels = useMemo(() => {
    const chosen = new Set(openCodeIds)
    return chatModels.filter((m) => chosen.has(m.id))
  }, [chatModels, openCodeIds])

  const toggleOpenCodeModel = (id: string) => {
    setSelectedOpenCodeIds((prev) => {
      const current = reconcileSelectedIds(prev, chatModels)
      if (current.includes(id)) {
        return current.filter((item) => item !== id)
      }
      return [...current, id]
    })
  }

  const openCodeOutput = useMemo(
    () => buildOpenCodeConfig(target, selectedOpenCodeModels, openCodeMode),
    [target, selectedOpenCodeModels, openCodeMode],
  )

  const chatModel = chatModels.find((m) => m.id === selectedChatModel)
  const anyModel = allModels.find((m) => m.id === selectedAnyModel)
  const claudeOutput = useMemo(() => {
    if (!chatModel) {
      return ''
    }
    return claudeMode === 'shell'
      ? buildClaudeCodeShell(target, chatModel)
      : buildClaudeCodeSettings(target, chatModel)
  }, [target, chatModel, claudeMode])

  const codexOutput = useMemo(
    () => (chatModel ? buildCodexConfig(target, chatModel) : null),
    [target, chatModel],
  )

  const quickTest = useMemo(
    () => buildQuickTestCommands(target, chatModel ? connectModelName(chatModel) : ''),
    [target, chatModel],
  )

  const noModels = allModels.length === 0
  const noChatModels = chatModels.length === 0
  const anySelectedWithoutMeta = selectedOpenCodeModels.some(
    (m) => !m.context_window && !m.max_output_tokens && !m.capabilities,
  )

  return (
    <div class="connect-stack">
      {previewMode && (
        <div class="connect-note warn" role="note">
          <strong>Admin preview mode.</strong> The address{' '}
          <span class="mono">{target.anthropicBaseURL}</span> is a placeholder so you do not copy
          the admin listener URL. Copy and download are disabled here.
        </div>
      )}

      {missingAdminProxyURL && (
        <div class="connect-note warn" role="note">
          <strong>Proxy URL not configured.</strong> Set <span class="mono">ui.proxy_url</span> in{' '}
          <span class="mono">config.yaml</span> to show your real API-key proxy endpoint. Copy and
          download are disabled until then.
        </div>
      )}

      {status && !isAdminAPIKeyMode && (
        <div id="api-keys">
          <APIKeysPanel
            status={status}
            previewMode={previewMode}
            onRefresh={onRefresh}
            onNotify={onNotify}
            onNavigate={onNavigate}
          />
        </div>
      )}

      {status && !isAdminAPIKeyMode && !previewMode && (
        <section class="panel" aria-label="Live connection check">
          <div class="panel-head">
            <h2 class="panel-title">Connection Check</h2>
            <div class="row-actions">
              {watchingSince ? (
                <button type="button" class="btn sm" onClick={() => setWatchingSince(null)}>
                  Stop watching
                </button>
              ) : (
                <button
                  type="button"
                  class="btn sm primary"
                  onClick={() => {
                    setDetectedEvent(null)
                    setWatchingSince(new Date((nowMs ?? Date.now()) - 1000).toISOString())
                  }}
                >
                  {detectedEvent ? 'Watch again' : 'Watch for test request'}
                </button>
              )}
            </div>
          </div>
          <div class="connect-body">
            {watchingSince ? (
              <div class="live-stage">
                <span class="live-pulse-dot" aria-hidden="true" />
                <span>
                  Waiting for your next request... Run a snippet below or send a message from your
                  client.
                </span>
              </div>
            ) : detectedEvent ? (
              <div class="connect-check-result">
                <div class="pill-list">
                  <span
                    class={`badge ${
                      detectedEvent.denied
                        ? 'warn'
                        : detectedEvent.status >= 200 && detectedEvent.status < 300
                          ? 'ok'
                          : 'fail'
                    } num`}
                  >
                    HTTP {detectedEvent.status}
                  </span>
                  <span class="mono">{detectedEvent.model || detectedEvent.endpoint}</span>
                  <span class="pill">{detectedEvent.client}</span>
                  {detectedEvent.listener && <span class="pill">{detectedEvent.listener}</span>}
                  {detectedEvent.ttft_ms ? (
                    <span class="muted num">TTFT {formatElapsedMs(detectedEvent.ttft_ms)}</span>
                  ) : null}
                  {onNavigate && (
                    <button
                      type="button"
                      class="btn sm"
                      onClick={() => onNavigate(`/activity?id=${detectedEvent.id}`)}
                    >
                      Inspect
                    </button>
                  )}
                </div>
                {(detectedEvent.reason_detail || detectedEvent.reason) && (
                  <p class="muted" style={{ margin: '6px 0 0' }}>
                    {detectedEvent.reason_detail || denialReasonDescription(detectedEvent.reason)}
                  </p>
                )}
              </div>
            ) : (
              <p class="connect-sub" style={{ margin: 0 }}>
                After configuring a client below, click <strong>Watch for test request</strong> and
                send a test prompt. kapi will confirm when your request arrives without asking you to
                paste any API key into the browser.
              </p>
            )}
          </div>
        </section>
      )}

      <section id="setup" class="panel">
        <div class="panel-head">
          <h2 class="panel-title">Connect a client</h2>
          {showPortalAuthToggle ? (
            <div class="seg" role="group" aria-label="Authentication mode">
              <button
                type="button"
                aria-pressed={portalAuthTab === 'trusted'}
                onClick={() => setPortalAuthTab('trusted')}
              >
                Trusted access
              </button>
              <button
                type="button"
                aria-pressed={portalAuthTab === 'api_key'}
                onClick={() => setPortalAuthTab('api_key')}
              >
                API key
              </button>
            </div>
          ) : (
            <span class="muted">
              {useAPIKeySnippets ? 'API-key listener' : 'Authenticated through the proxy'}
            </span>
          )}
        </div>
        <div class="connect-body">
          {isAdminAPIKeyMode ? (
            <p class="connect-lead">
              These configs target your API-key listener (<span class="mono">{target.baseURL}</span>
              ). Replace <span class="mono">YOUR_API_KEY</span> with a client key from{' '}
              <span class="mono">config.yaml</span>.
            </p>
          ) : useAPIKeySnippets ? (
            <p class="connect-lead">
              These configs target the API-key listener (<span class="mono">{target.baseURL}</span>
              ). Replace <span class="mono">YOUR_API_KEY</span> with a personal key created above.
            </p>
          ) : (
            <>
              <p class="connect-lead">
                When your device reaches <span class="mono">kapi</span> through the same network
                proxy as your browser (for example Tailscale Serve), no API key is needed. If a
                client asks for a non-empty key, enter any placeholder such as{' '}
                <span class="mono">kapi</span>.
              </p>
              <p class="connect-sub">
                If you signed in through a browser login page (such as Authelia, Authentik,
                oauth2-proxy, or Cloudflare Access), terminal tools cannot reuse that browser
                session. Ask your admin for an API key if the quick test below returns a login page
                or <span class="mono">401</span>.
              </p>
            </>
          )}

          <div class="connect-client-grid" role="tablist" aria-label="Client setup guides">
            {CLIENT_TABS.map((tab) => {
              const active = client === tab.id
              return (
                <button
                  key={tab.id}
                  type="button"
                  role="tab"
                  aria-selected={active}
                  class={`connect-client-card ${active ? 'active' : ''}`}
                  onClick={() => setClient(tab.id)}
                >
                  <span class="connect-client-name">{tab.label}</span>
                  <span class="connect-client-sub">{tab.subtitle}</span>
                </button>
              )
            })}
          </div>
        </div>
      </section>

      {client === 'opencode' && (
        <section class="panel" role="tabpanel" aria-label="OpenCode setup">
          <div class="panel-head">
            <h2 class="panel-title">OpenCode (v2)</h2>
            <div class="seg" role="group" aria-label="OpenCode snippet mode">
              <button
                type="button"
                class={openCodeMode === 'merge' ? 'active' : ''}
                onClick={() => setOpenCodeMode('merge')}
              >
                Add to existing config
              </button>
              <button
                type="button"
                class={openCodeMode === 'full' ? 'active' : ''}
                onClick={() => setOpenCodeMode('full')}
              >
                New config file
              </button>
            </div>
          </div>
          <div class="connect-body">
            {noChatModels ? (
              <div class="empty-state">
                No chat models are enabled for your account. Ask your admin to enable a chat model
                to use OpenCode.
              </div>
            ) : (
              <>
                <p class="connect-sub">
                  {openCodeMode === 'merge'
                    ? 'Paste this entry inside "providers" in your existing ~/.config/opencode/opencode.json or opencode.jsonc file.'
                    : 'Download or save this as ~/.config/opencode/opencode.json if you do not have an OpenCode config yet.'}
                </p>

                <div class="connect-model-list" aria-label="Select models for OpenCode">
                  {chatModels.map((m) => {
                    const checked = openCodeIds.includes(m.id)
                    const ocr = isOcrTagged(m)
                    const ctxLabel = formatContextWindow(m.context_window)
                    const caps = capabilityLabels(m)
                    const adminOnly = Boolean(m.admin_only || m.member_enabled === false)
                    const offSince = m.disabled_since || m.member_access_changed_at
                    return (
                      <label key={m.id} class={`connect-model-row ${checked ? 'checked' : ''}`}>
                        <input
                          type="checkbox"
                          checked={checked}
                          onChange={() => toggleOpenCodeModel(m.id)}
                        />
                        <span class="mono connect-model-id">{connectModelName(m)}</span>
                        <KindPill kind={m.kind} />
                        {ctxLabel && <span class="pill num">{ctxLabel}</span>}
                        {caps.map((cap) => (
                          <span key={cap} class="pill connect-cap-pill">
                            {cap}
                          </span>
                        ))}
                        {m.tags?.map((tag) => (
                          <span key={tag} class="pill">
                            {tag}
                          </span>
                        ))}
                        {ocr && (
                          <span class="muted connect-model-hint">OCR, unchecked by default</span>
                        )}
                        {adminOnly && (
                          <>
                            <span class="pill purple">Admin only</span>
                            <span
                              class="muted connect-model-hint"
                              title={offSince ? formatTimestamp(offSince) : undefined}
                            >
                              {offSince
                                ? `Off for members (${formatAge(offSince, nowMs ?? Date.now())})`
                                : 'Off for members'}
                            </span>
                          </>
                        )}
                        {m.scores?.overall !== undefined && (
                          <span
                            class={`pill ${scoreTone(m.scores.overall, scoreRanges.overall)} num connect-score`}
                          >
                            {m.scores.overall}
                          </span>
                        )}
                      </label>
                    )
                  })}
                </div>

                {selectedOpenCodeModels.length === 0 ? (
                  <div class="empty-state">Select at least one model above to generate config.</div>
                ) : (
                  <CodeBlockCard
                    title={
                      openCodeMode === 'merge'
                        ? 'Provider entry'
                        : '~/.config/opencode/opencode.json'
                    }
                    hint={openCodeMode === 'merge' ? '(under "providers")' : undefined}
                    code={openCodeOutput}
                    actionsDisabled={actionsDisabled}
                    disabledTitle={disabledTitle}
                    downloadFilename={openCodeMode === 'full' ? 'opencode.json' : undefined}
                    onNotify={onNotify}
                  />
                )}

                {anySelectedWithoutMeta && (
                  <p class="connect-sub">
                    Some selected models have no configured <span class="mono">max_output_tokens</span>{' '}
                    or <span class="mono">capabilities</span>. Admins can set them under{' '}
                    <span class="mono">models.&lt;id&gt;</span> in{' '}
                    <span class="mono">config.yaml</span> so generated configs include exact limits
                    and tool/reasoning flags.
                  </p>
                )}
              </>
            )}
          </div>
        </section>
      )}

      {client === 'other' && (
        <section class="panel" role="tabpanel" aria-label="Other OpenAI-compatible apps">
          <div class="panel-head">
            <h2 class="panel-title">Other OpenAI-compatible apps</h2>
          </div>
          <div class="connect-body">
            {noModels ? (
              <div class="empty-state">No models are enabled for your account yet.</div>
            ) : (
              <>
                <p class="connect-sub">
                  Use these three values in any app running on your own computer that accepts an
                  OpenAI-compatible endpoint (for example Cline or a self-hosted Open WebUI).
                </p>
                <div class="connect-fields">
                  <div class="connect-field-row">
                    <span class="connect-field-label">Base URL</span>
                    <code class="connect-field-value mono">{target.baseURL}</code>
                    <CopyButton
                      value={target.baseURL}
                      disabled={actionsDisabled}
                      disabledTitle={disabledTitle}
                      onNotify={onNotify}
                    />
                  </div>
                  <div class="connect-field-row">
                    <span class="connect-field-label">API key</span>
                    <code class="connect-field-value mono">{target.apiKey}</code>
                    <CopyButton
                      value={target.apiKey}
                      disabled={actionsDisabled}
                      disabledTitle={disabledTitle}
                      onNotify={onNotify}
                    />
                  </div>
                  <div class="connect-field-row">
                    <label class="connect-field-label" for="connect-any-model">
                      Model ID
                    </label>
                    <select
                      id="connect-any-model"
                      class="select sm connect-select"
                      value={selectedAnyModel}
                      onChange={(e) => {
                        const val = (e.currentTarget as HTMLSelectElement).value
                        setSelectedAnyModel(val)
                        if (onNavigate) {
                          onNavigate(patchURL('/connect', search, { model: val || null }, hash), true)
                        }
                      }}
                    >
                      {allModels.map((m) => (
                        <option key={m.id} value={m.id}>
                          {formatModelOption(m)}
                        </option>
                      ))}
                    </select>
                    <CopyButton
                      value={anyModel ? connectModelName(anyModel) : ''}
                      disabled={actionsDisabled}
                      disabledTitle={disabledTitle}
                      onNotify={onNotify}
                    />
                  </div>
                </div>

                <ul class="connect-bullets">
                  <li>
                    <strong>Chatbox / Cherry Studio:</strong> if the app automatically appends{' '}
                    <span class="mono">/v1/chat/completions</span>, paste{' '}
                    <span class="mono">{target.anthropicBaseURL}</span> (without{' '}
                    <span class="mono">/v1</span>) so the path does not duplicate{' '}
                    <span class="mono">/v1/v1</span>.
                  </li>
                  <li>
                    <strong>Cloud-routed editors:</strong> apps like Cursor send custom base URL
                    requests from their own cloud servers, so they cannot reach a private or
                    tailnet address.
                  </li>
                  {!isAdminAPIKeyMode && (
                    <li>
                      <strong>Electron / browser apps:</strong> the trusted listener rejects POST
                      requests carrying a browser <span class="mono">Origin</span> header.
                    </li>
                  )}
                </ul>
              </>
            )}
          </div>
        </section>
      )}

      {client === 'claude' && (
        <section class="panel" role="tabpanel" aria-label="Claude Code setup">
          <div class="panel-head">
            <h2 class="panel-title">Claude Code</h2>
            <div class="seg" role="group" aria-label="Claude Code setup format">
              <button
                type="button"
                class={claudeMode === 'shell' ? 'active' : ''}
                onClick={() => setClaudeMode('shell')}
              >
                Single session
              </button>
              <button
                type="button"
                class={claudeMode === 'settings' ? 'active' : ''}
                onClick={() => setClaudeMode('settings')}
              >
                settings.json
              </button>
            </div>
          </div>
          <div class="connect-body">
            <div class="connect-note" role="note">
              <strong>Prerequisite:</strong> <span class="mono">kapi</span> forwards{' '}
              <span class="mono">/v1/messages</span> unchanged. Your AI server must support the
              Anthropic Messages API, otherwise requests return <span class="mono">404</span>.
            </div>

            {noChatModels ? (
              <div class="empty-state">
                No chat models are enabled for your account. Ask your admin to enable a chat model
                to use Claude Code.
              </div>
            ) : (
              <>
                <div class="connect-picker-row">
                  <label class="connect-field-label" for="connect-claude-model">
                    Model
                  </label>
                  <select
                    id="connect-claude-model"
                    class="select sm connect-select"
                    value={selectedChatModel}
                    onChange={(e) => updateChatModel((e.currentTarget as HTMLSelectElement).value)}
                  >
                    {chatModels.map((m) => (
                      <option key={m.id} value={m.id}>
                        {formatModelOption(m)}
                      </option>
                    ))}
                  </select>
                </div>

                <CodeBlockCard
                  title={
                    claudeMode === 'shell' ? 'Run in your terminal' : '~/.claude/settings.json'
                  }
                  hint={
                    claudeMode === 'shell'
                      ? '(does not change global settings)'
                      : '(merge inside existing file)'
                  }
                  code={claudeOutput}
                  actionsDisabled={actionsDisabled}
                  disabledTitle={disabledTitle}
                  onNotify={onNotify}
                />

                <ul class="connect-bullets">
                  <li>
                    <span class="mono">ANTHROPIC_BASE_URL</span> intentionally omits{' '}
                    <span class="mono">/v1</span>.
                  </li>
                  <li>
                    All Haiku, Sonnet, Opus, and subagent model vars are pinned so background tasks
                    do not request unavailable Claude model IDs.
                  </li>
                  <li>
                    Claude Code counts tokens with{' '}
                    <span class="mono">/v1/messages/count_tokens</span>. When your AI server does
                    not support it, Claude Code estimates the number.
                  </li>
                  <li>
                    If an upstream rejects experimental beta headers, also set{' '}
                    <span class="mono">CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1</span>.
                  </li>
                </ul>
              </>
            )}
          </div>
        </section>
      )}

      {client === 'codex' && (
        <section class="panel" role="tabpanel" aria-label="Codex CLI setup">
          <div class="panel-head">
            <h2 class="panel-title">Codex CLI</h2>
          </div>
          <div class="connect-body">
            <div class="connect-note" role="note">
              <strong>Prerequisite:</strong> <span class="mono">kapi</span> forwards{' '}
              <span class="mono">/v1/responses</span> unchanged. Your AI server must support the
              OpenAI Responses API.
            </div>

            {noChatModels || !codexOutput ? (
              <div class="empty-state">
                No chat models are enabled for your account. Ask your admin to enable a chat model
                to use Codex CLI.
              </div>
            ) : (
              <>
                <div class="connect-picker-row">
                  <label class="connect-field-label" for="connect-codex-model">
                    Model
                  </label>
                  <select
                    id="connect-codex-model"
                    class="select sm connect-select"
                    value={selectedChatModel}
                    onChange={(e) => updateChatModel((e.currentTarget as HTMLSelectElement).value)}
                  >
                    {chatModels.map((m) => (
                      <option key={m.id} value={m.id}>
                        {formatModelOption(m)}
                      </option>
                    ))}
                  </select>
                </div>

                <CodeBlockCard
                  title="1. Top of ~/.codex/config.toml"
                  hint="(must appear before any [section] header)"
                  code={codexOutput.topOfFile}
                  actionsDisabled={actionsDisabled}
                  disabledTitle={disabledTitle}
                  onNotify={onNotify}
                />

                <CodeBlockCard
                  title="2. Anywhere in ~/.codex/config.toml"
                  hint="(safe to append at the bottom)"
                  code={codexOutput.providerTable}
                  actionsDisabled={actionsDisabled}
                  disabledTitle={disabledTitle}
                  onNotify={onNotify}
                />

                {codexOutput.envHint && (
                  <CodeBlockCard
                    title="3. Export your API key"
                    hint="(in your shell before running codex)"
                    code={codexOutput.envHint}
                    actionsDisabled={actionsDisabled}
                    disabledTitle={disabledTitle}
                    onNotify={onNotify}
                  />
                )}

                <p class="connect-sub">
                  Do not paste the first block after an existing <span class="mono">[table]</span>{' '}
                  header, or TOML will nest those keys inside that table.
                  {!codexOutput.envHint && (
                    <>
                      {' '}
                      No <span class="mono">env_key</span> is needed on the trusted listener.
                    </>
                  )}
                </p>
              </>
            )}
          </div>
        </section>
      )}

      {client === 'curl' && (
        <section class="panel" role="tabpanel" aria-label="Quick test commands">
          <div class="panel-head">
            <h2 class="panel-title">Quick test (curl)</h2>
          </div>
          <div class="connect-body">
            <CodeBlockCard
              title="1. Check identity and availability"
              hint="(confirm the user field matches your account)"
              code={quickTest.statusCmd}
              actionsDisabled={actionsDisabled}
              disabledTitle={disabledTitle}
              onNotify={onNotify}
            />

            <CodeBlockCard
              title="2. List your enabled models"
              code={quickTest.modelsCmd}
              actionsDisabled={actionsDisabled}
              disabledTitle={disabledTitle}
              onNotify={onNotify}
            />

            {quickTest.chatCmd && (
              <>
                <div class="connect-picker-row">
                  <label class="connect-field-label" for="connect-curl-model">
                    Chat model
                  </label>
                  <select
                    id="connect-curl-model"
                    class="select sm connect-select"
                    value={selectedChatModel}
                    onChange={(e) => updateChatModel((e.currentTarget as HTMLSelectElement).value)}
                  >
                    {chatModels.map((m) => (
                      <option key={m.id} value={m.id}>
                        {formatModelOption(m)}
                      </option>
                    ))}
                  </select>
                </div>
                <CodeBlockCard
                  title="3. Send a test chat message"
                  code={quickTest.chatCmd}
                  actionsDisabled={actionsDisabled}
                  disabledTitle={disabledTitle}
                  onNotify={onNotify}
                />
              </>
            )}

            {nonChatRows.length > 0 && (
              <div class="connect-block">
                <div class="connect-block-head">
                  <span class="connect-block-title">Other enabled model endpoints</span>
                </div>
                <div class="table-wrap">
                  <table class="data">
                    <thead>
                      <tr>
                        <th>Kind</th>
                        <th>Endpoint</th>
                        <th>Your models</th>
                      </tr>
                    </thead>
                    <tbody>
                      {nonChatRows.map((row) => (
                        <tr key={row.kind}>
                          <td>
                            <KindPill kind={row.kind} />
                          </td>
                          <td class="mono muted">{row.endpoints}</td>
                          <td class="mono">{row.models.join(', ')}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              </div>
            )}
          </div>
        </section>
      )}

      <section class="panel">
        <div class="panel-head">
          <h2 class="panel-title">Good to know</h2>
        </div>
        <div class="connect-body">
          <ul class="connect-bullets">
            <li>
              <span class="mono">kapi</span> does not store your prompts, responses, or API keys.
            </li>
            <li>
              When the server is busy, your requests wait in the queue. They fail with a{' '}
              <span class="mono">503</span> when they wait too long, or during maintenance.{' '}
              <span class="mono">/v1/models</span> and the Overview tab stay available.
            </li>
            <li>
              Hardware concurrency is shared, so avoid launching large bursts of parallel requests.
            </li>
          </ul>
        </div>
      </section>
    </div>
  )
}
