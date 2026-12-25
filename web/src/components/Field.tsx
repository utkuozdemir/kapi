import type { ComponentChildren } from 'preact'

interface FieldProps {
  label: string
  htmlFor?: string
  hint?: ComponentChildren
  children: ComponentChildren
}

export function Field({ label, htmlFor, hint, children }: FieldProps) {
  return (
    <div class="field">
      {htmlFor ? (
        <label class="field-label" htmlFor={htmlFor}>
          {label}
        </label>
      ) : (
        <span class="field-label">{label}</span>
      )}
      {children}
      {hint && <div class="field-hint">{hint}</div>}
    </div>
  )
}

export interface Choice<T extends string> {
  value: T
  label: string
  hint?: string
}

interface ChoicesProps<T extends string> {
  name: string
  label: string
  value: T
  options: Choice<T>[]
  disabled?: boolean
  onChange: (value: T) => void
}

export function Choices<T extends string>({ name, label, value, options, disabled, onChange }: ChoicesProps<T>) {
  return (
    <div class="choices" role="radiogroup" aria-label={label}>
      {options.map((o) => (
        <label key={o.value} class={`choice${value === o.value ? ' selected' : ''}`}>
          <input
            type="radio"
            name={name}
            checked={value === o.value}
            disabled={disabled}
            onChange={() => onChange(o.value)}
          />
          <span>
            <span class="choice-label">{o.label}</span>
            {o.hint && <span class="choice-hint">{o.hint}</span>}
          </span>
        </label>
      ))}
    </div>
  )
}

interface SwitchProps {
  label: string
  checked: boolean
  disabled?: boolean
  onChange: (checked: boolean) => void
}

export function Switch({ label, checked, disabled, onChange }: SwitchProps) {
  return (
    <button
      type="button"
      class="switch-btn switch-row"
      role="switch"
      aria-checked={checked}
      disabled={disabled}
      onClick={() => onChange(!checked)}
    >
      <span>{label}</span>
      <span class="switch-track">
        <span class="switch-thumb" />
      </span>
    </button>
  )
}
