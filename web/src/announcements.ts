import type { Announcement } from './api'

const STORAGE_KEY = 'kapi_collapsed_announcements'

export const SHOWN_ANNOUNCEMENTS = 3

// An ID is free again after an announcement is removed, so the date is a part of the key.
export const announcementKey = (a: Announcement) => `${a.id} ${a.created_at}`

export function loadCollapsed(): string[] {
  try {
    const saved: unknown = JSON.parse(localStorage.getItem(STORAGE_KEY) ?? '[]')
    return Array.isArray(saved) ? saved.filter((key) => typeof key === 'string') : []
  } catch {
    return []
  }
}

export function saveCollapsed(keys: string[]) {
  try {
    localStorage.setItem(STORAGE_KEY, JSON.stringify(keys))
  } catch {
    // They are only open again after a reload.
  }
}

// The value of an input for a local date and time, such as 2027-01-02T12:00.
export function toLocalInput(iso: string): string {
  const date = new Date(iso)
  return new Date(date.getTime() - date.getTimezoneOffset() * 60_000).toISOString().slice(0, 16)
}
