import { h, type ComponentChildren } from 'preact'

import { appURL } from '../base'
import { isInternalLink, parseMarkdown, type Block, type Inline } from '../markdown'

interface MarkdownProps {
  text: string
  href?: (to: string) => string // for the pages of kapi
  onNavigate?: (to: string) => void // without it, all links open in a new tab
}

export function Markdown({ text, href = appURL, onNavigate }: MarkdownProps) {
  const link = (to: string, children: ComponentChildren[]) => {
    const internal = isInternalLink(to)
    const url = internal ? href(to) : to
    if (internal && onNavigate) {
      const open = (e: MouseEvent) => {
        e.preventDefault()
        onNavigate(to)
      }
      return h('a', { href: url, onClick: open }, ...children)
    }
    return h('a', { href: url, target: '_blank', rel: 'noopener noreferrer' }, ...children)
  }

  const inline = (parts: Inline[]): ComponentChildren[] =>
    parts.map((part) => {
      switch (part.type) {
        case 'text':
          return part.text
        case 'code':
          return h('code', null, part.text)
        case 'link':
          return link(part.href, inline(part.children))
        default:
          return h(part.type, null, ...inline(part.children))
      }
    })

  const block = (b: Block) => {
    switch (b.type) {
      case 'heading':
        return h('h4', null, ...inline(b.children))
      case 'code':
        return h('pre', null, b.text)
      case 'list':
        return h(
          b.start === undefined ? 'ul' : 'ol',
          { start: b.start },
          ...b.items.map((item) => h('li', null, ...inline(item))),
        )
      default:
        return h('p', null, ...b.lines.flatMap((line, i) => (i > 0 ? [h('br', null), ...inline(line)] : inline(line))))
    }
  }

  return h('div', { class: 'markdown' }, ...parseMarkdown(text).map(block))
}
