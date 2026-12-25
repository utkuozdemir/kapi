import { useMemo, useState } from 'preact/hooks'

import { matchesAny, matchesPattern, patternForSearch, togglePattern } from '../modelPatterns'

interface ModelPickerProps {
  models: string[] // what the upstream has, empty when it is not known
  patterns: string[]
  onChange: (patterns: string[]) => void
}

const SHOWN = 100

// Chooses models one by one, or with a pattern which also covers models that the upstream gets later.
export function ModelPicker({ models, patterns, onChange }: ModelPickerProps) {
  const [search, setSearch] = useState('')

  const query = search.trim()
  const pattern = patternForSearch(query)
  const found = useMemo(
    () => (query ? models.filter((m) => matchesPattern(pattern, m)) : models),
    [models, query, pattern],
  )
  const chosen = useMemo(() => models.filter((m) => matchesAny(patterns, m)).length, [models, patterns])
  const exact = (model: string) => patterns.some((p) => p.toLowerCase() === model.toLowerCase())

  const add = (next: string) => {
    if (!patterns.some((p) => p.toLowerCase() === next.toLowerCase())) {
      onChange([...patterns, next])
    }
    setSearch('')
  }

  return (
    <div class="model-picker">
      {patterns.length > 0 && (
        <div class="picker-chips" aria-label="Chosen models">
          {patterns.map((p) => (
            <span key={p} class="picker-chip mono">
              {p}
              <button type="button" aria-label={`Remove ${p}`} onClick={() => onChange(togglePattern(patterns, p))}>
                ×
              </button>
            </span>
          ))}
        </div>
      )}
      <input
        type="search"
        class="input picker-search"
        placeholder={models.length > 0 ? 'Search, for example claude or openai/*' : 'A model name, or a pattern like openai/*'}
        aria-label="Search models"
        value={search}
        onInput={(e) => setSearch((e.currentTarget as HTMLInputElement).value)}
        onKeyDown={(e) => {
          if (e.key === 'Enter' && query) {
            e.preventDefault()
            if (models.length === 0) {
              add(query)
            } else if (found.length === 1) {
              add(found[0]!)
            }
          }
        }}
      />
      {query && (
        <button
          type="button"
          class="picker-all"
          onClick={() => add(models.length > 0 ? pattern : query)}
        >
          <span>
            {models.length > 0 ? 'Add everything that matches ' : 'Add '}
            <span class="mono">{models.length > 0 ? pattern : query}</span>
          </span>
          {models.length > 0 && <span class="muted num">{found.length} now</span>}
        </button>
      )}
      {models.length > 0 && (
        <ul class="picker-list">
          {found.slice(0, SHOWN).map((m) => {
            const byPattern = !exact(m) && matchesAny(patterns, m)
            return (
              <li key={m}>
                <label class="picker-row" title={byPattern ? 'Included by a pattern above' : m}>
                  <input
                    type="checkbox"
                    checked={byPattern || exact(m)}
                    disabled={byPattern}
                    onChange={() => onChange(togglePattern(patterns, m))}
                  />
                  <span class="mono cell-ellipsis">{m}</span>
                </label>
              </li>
            )
          })}
          {found.length === 0 && <li class="picker-more">No model matches.</li>}
          {found.length > SHOWN && (
            <li class="picker-more num">{found.length - SHOWN} more. Search to find them.</li>
          )}
        </ul>
      )}
      {models.length > 0 && (
        <div class="field-hint num" aria-live="polite">
          {chosen} of {models.length} models
        </div>
      )}
    </div>
  )
}
