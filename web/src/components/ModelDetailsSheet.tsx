import { useState } from 'preact/hooks'

import { setModelDetails, type ConfigSummary, type Model, type ModelDetails, type ModelKind } from '../api'
import { useAction } from '../state'
import { Field } from './Field'
import { OwnerChip } from './OwnerChip'
import { Sheet } from './Sheet'

interface ModelDetailsSheetProps {
  model: Model
  config: ConfigSummary
  onSaved: () => Promise<void>
  onClose: () => void
}

const GIB = 1024 ** 3
const KINDS: { value: ModelKind; label: string }[] = [
  { value: 'chat', label: 'Chat' },
  { value: 'embedding', label: 'Embedding' },
  { value: 'rerank', label: 'Rerank' },
  { value: 'image', label: 'Image' },
  { value: 'audio', label: 'Audio' },
  { value: 'decision', label: 'Decision' },
]
const CAPABILITIES = [
  { id: 'tools', label: 'Tools' },
  { id: 'reasoning', label: 'Reasoning' },
  { id: 'vision', label: 'Images as input' },
] as const
const SCORES = [
  { id: 'overall', label: 'Overall' },
  { id: 'coding', label: 'Coding' },
  { id: 'general', label: 'General' },
] as const

const text = (value: number | undefined) => (value === undefined ? '' : String(value))
const number = (raw: string) => (raw.trim() === '' ? undefined : Number(raw))
const yesNo = (value: boolean | undefined) => (value === undefined ? '' : value ? 'yes' : 'no')

// The details which an admin writes about a model. Empty ones keep what the upstream reports.
export function ModelDetailsSheet({ model, config, onSaved, onClose }: ModelDetailsSheetProps) {
  const entry = config.models.find((m) => m.id === model.id)
  const saved: ModelDetails = entry?.details ?? {}
  const locked = entry !== undefined && !entry.managed

  const [kind, setKind] = useState<string>(saved.kind ?? '')
  const [context, setContext] = useState(text(saved.context_window))
  const [output, setOutput] = useState(text(saved.max_output_tokens))
  const [savedMemory] = useState(saved.memory_bytes ? String(Number((saved.memory_bytes / GIB).toFixed(3))) : '')
  const [memory, setMemory] = useState(savedMemory)
  const [capabilities, setCapabilities] = useState(() =>
    Object.fromEntries(CAPABILITIES.map((c) => [c.id, yesNo(saved.capabilities?.[c.id])])),
  )
  const [url, setURL] = useState(saved.url ?? '')
  const [tags, setTags] = useState((saved.tags ?? []).join(', '))
  const [scores, setScores] = useState(() =>
    Object.fromEntries(SCORES.map((s) => [s.id, text(saved.scores?.[s.id])])),
  )
  const [source, setSource] = useState(saved.scores?.source ?? '')
  const [sourceURL, setSourceURL] = useState(saved.scores?.url ?? '')
  const { busy, error, run } = useAction()

  const isWhole = (raw: string, min: number, max = Infinity) =>
    raw.trim() === '' || (Number.isInteger(Number(raw)) && Number(raw) >= min && Number(raw) <= max)
  const hasScore = Object.values(scores).some((v) => v.trim() !== '')
  const problem =
    memory.trim() !== '' && !(Number(memory) > 0)
      ? 'The memory must be above zero.'
      : !isWhole(context, 1) || !isWhole(output, 1)
        ? 'Tokens must be whole numbers above zero.'
        : !Object.values(scores).every((v) => isWhole(v, 0, 100))
          ? 'Scores must be whole numbers from 0 to 100.'
          : null

  const collect = (): ModelDetails => {
    const chosen = Object.fromEntries(
      Object.entries(capabilities).filter(([, v]) => v !== '').map(([k, v]) => [k, v === 'yes']),
    )
    const points = Object.fromEntries(
      Object.entries(scores).filter(([, v]) => v.trim() !== '').map(([k, v]) => [k, Number(v)]),
    )
    const tagList = tags.split(',').map((t) => t.trim()).filter(Boolean)
    const details: ModelDetails = {
      kind: (kind || undefined) as ModelKind | undefined,
      context_window: number(context),
      max_output_tokens: number(output),
      memory_bytes: memory === savedMemory ? saved.memory_bytes : memory.trim() ? Math.round(Number(memory) * GIB) : undefined,
      url: url.trim() || undefined,
      tags: tagList.length > 0 ? tagList : undefined,
      capabilities: Object.keys(chosen).length > 0 ? chosen : undefined,
      scores:
        Object.keys(points).length > 0
          ? { ...points, source: source.trim() || undefined, url: sourceURL.trim() || undefined }
          : undefined,
    }
    return details
  }

  const save = (details: ModelDetails) =>
    run(async () => {
      await setModelDetails(model.id, details)
      await onSaved()
      onClose()
    })

  // What applies while the field is empty.
  const reported = (own: number | undefined, effective: number | undefined) =>
    own === undefined && effective ? `${effective.toLocaleString()} (reported)` : 'Not known'

  const numberField = (id: string, label: string, value: string, set: (v: string) => void, placeholder: string, step: number | 'any' = 1) => (
    <Field label={label} htmlFor={id}>
      <input
        id={id}
        type="number"
        class="input num"
        min={step === 'any' ? 0 : 1}
        step={step}
        disabled={locked}
        placeholder={placeholder}
        value={value}
        onInput={(e) => set((e.currentTarget as HTMLInputElement).value)}
      />
    </Field>
  )

  const textField = (id: string, label: string, value: string, set: (v: string) => void, placeholder: string) => (
    <Field label={label} htmlFor={id}>
      <input
        id={id}
        type="text"
        class="input"
        disabled={locked}
        placeholder={placeholder}
        value={value}
        onInput={(e) => set((e.currentTarget as HTMLInputElement).value)}
      />
    </Field>
  )

  return (
    <Sheet
      title={model.id}
      subtitle={locked ? <OwnerChip what="model" /> : 'Fill in only what the upstream does not report correctly.'}
      submitLabel={locked ? undefined : 'Save'}
      submitDisabled={problem !== null}
      closeLabel="Close"
      busy={busy}
      error={problem ?? error}
      aside={
        entry?.managed ? (
          <button type="button" class="link-btn" disabled={busy} onClick={() => void save({})}>
            Clear all
          </button>
        ) : undefined
      }
      onSubmit={() => void save(collect())}
      onClose={onClose}
    >
      <div class="sheet-section field-grid">
        <Field label="Kind" htmlFor="model-kind">
          <select
            id="model-kind"
            class="select"
            disabled={locked}
            value={kind}
            onChange={(e) => setKind((e.currentTarget as HTMLSelectElement).value)}
          >
            <option value="">
              {saved.kind ? 'Automatic' : `Automatic (${(KINDS.find((k) => k.value === model.kind)?.label ?? 'Chat').toLowerCase()})`}
            </option>
            {KINDS.map((k) => (
              <option key={k.value} value={k.value}>
                {k.label}
              </option>
            ))}
          </select>
        </Field>
        {numberField('model-memory', 'Memory in GiB', memory, setMemory, 'Reported', 'any')}
        {numberField('model-context', 'Context window in tokens', context, setContext, reported(saved.context_window, model.context_window))}
        {numberField('model-output', 'Longest answer in tokens', output, setOutput, reported(saved.max_output_tokens, model.max_output_tokens))}
      </div>
      <div class="sheet-section field-grid three">
        {CAPABILITIES.map((c) => (
          <Field key={c.id} label={c.label} htmlFor={`model-${c.id}`}>
            <select
              id={`model-${c.id}`}
              class="select"
              disabled={locked}
              value={capabilities[c.id]}
              onChange={(e) => {
                const value = (e.currentTarget as HTMLSelectElement).value
                setCapabilities((prev) => ({ ...prev, [c.id]: value }))
              }}
            >
              <option value="">
                {saved.capabilities?.[c.id] === undefined && model.capabilities?.[c.id] !== undefined
                  ? `Automatic (${yesNo(model.capabilities[c.id])})`
                  : 'Automatic'}
              </option>
              <option value="yes">Yes</option>
              <option value="no">No</option>
            </select>
          </Field>
        ))}
      </div>
      <div class="sheet-section">
        {textField('model-tags', 'Tags', tags, setTags, 'fast, 4-bit')}
        {textField('model-url', 'Page about the model', url, setURL, 'https://')}
      </div>
      <details class="more" open={Boolean(saved.scores)}>
        <summary>Benchmark scores</summary>
        <div class="field-grid three">
          {SCORES.map((s) => (
            <div key={s.id}>
              {numberField(`model-score-${s.id}`, s.label, scores[s.id], (v) => setScores((prev) => ({ ...prev, [s.id]: v })), '0 to 100', 0)}
            </div>
          ))}
        </div>
        {hasScore && (
        <div class="field-grid">
          {textField('model-score-source', 'Source', source, setSource, 'Artificial Analysis')}
          {textField('model-score-url', 'Link to the source', sourceURL, setSourceURL, 'https://')}
        </div>
        )}
      </details>
    </Sheet>
  )
}
