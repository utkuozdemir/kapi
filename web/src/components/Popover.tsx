import type { ComponentChildren } from 'preact'
import { createPortal } from 'preact/compat'
import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'preact/hooks'

import { computePopoverPosition } from '../viewport'

interface PopoverProps {
  open: boolean
  onClose: () => void
  align?: 'left' | 'right'
  ariaLabel?: string
  trigger: ComponentChildren
  children: ComponentChildren
}

const FOCUSABLE_SELECTOR =
  'button:not([disabled]), [href], input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])'

export function Popover({ open, onClose, align = 'right', ariaLabel, trigger, children }: PopoverProps) {
  const anchorRef = useRef<HTMLDivElement>(null)
  const popupRef = useRef<HTMLDivElement>(null)
  const prevFocusRef = useRef<HTMLElement | null>(null)
  const onCloseRef = useRef(onClose)
  onCloseRef.current = onClose
  const [coords, setCoords] = useState<{ left: number; top: number } | null>(null)

  const updatePosition = useCallback(() => {
    const anchorEl = anchorRef.current
    const popupEl = popupRef.current
    if (!anchorEl || !popupEl) {
      return
    }
    const tr = anchorEl.getBoundingClientRect()
    const pr = popupEl.getBoundingClientRect()
    setCoords(
      computePopoverPosition(
        tr,
        { width: pr.width, height: pr.height },
        { width: window.innerWidth, height: window.innerHeight },
        align,
      ),
    )
  }, [align])

  useLayoutEffect(() => {
    if (!open) {
      setCoords(null)
      return
    }
    updatePosition()
  }, [open, updatePosition])

  // Manage focus strictly on open/close transitions so 1s parent re-renders never steal input focus.
  useEffect(() => {
    if (!open) {
      return
    }

    prevFocusRef.current = document.activeElement instanceof HTMLElement ? document.activeElement : null
    const focusRaf = window.requestAnimationFrame(() => {
      const popupEl = popupRef.current
      if (!popupEl) {
        return
      }
      const firstFocusable =
        popupEl.querySelector<HTMLElement>('[data-autofocus]') ??
        popupEl.querySelector<HTMLElement>(FOCUSABLE_SELECTOR)
      if (firstFocusable) {
        firstFocusable.focus({ preventScroll: true })
      } else {
        popupEl.focus({ preventScroll: true })
      }
    })

    return () => {
      window.cancelAnimationFrame(focusRaf)
      const prev = prevFocusRef.current
      prevFocusRef.current = null
      const active = document.activeElement
      const insideOrLost =
        // oxlint-disable-next-line react-hooks/exhaustive-deps -- the popup of this moment is the right one
        !active || active === document.body || Boolean(popupRef.current?.contains(active))
      if (insideOrLost && prev && prev.isConnected) {
        prev.focus({ preventScroll: true })
      }
    }
  }, [open])

  useEffect(() => {
    if (!open) {
      return
    }

    let rafId = 0
    const scheduleReposition = () => {
      if (rafId) {
        return
      }
      rafId = window.requestAnimationFrame(() => {
        rafId = 0
        updatePosition()
      })
    }

    let ro: ResizeObserver | null = null
    if (typeof ResizeObserver !== 'undefined' && popupRef.current) {
      ro = new ResizeObserver(scheduleReposition)
      ro.observe(popupRef.current)
    }

    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !e.defaultPrevented) {
        e.preventDefault() // a drawer behind it stays open
        onCloseRef.current()
      }
    }

    const onPointerDown = (e: PointerEvent) => {
      const target = e.target as Node
      if (anchorRef.current?.contains(target) || popupRef.current?.contains(target)) {
        return
      }
      onCloseRef.current()
    }

    window.addEventListener('resize', scheduleReposition)
    window.addEventListener('scroll', scheduleReposition, true)
    document.addEventListener('keydown', onKeyDown, true)
    document.addEventListener('pointerdown', onPointerDown)
    return () => {
      if (rafId) {
        window.cancelAnimationFrame(rafId)
      }
      ro?.disconnect()
      window.removeEventListener('resize', scheduleReposition)
      window.removeEventListener('scroll', scheduleReposition, true)
      document.removeEventListener('keydown', onKeyDown, true)
      document.removeEventListener('pointerdown', onPointerDown)
    }
  }, [open, updatePosition])

  return (
    <div class="popover-anchor" ref={anchorRef}>
      {trigger}
      {open &&
        createPortal(
          <div
            ref={popupRef}
            class="popover"
            role="dialog"
            aria-label={ariaLabel}
            tabIndex={-1}
            style={{
              left: coords ? `${coords.left}px` : '-9999px',
              top: coords ? `${coords.top}px` : '-9999px',
              visibility: coords ? 'visible' : 'hidden',
            }}
          >
            {children}
          </div>,
          document.body,
        )}
    </div>
  )
}
