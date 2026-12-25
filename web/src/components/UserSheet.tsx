import { useState } from 'preact/hooks'

import { createUser, createClient, updateUser, type ConfigSummary, type ConfigUser, type ClientWithKey } from '../api'
import { appURL } from '../base'
import { freeID, isValidID } from '../upstreams'
import { useAction } from '../state'
import { Choices, Field, Switch } from './Field'
import { KeyReveal } from './KeyReveal'
import { Sheet } from './Sheet'

interface UserSheetProps {
  user?: ConfigUser // the user to edit, a new one without it
  config: ConfigSummary
  proxyURL: string
  membersHaveModels?: boolean // whether a member without own rules can use any model
  onSaved: () => Promise<void>
  onClose: (userId?: string) => void
}

export function UserSheet({
  user,
  config,
  proxyURL,
  membersHaveModels = true,
  onSaved,
  onClose,
}: UserSheetProps) {
  const [name, setName] = useState(user?.name ?? '')
  const [customID, setCustomID] = useState<string | null>(null)
  const [role, setRole] = useState<'member' | 'admin'>(
    user?.role ?? (config.users.length === 0 ? 'admin' : 'member'), // the first user is usually the admin themselves
  )
  const [identity, setIdentity] = useState(user?.identity ?? '')
  const [withKey, setWithKey] = useState(true)
  const [created, setCreated] = useState<{ id: string; key?: ClientWithKey } | null>(null)
  const { busy, error, run } = useAction()

  const taken = config.users.map((u) => u.id)
  const id = customID ?? freeID(name, 'user', taken)
  const idProblem =
    customID === null || created // the user exists already when only the key failed before
      ? null
      : !isValidID(customID)
        ? 'Use small letters, digits and single underscores.'
        : taken.includes(customID)
          ? 'Another user has this ID.'
          : null

  const save = () =>
    run(async () => {
      if (user) {
        await updateUser(user.id, {
          name: name.trim(),
          role,
          ...(identity.trim() !== (user.identity ?? '') ? { identity: identity.trim() } : {}),
        })
        await onSaved()
        onClose(user.id)
        return
      }
      let userId = created?.id
      if (!userId) {
        const result = await createUser({
          name: name.trim(),
          role,
          ...(customID !== null ? { id: customID } : {}),
          ...(identity.trim() ? { identity: identity.trim() } : {}),
        })
        userId = result.id
        setCreated({ id: userId })
        await onSaved()
      }
      if (!withKey) {
        onClose(userId)
        return
      }
      const key = await createClient(userId, 'default')
      setCreated({ id: userId, key })
      await onSaved()
    })

  if (created?.key) {
    return (
      <Sheet
        key="ready"
        title={`${name.trim()} is ready`}
        subtitle="Send these to them, or enter them in their client."
        ignoreEscape
        onClose={() => onClose(created.id)}
      >
        <KeyReveal secret={created.key.key} proxyURL={proxyURL} />
        {role === 'member' && !membersHaveModels && (
          <p class="sheet-note" style={{ marginTop: '16px' }}>
            They cannot use any model yet, because no model is open to members.{' '}
            <a href={appURL('/models')} target="_blank" rel="noopener">
              Open some on the Models page
            </a>
            .
          </p>
        )}
      </Sheet>
    )
  }

  return (
    <Sheet
      title={user ? `Edit ${user.name}` : 'Add a user'}
      submitLabel={user ? 'Save' : 'Add user'}
      submitDisabled={!name.trim() || Boolean(idProblem)}
      busy={busy}
      error={created && error ? `${name.trim()} was added, but without a client: ${error}` : error}
      onSubmit={() => void save()}
      onClose={() => onClose(user?.id ?? created?.id)}
    >
      <div class="sheet-section">
        <Field
          label="Name"
          htmlFor="user-name"
          hint={
            !user && customID === null && name.trim() ? (
              <>
                ID <span class="mono">{id}</span>, used in the metrics and in the API.{' '}
                <button type="button" class="link-btn" onClick={() => setCustomID(id)}>
                  Change
                </button>
              </>
            ) : undefined
          }
        >
          <input
            id="user-name"
            type="text"
            data-1p-ignore
            class="input"
            maxLength={64}
            placeholder="Alice"
            data-autofocus
            disabled={created !== null}
            value={name}
            onInput={(e) => setName((e.currentTarget as HTMLInputElement).value)}
          />
        </Field>
        {customID !== null && (
          <Field
            label="ID"
            htmlFor="user-id"
            hint={idProblem ? <span class="fail">{idProblem}</span> : 'It cannot be changed later.'}
          >
            <input
              id="user-id"
              type="text"
              class="input mono"
              maxLength={64}
              spellcheck={false}
              value={customID}
              onInput={(e) => setCustomID((e.currentTarget as HTMLInputElement).value)}
            />
          </Field>
        )}
        <Field label="Role">
          <Choices
            name="user-role"
            label="Role"
            value={role}
            disabled={created !== null}
            onChange={setRole}
            options={[
              { value: 'member', label: 'Member', hint: 'Uses the models which are open to them. Budgets apply.' },
              { value: 'admin', label: 'Admin', hint: 'Uses every model, without budgets.' },
            ]}
          />
        </Field>
      </div>
      {config.trusted_proxy_listen && (
        <div class="sheet-section">
          <Field
            label="Identity (optional)"
            htmlFor="user-identity"
            hint={
              <>
                What your sign-in proxy sends in <span class="mono">{config.trusted_header}</span> for them, often an
                email address. They can then open their own page without a key.
              </>
            }
          >
            <input
              id="user-identity"
              type="text"
              class="input"
              spellcheck={false}
              value={identity}
              onInput={(e) => setIdentity((e.currentTarget as HTMLInputElement).value)}
            />
          </Field>
        </div>
      )}
      {!user && (
        <div class="sheet-section">
          <div class="field">
            <Switch label="Add a client with an API key" checked={withKey} onChange={setWithKey} />
            <div class="field-hint">You see the key in the next step. More clients can be added at any time.</div>
          </div>
        </div>
      )}
    </Sheet>
  )
}

interface ClientSheetProps {
  userId: string
  userName: string
  proxyURL: string
  onSaved: () => Promise<void>
  onClose: () => void
}

export function ClientSheet({ userId, userName, proxyURL, onSaved, onClose }: ClientSheetProps) {
  const [name, setName] = useState('')
  const [key, setKey] = useState<ClientWithKey | null>(null)
  const { busy, error, run } = useAction()

  if (key) {
    return (
      <Sheet key="ready" title={`Client "${key.name}" of ${userName}`} ignoreEscape onClose={onClose}>
        <KeyReveal secret={key.key} proxyURL={proxyURL} />
      </Sheet>
    )
  }
  return (
    <Sheet
      title={`Add a client for ${userName}`}
      submitLabel="Add client"
      submitDisabled={!name.trim()}
      busy={busy}
      error={error}
      onSubmit={() =>
        void run(async () => {
          setKey(await createClient(userId, name.trim()))
          await onSaved()
        })
      }
      onClose={onClose}
    >
      <Field label="Name" htmlFor="client-name" hint="The app or the device, so that you recognize it later.">
        <input
          id="client-name"
          type="text"
          class="input"
          maxLength={64}
          placeholder="Laptop"
          data-autofocus
          value={name}
          onInput={(e) => setName((e.currentTarget as HTMLInputElement).value)}
        />
      </Field>
    </Sheet>
  )
}
