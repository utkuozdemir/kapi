import { useState } from 'preact/hooks'

import { toLocalInput } from '../announcements'
import { createAnnouncement, deleteAnnouncement, updateAnnouncement, type Announcement } from '../api'
import { useAction } from '../state'
import { Choices, Field } from './Field'
import { Markdown } from './Markdown'
import { Confirm, Sheet } from './Sheet'

interface AnnouncementSheetProps {
  announcement?: Announcement // a new one without it
  nowMs: number
  onDone: (message: string) => Promise<void>
  onClose: () => void
}

export function AnnouncementSheet({ announcement, nowMs, onDone, onClose }: AnnouncementSheetProps) {
  const [title, setTitle] = useState(announcement?.title ?? '')
  const [text, setText] = useState(announcement?.text ?? '')
  const [ends, setEnds] = useState<'never' | 'date'>(announcement?.until ? 'date' : 'never')
  const savedEnd = announcement?.until ? toLocalInput(announcement.until) : ''
  const [end, setEnd] = useState(savedEnd)
  const [removing, setRemoving] = useState(false)
  const { busy, error, run } = useAction()

  const endMs = Date.parse(end)
  const endProblem =
    ends === 'never' || (end && end === savedEnd)
      ? null
      : Number.isNaN(endMs)
        ? 'Choose a date and a time.'
        : endMs <= nowMs
          ? 'The end must be in the future.'
          : null
  const until =
    ends === 'never' || endProblem ? undefined : end === savedEnd ? announcement?.until : new Date(endMs).toISOString()

  if (removing && announcement) {
    return (
      <Confirm
        title="Remove this announcement?"
        action="Remove"
        busy={busy}
        error={error}
        onConfirm={() =>
          void run(async () => {
            await deleteAnnouncement(announcement.id)
            await onDone('Removed the announcement')
          })
        }
        onClose={() => setRemoving(false)}
      >
        Nobody sees it anymore.
      </Confirm>
    )
  }

  return (
    <Sheet
      title={announcement ? 'Edit the announcement' : 'New announcement'}
      subtitle="Everyone sees this, also the names of models which they may not use."
      submitLabel={announcement ? 'Save' : 'Publish'}
      submitDisabled={!title.trim() || endProblem !== null}
      busy={busy}
      error={error}
      ignoreEscape={
        title !== (announcement?.title ?? '') ||
        text !== (announcement?.text ?? '') ||
        end !== savedEnd ||
        (ends === 'date') !== Boolean(savedEnd)
      }
      aside={
        announcement && (
          <button type="button" class="btn danger" disabled={busy} onClick={() => setRemoving(true)}>
            Remove
          </button>
        )
      }
      onSubmit={() =>
        void run(async () => {
          const request = { title, text, until }
          if (announcement) {
            await updateAnnouncement(announcement.id, request)
          } else {
            await createAnnouncement(request)
          }
          await onDone(announcement ? 'Saved the announcement' : 'Published the announcement')
        })
      }
      onClose={onClose}
    >
      <div class="sheet-section">
        <Field label="Title" htmlFor="edit-announcement-title">
          <input
            id="edit-announcement-title"
            type="text"
            class="input"
            data-autofocus
            maxLength={120}
            value={title}
            onInput={(e) => setTitle(e.currentTarget.value)}
          />
        </Field>
        <Field
          label="Text"
          htmlFor="edit-announcement-text"
          hint={
            <>
              Markdown: <code># heading</code>, <code>**bold**</code>, <code>*italic*</code>, <code>`code`</code>,{' '}
              <code>[link](/connect)</code>, <code>- list</code>
            </>
          }
        >
          <textarea
            id="edit-announcement-text"
            class="input textarea"
            maxLength={5000}
            value={text}
            onInput={(e) => setText(e.currentTarget.value)}
          />
        </Field>
        <Field label="Ends" hint={endProblem && <span class="fail">{endProblem}</span>}>
          <Choices
            name="announcement-ends"
            label="Ends"
            value={ends}
            options={[
              { value: 'never', label: 'When I remove it' },
              { value: 'date', label: 'On a date' },
            ]}
            onChange={setEnds}
          />
          {ends === 'date' && (
            <input
              type="datetime-local"
              class="input"
              aria-label="End"
              min={toLocalInput(new Date(nowMs).toISOString())}
              value={end}
              onInput={(e) => setEnd(e.currentTarget.value)}
            />
          )}
        </Field>
      </div>
      {(title.trim() || text.trim()) && (
        <div class="sheet-section" aria-label="Preview" role="group">
          <span class="field-label">Preview</span>
          <div class="announcement preview">
            <div class="announcement-body">
              <h3>{title}</h3>
              <Markdown text={text} />
            </div>
          </div>
        </div>
      )}
    </Sheet>
  )
}
