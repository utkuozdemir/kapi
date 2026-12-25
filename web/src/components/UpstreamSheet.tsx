import { useEffect, useMemo, useRef, useState } from 'preact/hooks'

import {
  createUpstream,
  testUpstream,
  updateUpstream,
  type ConfigSummary,
  type ConfigUpstream,
  type UpstreamTestResult,
  type UpstreamUpdate,
} from '../api'
import { upstreamTypeLabel } from '../format'
import { matchesAny } from '../modelPatterns'
import {
  PROVIDERS,
  freeID,
  isProvider,
  isValidID,
  OWN_UPSTREAMS,
  sameAddress,
  sameHost,
  upstreamKind,
  withScheme,
  type UpstreamKind,
  type UpstreamType,
} from '../upstreams'
import { useAction } from '../state'
import { Choices, Field, Switch } from './Field'
import { ModelPicker } from './ModelPicker'
import { Sheet } from './Sheet'

interface UpstreamTilesProps {
  onPick: (type: UpstreamType) => void
}

export function UpstreamTiles({ onPick }: UpstreamTilesProps) {
  const group = (title: string, note: string, kinds: UpstreamKind[]) => (
    <div class="tile-group">
      <h3 class="tile-title">
        {title} <span>{note}</span>
      </h3>
      <div class="tiles">
        {kinds.map((k) => (
          <button key={k.type} type="button" class="tile" onClick={() => onPick(k.type)}>
            <span class="tile-label">{k.label}</span>
            <span class="tile-hint">{k.hint}</span>
          </button>
        ))}
      </div>
    </div>
  )
  return (
    <>
      {group('Your AI servers', 'run on machines that you control', OWN_UPSTREAMS)}
      {group('Providers', 'billed to your account there', PROVIDERS)}
    </>
  )
}

interface UpstreamSheetProps {
  initialType: UpstreamType
  upstream?: ConfigUpstream // the one to edit, a new one without it
  config: ConfigSummary
  onBack?: () => void
  onSaved: (id: string, name: string) => Promise<void>
  onClose: () => void
}

// Nobody wants to look through more models than this, for example the ones of OpenRouter.
const MANY_MODELS = 50

interface TestedConnection {
  key: string
  result: UpstreamTestResult
}

export function UpstreamSheet({ initialType, upstream, config, onBack, onSaved, onClose }: UpstreamSheetProps) {
  const [type, setType] = useState(initialType)
  const kind = upstreamKind(type)
  const provider = isProvider(type)
  const label = upstreamTypeLabel(type)

  const [address, setAddress] = useState(provider ? '' : upstream?.url ?? '') // a provider has a fixed one
  const [apiKey, setAPIKey] = useState('')
  const [dropKey, setDropKey] = useState(false)
  const [name, setName] = useState(upstream?.name ?? (type === 'generic' ? '' : label))
  const [customID, setCustomID] = useState<string | null>(null)
  const [some, setSome] = useState((upstream?.models.length ?? 0) > 0)
  const [patterns, setPatterns] = useState(upstream?.models ?? [])
  const [access, setAccess] = useState<'allow' | 'deny'>(upstream?.default_member_access ?? 'deny')
  // An upstream which is alone in a pool has its own one, also when the pool has the ID of a removed upstream.
  const isShared = config.upstreams.some((u) => u.id !== upstream?.id && u.pool === upstream?.pool)
  const [pool, setPool] = useState(upstream && isShared && upstream.pool !== upstream.id ? upstream.pool : '')
  const [initialPool] = useState(pool)
  const [shortNames, setShortNames] = useState(upstream?.short_names ?? config.upstreams.length === 0)
  const [tested, setTested] = useState<TestedConnection | null>(null)
  const [testing, setTesting] = useState(false)
  const [skipped, setSkipped] = useState(false)
  const [revealed, setRevealed] = useState(Boolean(upstream))
  const testRef = useRef<AbortController | null>(null)
  const { busy, error, run } = useAction()

  const url = withScheme(address)
  const moved = Boolean(upstream && !sameAddress(upstream.url, url || upstream.url))
  const keepsKey = Boolean(upstream?.has_api_key && !dropKey && !moved)
  const connection = JSON.stringify([type, url, apiKey, keepsKey])
  const current = tested?.key === connection ? tested.result : null
  const connected = Boolean(current && !current.problem)
  const models = tested?.result.models ?? []
  const connecting = !upstream && !connected && !skipped
  const missing = !provider && !url ? 'address' : provider && !apiKey && !keepsKey ? 'key' : null

  const test = async () => {
    testRef.current?.abort()
    const controller = new AbortController()
    testRef.current = controller
    setTesting(true)
    try {
      const result = await testUpstream(
        {
          type,
          ...(url ? { url } : {}),
          ...(apiKey ? { api_key: apiKey.trim() } : {}),
          ...(keepsKey && !apiKey ? { upstream: upstream!.id } : {}),
        },
        controller.signal,
      )
      setTested({ key: connection, result })
      if (!upstream && !revealed && !result.problem) {
        setRevealed(true)
        setSome(result.models.length > MANY_MODELS)
        setPool(provider ? '' : (config.upstreams.find((u) => !isProvider(u.type) && sameHost(u.url, url))?.pool ?? ''))
      }
    } catch (err: unknown) {
      if (!controller.signal.aborted) {
        const problem = err instanceof Error ? err.message : String(err)
        setTested({ key: connection, result: { problem, models: [] } })
      }
    } finally {
      if (testRef.current === controller) {
        setTesting(false)
      }
    }
  }

  // The models of a saved upstream are needed for the choice below.
  useEffect(() => {
    if (upstream) {
      void test()
    }
    return () => testRef.current?.abort()
  }, [])

  const takenIDs = useMemo(
    () => [...config.upstreams, ...config.pools.filter((p) => !p.managed)].map((o) => o.id),
    [config],
  )
  const id = upstream?.id ?? customID ?? freeID(name, type, takenIDs)
  const idProblem =
    customID === null
      ? null
      : !isValidID(customID)
        ? 'Use small letters, digits and single underscores.'
        : takenIDs.includes(customID)
          ? 'This name is already in use.'
          : null

  const otherPools = config.pools
    .filter((p) => p.id !== upstream?.id)
    .map((p) => ({
      id: p.id,
      names: config.upstreams.filter((u) => u.pool === p.id && u.id !== upstream?.id && !isProvider(u.type)).map((u) => u.name),
    }))
    .filter((p) => p.names.length > 0)
  const leader = upstream && config.upstreams.some((u) => u.id !== upstream.id && u.pool === upstream.id)
  const hasPoolChoice = !leader && ((!provider && otherPools.length > 0) || initialPool !== '')

  const save = () =>
    run(async () => {
      const chosen = some ? patterns : []
      const trimmedKey = apiKey.trim()
      if (upstream) {
        const body: UpstreamUpdate = {
          name: name.trim(),
          ...(type !== upstream.type ? { type } : {}),
          ...(url && url !== upstream.url ? { url } : {}),
          ...(trimmedKey ? { api_key: trimmedKey } : dropKey ? { api_key: '' } : {}),
          ...(pool !== initialPool ? { pool: pool || upstream.id } : {}),
          models: chosen,
          default_member_access: access,
          ...(config.default_upstreams_managed ? { short_names: shortNames } : {}),
        }
        await updateUpstream(upstream.id, body)
        await onSaved(upstream.id, name.trim())
        return
      }
      const created = await createUpstream({
        name: name.trim(),
        type,
        default_member_access: access,
        ...(customID !== null ? { id: customID } : {}),
        ...(url ? { url } : {}),
        ...(trimmedKey ? { api_key: trimmedKey } : {}),
        ...(pool ? { pool } : {}),
        ...(chosen.length > 0 ? { models: chosen } : {}),
        ...(config.default_upstreams_managed && shortNames ? { short_names: true } : {}),
      })
      await onSaved(created.id, name.trim())
    })

  // The upstreams which get a short name first. A new one comes last.
  const shortNameOrder = config.default_upstreams ?? []
  const position = upstream ? shortNameOrder.indexOf(upstream.id) : -1
  const earlier = (position >= 0 ? shortNameOrder.slice(0, position) : shortNameOrder)
    .map((other) => config.upstreams.find((u) => u.id === other)?.name ?? other)

  const detected = current?.detected_type
  const wrongType = detected && detected !== type && detected !== 'generic' && !provider ? detected : null
  const example = models.find((m) => !some || patterns.length === 0 || matchesAny(patterns, m)) ?? 'model'

  return (
    <Sheet
      title={upstream ? `Edit ${upstream.name}` : `Connect ${type === 'generic' ? 'an upstream' : label}`}
      subtitle={
        !upstream && onBack ? (
          <button type="button" class="link-btn" onClick={onBack}>
            Choose something else
          </button>
        ) : undefined
      }
      error={error}
      busy={busy || (connecting && testing)}
      submitLabel={connecting ? (testing ? 'Connecting...' : 'Connect') : upstream ? 'Save' : 'Add upstream'}
      submitDisabled={
        connecting ? missing !== null : !name.trim() || Boolean(idProblem) || (some && patterns.length === 0) || missing === 'address' || (missing === 'key' && dropKey)
      }
      aside={
        connecting && current?.problem ? (
          <button type="button" class="link-btn" onClick={() => { setSkipped(true); setRevealed(true) }}>
            Continue anyway
          </button>
        ) : undefined
      }
      onSubmit={() => void (connecting ? test() : save())}
      onClose={onClose}
    >
      <div class="sheet-section">
        {!provider && (
          <Field label="Address" htmlFor="upstream-address">
            <input
              id="upstream-address"
              type="text"
              inputMode="url"
              data-1p-ignore
              class="input"
              spellcheck={false}
              placeholder={kind?.address}
              data-autofocus={upstream ? undefined : ''}
              value={address}
              onInput={(e) => setAddress((e.currentTarget as HTMLInputElement).value)}
            />
          </Field>
        )}
        {keepsKey ? (
          <Field label="API key">
            <div class="saved-key">
              <span class="pill ok">Saved</span>
              <button type="button" class="link-btn" onClick={() => setDropKey(true)}>
                {provider ? 'Replace' : 'Replace or remove'}
              </button>
            </div>
          </Field>
        ) : (
          <Field
            label={provider ? 'API key' : 'API key (if it needs one)'}
            htmlFor="upstream-key"
            hint={
              moved && upstream?.has_api_key ? (
                'The saved key belongs to the old address, so kapi does not send it to the new one.'
              ) : dropKey ? (
                <button type="button" class="link-btn" onClick={() => { setDropKey(false); setAPIKey('') }}>
                  Keep the saved key
                </button>
              ) : kind?.keyPage ? (
                <>
                  Create one on the{' '}
                  <a href={kind.keyPage} target="_blank" rel="noopener noreferrer">
                    {label} website
                  </a>
                  . kapi never shows it again after you save it.
                </>
              ) : undefined
            }
          >
            <input
              id="upstream-key"
              type="password"
              class="input"
              autoComplete="new-password"
              data-1p-ignore
              data-autofocus={provider && !upstream ? '' : undefined}
              value={apiKey}
              onInput={(e) => setAPIKey((e.currentTarget as HTMLInputElement).value)}
            />
          </Field>
        )}
        <div class="connection-state" aria-live="polite">
          {testing ? (
            <span class="muted">
              <span class="spinner" aria-hidden="true" /> Connecting to {provider ? label : 'the upstream'}...
            </span>
          ) : current?.problem ? (
            <span class="fail">{current.problem}</span>
          ) : connected ? (
            <span class="ok num">
              Connected. {models.length} {models.length === 1 ? 'model' : 'models'} found.
            </span>
          ) : revealed && !missing ? (
            <button type="button" class="link-btn" onClick={() => void test()}>
              Test the connection
            </button>
          ) : null}
          {wrongType && (
            <span class="muted">
              This looks like {upstreamTypeLabel(wrongType)}.{' '}
              <button
                type="button"
                class="link-btn"
                onClick={() => {
                  if (name === label) {
                    setName(upstreamTypeLabel(wrongType))
                  }
                  setTested({ key: JSON.stringify([wrongType, url, apiKey, keepsKey]), result: current! })
                  setType(wrongType)
                }}
              >
                Use {upstreamTypeLabel(wrongType)}
              </button>
            </span>
          )}
        </div>
      </div>

      {revealed && (
        <>
          <div class="sheet-section">
            <Field label="Who can use its models?">
              <Choices
                name="upstream-access"
                label="Who can use its models?"
                value={access}
                onChange={setAccess}
                options={[
                  { value: 'deny', label: 'Only admins', hint: 'Open single models to members on the Models page.' },
                  {
                    value: 'allow',
                    label: 'Members',
                    hint: provider ? `Their requests are billed to your ${label} account.` : 'You can close single models on the Models page.',
                  },
                ]}
              />
            </Field>
            <Field label="Which models?">
              <Choices
                name="upstream-models"
                label="Which models?"
                value={some ? 'some' : 'all'}
                onChange={(v) => setSome(v === 'some')}
                options={[
                  { value: 'all', label: models.length > 0 ? `All ${models.length}` : 'All', hint: 'Also models which it gets later.' },
                  { value: 'some', label: 'Only some', hint: 'The others do not appear in kapi.' },
                ]}
              />
              {some && <ModelPicker models={models} patterns={patterns} onChange={setPatterns} />}
            </Field>
          </div>

          <div class="sheet-section">
            <Field
              label="Name"
              htmlFor="upstream-name"
              hint={
                customID === null ? (
                  <>
                    Its models are called <span class="mono">{id}/{example}</span>.{' '}
                    {!upstream && (
                      <button type="button" class="link-btn" onClick={() => setCustomID(id)}>
                        Change
                      </button>
                    )}
                  </>
                ) : undefined
              }
            >
              <input
                id="upstream-name"
                type="text"
                data-1p-ignore
                class="input"
                maxLength={64}
                placeholder="Mac Studio"
                value={name}
                onInput={(e) => setName((e.currentTarget as HTMLInputElement).value)}
              />
            </Field>
            {customID !== null && (
              <Field
                label="First part of the model names"
                htmlFor="upstream-id"
                hint={idProblem ? <span class="fail">{idProblem}</span> : 'Clients use it in their settings, so it cannot be changed later.'}
              >
                <input
                  id="upstream-id"
                  type="text"
                  class="input mono"
                  maxLength={64}
                  spellcheck={false}
                  value={customID}
                  onInput={(e) => setCustomID((e.currentTarget as HTMLInputElement).value)}
                />
              </Field>
            )}
            {config.default_upstreams_managed && (
              <div class="field">
                <Switch label="Allow short model names" checked={shortNames} onChange={setShortNames} />
                <div class="field-hint">
                  Clients can then also use <span class="mono">{example}</span>
                  {earlier.length > 0 ? `, if ${earlier.join(' or ')} has no model with this name.` : '.'}
                </div>
              </div>
            )}
            {hasPoolChoice && (
              <Field
                label="Pool"
                htmlFor="upstream-pool"
                hint="Upstreams on the same machine belong in one pool, because they share its memory and one queue."
              >
                <select
                  id="upstream-pool"
                  class="select"
                  value={pool}
                  onChange={(e) => setPool((e.currentTarget as HTMLSelectElement).value)}
                >
                  <option value="">Its own pool</option>
                  {otherPools.map((m) => (
                    <option key={m.id} value={m.id}>
                      The pool of {m.names.join(' and ')}
                    </option>
                  ))}
                </select>
              </Field>
            )}
          </div>
        </>
      )}
    </Sheet>
  )
}
