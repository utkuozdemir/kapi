import { useEffect, useState } from 'preact/hooks'

import { announcementKey, loadCollapsed, saveCollapsed, SHOWN_ANNOUNCEMENTS } from '../announcements'
import type { Announcement } from '../api'
import { formatAge, formatTimestamp, formatUntil } from '../format'
import { usePortal } from '../portal'
import { patchURL } from '../urlState'
import { Markdown } from './Markdown'

interface AnnouncementsProps {
  announcements: Announcement[]
  nowMs: number
  search: string
  hash: string
  onNavigate: (to: string, replace?: boolean) => void
  onAdd?: () => void
  onEdit?: (id: string) => void
}

const HASH_PREFIX = '#announcement-'

function Megaphone() {
  return (
    <svg viewBox="0 0 16 16" width="16" height="16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <path d="M2.5 6.5v3h2.5l6.5 3.5V3L5 6.5zM5.5 9.7l.8 3.3h1.6M13.7 6.6v2.8" />
    </svg>
  )
}

export function Announcements({ announcements, nowMs, search, hash, onNavigate, onAdd, onEdit }: AnnouncementsProps) {
  const { readOnly, href } = usePortal()
  const [collapsed, setCollapsed] = useState(() => (readOnly ? [] : loadCollapsed()))
  const linked = hash.startsWith(HASH_PREFIX) ? announcements.findIndex((a) => HASH_PREFIX + a.id === hash) : -1
  const linkedKey = announcements[linked] && announcementKey(announcements[linked])

  useEffect(() => {
    if (linkedKey) {
      setCollapsed((keys) => keys.filter((key) => key !== linkedKey))
    }
  }, [linkedKey])

  if (announcements.length === 0) {
    return onAdd ? (
      <section id="announcements" class="panel announcements-empty" aria-label="Announcements">
        <Megaphone />
        <span class="muted">Tell everyone about changes, on the first page of their portal.</span>
        <button type="button" class="btn sm" onClick={onAdd}>
          New announcement
        </button>
      </section>
    ) : null
  }

  const toggle = (key: string) => {
    const next = collapsed.includes(key) ? collapsed.filter((k) => k !== key) : [...collapsed, key]
    setCollapsed(next)
    if (!readOnly) {
      const existing = new Set(announcements.map(announcementKey))
      saveCollapsed(next.filter((k) => existing.has(k)))
    }
  }
  const older = announcements.length - SHOWN_ANNOUNCEMENTS
  const showAll = linked >= SHOWN_ANNOUNCEMENTS || new URLSearchParams(search).get('announcements') === 'all'

  return (
    <section id="announcements" class="panel announcements">
      <div class="panel-head">
        <h2 class="panel-title">
          <Megaphone />
          Announcements
          <span class="tab-count num">{announcements.length}</span>
        </h2>
        {onAdd && (
          <button type="button" class="btn sm" onClick={onAdd}>
            New announcement
          </button>
        )}
      </div>
      {(showAll ? announcements : announcements.slice(0, SHOWN_ANNOUNCEMENTS)).map((a, i) => {
        const key = announcementKey(a)
        const open = !collapsed.includes(key)
        const link = patchURL('/', search, {}, HASH_PREFIX + a.id)
        return (
          <article key={key} id={`announcement-${a.id}`} class={`announcement${i === 0 && open ? ' lead' : ''}`}>
            <a
              class="announcement-date"
              href={href(link)}
              title={formatTimestamp(a.created_at)}
              onClick={(e) => {
                e.preventDefault()
                onNavigate(link, true)
              }}
            >
              {formatAge(a.created_at, nowMs)}
            </a>
            <div class="announcement-body">
              <h3>
                {a.text ? (
                  <button type="button" class="announcement-title" aria-expanded={open} onClick={() => toggle(key)}>
                    {a.title}
                    <span class="announcement-chevron" aria-hidden="true" />
                  </button>
                ) : (
                  a.title
                )}
                {a.until && <span class="pill">Until {formatUntil(a.until)}</span>}
              </h3>
              {open && a.text && <Markdown text={a.text} href={href} onNavigate={onNavigate} />}
            </div>
            {onEdit && (
              <button type="button" class="btn sm" aria-label={`Edit ${a.title}`} onClick={() => onEdit(a.id)}>
                Edit
              </button>
            )}
          </article>
        )
      })}
      {older > 0 && (
        <div class="announcements-more">
          <button
            type="button"
            class="link-btn"
            onClick={() => onNavigate(patchURL('/', search, { announcements: showAll ? null : 'all' }), true)}
          >
            {showAll ? 'Show fewer' : `Show ${older} older`}
          </button>
        </div>
      )}
    </section>
  )
}
