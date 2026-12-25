import type { ComponentChildren } from 'preact'
import { createPortal } from 'preact/compat'
import { useEffect, useRef } from 'preact/hooks'

interface SheetProps {
  title: string
  subtitle?: ComponentChildren
  size?: 'small' | 'medium'
  error?: string | null
  busy?: boolean // also keeps the dialog open, because the answer can contain a key which is shown only once
  submitLabel?: string
  submitDisabled?: boolean
  danger?: boolean
  ignoreEscape?: boolean // when closing by accident would lose something
  closeLabel?: string // of the only button, when there is nothing to submit
  aside?: ComponentChildren // left of the buttons
  onSubmit?: () => void
  onClose: () => void
  children?: ComponentChildren
}

const FOCUSABLE =
  'button:not([disabled]), [href], input:not([disabled]), select:not([disabled]), textarea:not([disabled]), summary'

// A dialog in the middle of the page. A click beside it does not close it, because that would lose what was typed.
export function Sheet({
  title,
  subtitle,
  size = 'medium',
  error,
  busy,
  submitLabel,
  submitDisabled,
  danger,
  ignoreEscape,
  closeLabel = 'Done',
  aside,
  onSubmit,
  onClose,
  children,
}: SheetProps) {
  const ref = useRef<HTMLFormElement>(null)
  const onCloseRef = useRef(onClose)
  onCloseRef.current = onClose
  const ignoreEscapeRef = useRef(false)
  ignoreEscapeRef.current = Boolean(ignoreEscape || busy)

  useEffect(() => {
    const before = document.activeElement instanceof HTMLElement ? document.activeElement : null
    const root = ref.current
    const first = root?.querySelector<HTMLElement>('[data-autofocus]') ?? root
    first?.focus({ preventScroll: true })

    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !e.defaultPrevented && !ignoreEscapeRef.current) {
        e.preventDefault()
        onCloseRef.current()
      }
      if (e.key !== 'Tab' || !root) {
        return
      }
      const items = [...root.querySelectorAll<HTMLElement>(FOCUSABLE)].filter((el) => el.offsetParent !== null)
      const active = document.activeElement
      const [start, end] = [items[0], items[items.length - 1]]
      if (e.shiftKey ? active === start || active === root : active === end) {
        e.preventDefault()
        ;(e.shiftKey ? end : start)?.focus()
      }
    }
    document.addEventListener('keydown', onKeyDown)
    document.body.classList.add('sheet-open')
    return () => {
      document.removeEventListener('keydown', onKeyDown)
      document.body.classList.remove('sheet-open')
      if (before?.isConnected) {
        before.focus({ preventScroll: true })
      }
    }
  }, [])

  return createPortal(
    <div class="sheet-backdrop">
      <form
        ref={ref}
        class={`sheet ${size}`}
        role="dialog"
        aria-modal="true"
        aria-label={title}
        tabIndex={-1}
        noValidate
        autoComplete="off"
        onSubmit={(e) => {
          e.preventDefault()
          if (!busy && !submitDisabled) {
            onSubmit?.()
          }
        }}
      >
        <header class="sheet-head">
          <div class="sheet-heading">
            <h2 class="sheet-title">{title}</h2>
            {subtitle && <div class="sheet-subtitle">{subtitle}</div>}
          </div>
          <button type="button" class="sheet-close" aria-label="Close" disabled={busy} onClick={onClose}>
            <svg viewBox="0 0 16 16" width="14" height="14" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" aria-hidden="true">
              <path d="M4 4l8 8M12 4l-8 8" />
            </svg>
          </button>
        </header>
        {children && <div class="sheet-body">{children}</div>}
        {error && (
          <div class="sheet-error" role="alert">
            {error}
          </div>
        )}
        <footer class="sheet-foot">
          <div>{aside}</div>
          <div class="sheet-buttons">
            <button type="button" class="btn" disabled={busy} onClick={onClose}>
              {submitLabel ? 'Cancel' : closeLabel}
            </button>
            {submitLabel && (
              <button
                type="submit"
                class={`btn ${danger ? 'danger solid' : 'primary'}`}
                disabled={busy || submitDisabled}
              >
                {busy && <span class="spinner" aria-hidden="true" />}
                {submitLabel}
              </button>
            )}
          </div>
        </footer>
      </form>
    </div>,
    document.body,
  )
}

interface ConfirmProps {
  title: string
  action: string
  busy?: boolean
  error?: string | null
  onConfirm: () => void
  onClose: () => void
  children: ComponentChildren
}

export function Confirm({ title, action, busy, error, onConfirm, onClose, children }: ConfirmProps) {
  return (
    <Sheet
      title={title}
      size="small"
      danger
      submitLabel={action}
      busy={busy}
      error={error}
      onSubmit={onConfirm}
      onClose={onClose}
    >
      <p class="sheet-text">{children}</p>
    </Sheet>
  )
}
