// A small part of Markdown, for the announcements. The result is data and never HTML, so nothing in a text can add
// elements to the page. What is not known stays as it was written.

export type Inline =
  | { type: 'text' | 'code'; text: string }
  | { type: 'strong' | 'em'; children: Inline[] }
  | { type: 'link'; href: string; children: Inline[] }

export type Block =
  | { type: 'heading'; children: Inline[] }
  | { type: 'paragraph'; lines: Inline[][] }
  | { type: 'list'; start?: number; items: Inline[][] } // with a start, the items have numbers
  | { type: 'code'; text: string }

const INLINE = new RegExp(
  [
    '`([^`]+)`',
    '\\*\\*(?=\\S)([^]+?)\\*\\*(?!\\*)',
    '\\*(?=[^\\s*])([^*]+)\\*',
    '(?<!\\w)_(?=\\S)([^_]+)_(?!\\w)',
    '\\[([^\\[\\]]+)\\]\\(((?:[^\\s()]|\\([^\\s()]*\\))+)\\)',
    '(https?://(?:[^\\s<>()`*]|\\([^\\s()]*\\))*(?:[^\\s<>()`*.,:;!?]|\\([^\\s()]*\\)))',
  ].join('|'),
  'g',
)

// Only links to web pages, mail addresses, and pages of kapi.
export function isSafeLink(href: string): boolean {
  return /^(https?:\/\/|mailto:)[^\s\\]+$/i.test(href) || isInternalLink(href)
}

export function isInternalLink(href: string): boolean {
  return /^\/(?![/\\])[^\s\\]*$/.test(href)
}

export function parseInline(text: string, inLink = false): Inline[] {
  const out: Inline[] = []
  let end = 0
  const addText = (value: string) => {
    if (value) {
      out.push({ type: 'text', text: value })
    }
  }
  for (const m of text.matchAll(INLINE)) {
    const [whole, code, strong, star, underscore, label, target, url] = m
    const href = target ?? url
    if (href !== undefined && (inLink || !isSafeLink(href))) {
      continue // stays in the text
    }
    addText(text.slice(end, m.index))
    end = m.index + whole.length
    const em = star ?? underscore
    if (code !== undefined) {
      out.push({ type: 'code', text: code })
    } else if (strong !== undefined) {
      out.push({ type: 'strong', children: parseInline(strong, inLink) })
    } else if (em !== undefined) {
      out.push({ type: 'em', children: parseInline(em, inLink) })
    } else if (href !== undefined) {
      out.push({ type: 'link', href, children: label ? parseInline(label, true) : [{ type: 'text', text: href }] })
    }
  }
  addText(text.slice(end))
  return out
}

export function parseMarkdown(text: string): Block[] {
  const blocks: Block[] = []
  let last: Block | null = null // the block which the next line can continue
  let code: string[] | null = null
  const add = (block: Block) => {
    blocks.push(block)
    last = block
  }

  for (const line of text.split(/\r?\n/)) {
    if (/^\s*```/.test(line)) {
      if (code) {
        add({ type: 'code', text: code.join('\n') })
        last = null
        code = null
      } else {
        code = []
      }
      continue
    }
    if (code) {
      code.push(line)
      continue
    }

    const current = last as Block | null
    const heading = /^#{1,6}\s+(.+)$/.exec(line)
    const item = /^\s*(?:[-*+]|(\d{1,9})[.)])\s+(.+)$/.exec(line)
    if (!line.trim()) {
      last = null
    } else if (heading) {
      add({ type: 'heading', children: parseInline(heading[1] ?? '') })
    } else if (item) {
      const start = item[1] === undefined ? undefined : Number(item[1])
      if (current?.type === 'list' && (current.start === undefined) === (start === undefined)) {
        current.items.push(parseInline(item[2] ?? ''))
      } else {
        add({ type: 'list', start, items: [parseInline(item[2] ?? '')] })
      }
    } else if (current?.type === 'paragraph') {
      current.lines.push(parseInline(line.trim()))
    } else {
      add({ type: 'paragraph', lines: [parseInline(line.trim())] })
    }
  }
  if (code) {
    add({ type: 'code', text: code.join('\n') })
  }
  return blocks
}
