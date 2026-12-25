import { useEffect, useMemo, useState } from 'preact/hooks'

import { getUsage, type ClientUsage } from '../api'
import { appURL } from '../base'
import { formatAge, formatTokens } from '../format'
import { createMyAPIKey, getMyUsage, revokeMyAPIKey, type MemberStatus } from '../portalApi'
import { copyTextToClipboard } from '../portalBaseUrl'

interface APIKeysPanelProps {
  status: MemberStatus
  previewMode?: boolean
  onRefresh?: () => Promise<void>
  onNotify: (kind: 'ok' | 'info' | 'err', message: string) => void
  onNavigate?: (to: string) => void
}

const STALE_KEY_MS = 30 * 24 * 3600 * 1000

export function APIKeysPanel({
  status,
  previewMode,
  onRefresh,
  onNotify,
  onNavigate,
}: APIKeysPanelProps) {
  const [name, setName] = useState('')
  const [busy, setBusy] = useState(false)
  const [revokingId, setRevokingId] = useState<string | null>(null)
  const [created, setCreated] = useState<{ id: string; name: string; secret: string } | null>(null)
  const [copiedSecret, setCopiedSecret] = useState(false)
  const [clientStats, setClientStats] = useState<ClientUsage[]>([])
  const [oldestAt, setOldestAt] = useState<string | undefined>(undefined)

  const runtimeKeys = status.me.clients.filter((c) => Boolean(c.key))
  const hasRuntimeKeys = runtimeKeys.length > 0

  useEffect(() => {
    if (!hasRuntimeKeys) {
      return
    }
    let active = true
    const ctrl = new AbortController()
    const promise = previewMode
      ? getUsage({ range: '30d', group_by: 'client', user: status.me.id }, ctrl.signal)
      : getMyUsage({ range: '30d', group_by: 'client' }, ctrl.signal)
    promise
      .then((rep) => {
        if (active) {
          setClientStats(rep.clients ?? [])
          setOldestAt(rep.oldest_at)
        }
      })
      .catch(() => {})
    return () => {
      active = false
      ctrl.abort()
    }
  }, [previewMode, status.me.id, hasRuntimeKeys])

  const statsByClient = useMemo(() => {
    const map = new Map<string, ClientUsage>()
    for (const c of clientStats) {
      map.set(c.client, c)
    }
    return map
  }, [clientStats])

  const nowMs = Date.now()
  const oldestMs = oldestAt ? Date.parse(oldestAt) : 0

  const maxKeys = status.max_api_keys
  const canCreate = !previewMode && maxKeys > 0 && runtimeKeys.length < maxKeys && !created
  const proxyURL = status.proxy_url?.trim().replace(/\/+$/, '') || ''

  if (maxKeys === 0 && runtimeKeys.length === 0) {
    return null
  }

  const handleCreate = async (e: Event) => {
    e.preventDefault()
    const trimmed = name.trim()
    if (!trimmed || !canCreate) {
      return
    }
    setBusy(true)
    try {
      const resp = await createMyAPIKey(trimmed)
      setCreated({
        id: resp.client.id,
        name: resp.client.key?.name || trimmed,
        secret: resp.secret,
      })
      setCopiedSecret(false)
      setName('')
      onNotify('ok', `Created API key "${resp.client.key?.name || trimmed}"`)
      if (onRefresh) {
        await onRefresh()
      }
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  const handleRevoke = async (id: string, label: string) => {
    if (previewMode) {
      return
    }
    setRevokingId(id)
    try {
      await revokeMyAPIKey(id)
      if (created?.id === id) {
        setCreated(null)
      }
      onNotify('ok', `Revoked API key "${label}"`)
      if (onRefresh) {
        await onRefresh()
      }
    } catch (err: unknown) {
      onNotify('err', err instanceof Error ? err.message : String(err))
    } finally {
      setRevokingId(null)
    }
  }

  const handleCopySecret = async () => {
    if (!created) {
      return
    }
    const ok = await copyTextToClipboard(created.secret)
    if (ok) {
      setCopiedSecret(true)
      onNotify('ok', 'Copied API key to clipboard')
      window.setTimeout(() => setCopiedSecret(false), 1800)
    } else {
      onNotify('err', 'Clipboard copy failed')
    }
  }

  return (
    <section class="panel">
      <div class="panel-head">
        <h2 class="panel-title">API Keys</h2>
        <span class="muted num">
          {previewMode
            ? `${runtimeKeys.length} active`
            : maxKeys > 0
              ? `${runtimeKeys.length} / ${maxKeys} keys`
              : `${runtimeKeys.length} active (new keys disabled)`}
        </span>
      </div>
      <div class="connect-body api-keys-body">
        <p class="connect-sub">
          Personal API keys work only on the API-key inference endpoint
          {proxyURL ? (
            <>
              {' '}
              (<span class="mono">{proxyURL}</span>)
            </>
          ) : (
            ' (ask your admin for the URL)'
          )}
          , not on this portal address. Keys stay valid until you or an admin revokes them.
        </p>

        {created && (
          <div class="api-key-reveal" role="status">
            <div class="api-key-reveal-head">
              <strong>Save your new key "{created.name}" now. It is shown only once.</strong>
              <button
                type="button"
                class="btn sm"
                onClick={() => setCreated(null)}
              >
                Dismiss
              </button>
            </div>
            <div class="api-key-reveal-row">
              <code class="mono api-key-secret">{created.secret}</code>
              <button type="button" class="btn sm primary" onClick={() => void handleCopySecret()}>
                {copiedSecret ? 'Copied' : 'Copy key'}
              </button>
            </div>
            <div class="muted api-key-reveal-note">
              {proxyURL ? (
                <>
                  Use with base URL <span class="mono">{proxyURL}</span>.
                </>
              ) : (
                'Ask your admin for the API-key proxy URL to use this key.'
              )}
            </div>
          </div>
        )}

        {!previewMode && maxKeys > 0 && (
          <form class="api-key-create-form" onSubmit={(e) => void handleCreate(e)}>
            <input
              type="text"
              class="input api-key-name-input"
              placeholder="Key label (e.g. laptop, neovim)"
              maxLength={64}
              value={name}
              disabled={busy || !canCreate}
              onInput={(e) => setName((e.currentTarget).value)}
              aria-label="API key label"
            />
            <button
              type="submit"
              class="btn primary"
              disabled={busy || !canCreate || !name.trim()}
            >
              {busy ? 'Creating...' : 'Create key'}
            </button>
          </form>
        )}

        {runtimeKeys.length > 0 && (
          <div class="table-wrap">
            <table class="data">
              <thead>
                <tr>
                  <th>Name</th>
                  <th>Key prefix</th>
                  <th>Last used</th>
                  <th class="right">30d Activity</th>
                  <th>Created</th>
                  {!previewMode && <th class="right"></th>}
                </tr>
              </thead>
              <tbody>
                {runtimeKeys.map((c) => {
                  const meta = c.key
                  if (!meta) {
                    return null
                  }
                  const createdMs = meta.created_at ? Date.parse(meta.created_at) : 0
                  const createdLabel = meta.created_at
                    ? new Date(meta.created_at).toLocaleDateString()
                    : '-'
                  const usage = statsByClient.get(c.id)
                  const lastUsed = usage?.last_used_at
                  const lastUsedMs = lastUsed ? Date.parse(lastUsed) : 0
                  const hasFull30dHistory = oldestMs > 0 && nowMs - oldestMs >= STALE_KEY_MS
                  const isStale =
                    (lastUsedMs > 0 && nowMs - lastUsedMs > STALE_KEY_MS) ||
                    (!lastUsedMs && hasFull30dHistory && createdMs > 0 && nowMs - createdMs > STALE_KEY_MS)
                  return (
                    <tr key={c.id}>
                      <td>
                        <div class="cell-main">
                          {meta.name}
                          {isStale && (
                            <span
                              class="pill warn"
                              style={{ marginLeft: '6px' }}
                              title="Unused for over 30 days. Consider revoking if no longer needed."
                            >
                              Unused 30d+
                            </span>
                          )}
                        </div>
                        <div class="muted mono cell-sub">{c.id}</div>
                      </td>
                      <td class="mono">{meta.prefix}...</td>
                      <td class="muted num">
                        {lastUsed ? formatAge(lastUsed, nowMs) : 'No retained activity'}
                      </td>
                      <td class="right mono num">
                        {usage && usage.requests > 0 ? (
                          onNavigate ? (
                            <a
                              href={appURL(`/activity?client=${encodeURIComponent(c.id)}`)}
                              onClick={(e) => {
                                e.preventDefault()
                                onNavigate(`/activity?client=${encodeURIComponent(c.id)}`)
                              }}
                              title="Inspect this key's activity"
                            >
                              {usage.requests} req · {formatTokens(usage.total_tokens)}
                            </a>
                          ) : (
                            `${usage.requests} req · ${formatTokens(usage.total_tokens)}`
                          )
                        ) : (
                          <span class="muted">0 req</span>
                        )}
                      </td>
                      <td class="muted num">{createdLabel}</td>
                      {!previewMode && (
                        <td class="right">
                          <button
                            type="button"
                            class="btn sm danger"
                            disabled={revokingId === c.id}
                            onClick={() => void handleRevoke(c.id, meta.name)}
                          >
                            {revokingId === c.id ? 'Revoking...' : 'Revoke'}
                          </button>
                        </td>
                      )}
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </div>
    </section>
  )
}
