import { useState } from 'preact/hooks'

import { deleteBudget, setBudget, type ConfigBudget, type ConfigSummary } from '../api'
import { apiDuration, durationWords, parseDuration, windowID } from '../durations'
import { useAction } from '../state'
import { freeID } from '../upstreams'
import { Switch } from './Field'
import { InfoTip } from './InfoTip'
import { OwnerChip } from './OwnerChip'
import { Confirm, Sheet } from './Sheet'

interface BudgetsPanelProps {
  config: ConfigSummary
  open: string | null // 'new' or the ID of the budget which is edited
  onOpen: (budget: string | null) => void
  onRefresh: () => Promise<void>
  onNotify: (kind: 'ok' | 'info' | 'err', message: string) => void
}

const HOUR = 3600
const WINDOWS = [5 * HOUR, 24 * HOUR, 7 * 24 * HOUR, 30 * 24 * HOUR]

export function BudgetsPanel({ config, open, onOpen, onRefresh, onNotify }: BudgetsPanelProps) {
  const [removing, setRemoving] = useState<string | null>(null)
  const removal = useAction()
  const budgets = Object.entries(config.policy.budgets ?? {})
    .map(([id, b]) => ({ id, ...b, windowSeconds: parseDuration(b.window), amountSeconds: parseDuration(b.max_active_time) }))
    .sort((a, b) => a.windowSeconds - b.windowSeconds)
  const editing = budgets.find((b) => b.id === open)

  const remove = (id: string) =>
    removal.run(async () => {
      await deleteBudget(id)
      setRemoving(null)
      onNotify('ok', 'Removed the budget')
      await onRefresh()
    })

  return (
    <section id="budgets" class="panel">
      <div class="panel-head">
        <h2 class="panel-title">
          Budgets
          <InfoTip
            label="About budgets"
            text="A budget is how long requests of one user can run within a time window. It counts time, not tokens. The windows are rolling, so usage frees up continuously. A budget applies to every member separately, and single users can be exempt."
          />
        </h2>
        <button type="button" class="btn sm" onClick={() => onOpen('new')}>
          Add budget
        </button>
      </div>
      {budgets.length === 0 ? (
        <div class="empty-state">No budgets. Everyone can use the models as much as they like.</div>
      ) : (
        <ul class="setting-list">
          {budgets.map((b) => (
            <li key={b.id} class="setting-row">
              <div>
                <div class="cell-main num">
                  {durationWords(b.amountSeconds)} in any {durationWords(b.windowSeconds)}
                </div>
                <div class="cell-sub">{b.enforce ? 'Stops members who have used it up' : 'Only counted, stops nobody'}</div>
              </div>
              <div class="row-actions">
                {b.managed ? (
                  <>
                    <button type="button" class="btn sm" onClick={() => onOpen(b.id)}>
                      Edit
                    </button>
                    <button type="button" class="btn sm danger" onClick={() => setRemoving(b.id)}>
                      Remove
                    </button>
                  </>
                ) : (
                  <OwnerChip what="budget" />
                )}
              </div>
            </li>
          ))}
        </ul>
      )}
      {(open === 'new' || editing?.managed) && (
        <BudgetSheet
          key={open}
          id={editing?.id}
          budget={editing}
          taken={budgets}
          isUsageSaved={Boolean(config.storage.path) && config.storage.path !== ':memory:'}
          onSaved={async () => {
            await onRefresh()
            onNotify('ok', 'Saved the budget')
            onOpen(null)
          }}
          onClose={() => onOpen(null)}
        />
      )}
      {removing && (
        <Confirm
          title="Remove this budget?"
          action="Remove"
          busy={removal.busy}
          error={removal.error}
          onConfirm={() => void remove(removing)}
          onClose={() => setRemoving(null)}
        >
          Members who are stopped by it can use the models again at once.
        </Confirm>
      )}
    </section>
  )
}

interface BudgetSheetProps {
  id?: string
  budget?: ConfigBudget
  taken: { id: string; windowSeconds: number }[]
  isUsageSaved: boolean
  onSaved: () => Promise<void>
  onClose: () => void
}

function BudgetSheet({ id, budget, taken, isUsageSaved, onSaved, onClose }: BudgetSheetProps) {
  const free = WINDOWS.filter((w) => !taken.some((b) => b.windowSeconds === w))
  const [window, setWindow] = useState(budget ? parseDuration(budget.window) : (free[0] ?? 0))
  const [customHours, setCustomHours] = useState('12')
  const savedAmount = budget ? parseDuration(budget.max_active_time) : 2 * HOUR
  const [unit, setUnit] = useState(savedAmount % HOUR === 0 ? HOUR : 60)
  const [amountText, setAmountText] = useState(String(savedAmount / unit))
  const [enforce, setEnforce] = useState(budget?.enforce ?? true)
  const { busy, error, run } = useAction()

  const windowSeconds = window || Math.round(Number(customHours) * HOUR)
  const amount = Math.round(Number(amountText) * unit)
  const problem =
    !budget && taken.some((b) => b.windowSeconds === windowSeconds)
      ? 'There is already a budget for this window.'
      : !(amount > 0 && windowSeconds > 0)
        ? 'Enter a time above zero.'
        : windowSeconds % 60 !== 0
          ? 'The window must be a whole number of minutes.'
          : null

  return (
    <Sheet
      title={budget ? 'Edit the budget' : 'Add a budget'}
      submitLabel={budget ? 'Save' : 'Add budget'}
      submitDisabled={problem !== null}
      busy={busy}
      error={error}
      onSubmit={() =>
        void run(async () => {
          await setBudget(id ?? freeID(windowID(windowSeconds), 'budget', taken.map((b) => b.id)), {
            window: budget ? budget.window : apiDuration(windowSeconds),
            max_active_time: budget && amount === Math.round(savedAmount) ? budget.max_active_time : apiDuration(amount),
            enforce,
          })
          await onSaved()
        })
      }
      onClose={onClose}
    >
      <div class="sheet-section">
        <p class="budget-sentence">
          Requests of each user can run for{' '}
          <span class="budget-amount">
            <input
              type="number"
              class="input num"
              min={0}
              step="any"
              aria-label="Time of use"
              data-autofocus
              value={amountText}
              onInput={(e) => setAmountText((e.currentTarget as HTMLInputElement).value)}
            />{' '}
            <select
              class="select"
              aria-label="Unit"
              value={unit}
              onChange={(e) => setUnit(Number((e.currentTarget as HTMLSelectElement).value))}
            >
              <option value={HOUR}>hours</option>
              <option value={60}>minutes</option>
            </select>
          </span>{' '}
          in any{' '}
          {budget ? (
            <strong>{durationWords(window)}</strong>
          ) : (
            <select
              class="select"
              aria-label="Window"
              value={window}
              onChange={(e) => setWindow(Number((e.currentTarget as HTMLSelectElement).value))}
            >
              {free.map((w) => (
                <option key={w} value={w}>
                  {durationWords(w)}
                </option>
              ))}
              <option value={0}>Other...</option>
            </select>
          )}
          {window === 0 && (
            <span class="budget-amount">
              {' '}
              <input
                type="number"
                class="input num"
                min={1}
                aria-label="Window in hours"
                value={customHours}
                onInput={(e) => setCustomHours((e.currentTarget as HTMLInputElement).value)}
              />{' '}
              hours
            </span>
          )}
          .
        </p>
        {problem && <div class="field-hint fail">{problem}</div>}
        {!isUsageSaved && (
          <p class="sheet-note">
            kapi keeps the usage only in memory, so it starts from zero after a restart. Set <code>storage.path</code> in
            a config file to save it.
          </p>
        )}
      </div>
      <div class="sheet-section">
        <div class="field">
          <Switch label="Stop members who have used it up" checked={enforce} onChange={setEnforce} />
          <div class="field-hint">
            {enforce
              ? 'New requests fail until enough of the window has passed. Admins are not stopped. You can change this for a single user on their page.'
              : 'The usage is counted and shown, but stops nobody.'}
          </div>
        </div>
      </div>
    </Sheet>
  )
}
