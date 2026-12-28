import assert from 'node:assert/strict'
import { test } from 'node:test'

import { isSafeLink, parseInline, parseMarkdown } from '../src/markdown.ts'

const text = (value) => ({ type: 'text', text: value })

test('parseMarkdown returns the blocks', () => {
  assert.deepEqual(parseMarkdown('one\ntwo\n\n## Head\n- a\n- b\n1. c\n2. d\n\n```sh\n# **x**\n```\nend'), [
    { type: 'paragraph', lines: [[text('one')], [text('two')]] },
    { type: 'heading', children: [text('Head')] },
    { type: 'list', start: undefined, items: [[text('a')], [text('b')]] },
    { type: 'list', start: 1, items: [[text('c')], [text('d')]] },
    { type: 'code', text: '# **x**' },
    { type: 'paragraph', lines: [[text('end')]] },
  ])
  assert.deepEqual(parseMarkdown(' \n'), [])
})

test('parseInline formats text and leaves model names alone', () => {
  assert.deepEqual(parseInline('**bold *both*** _em_'), [
    { type: 'strong', children: [text('bold '), { type: 'em', children: [text('both')] }] },
    text(' '),
    { type: 'em', children: [text('em')] },
  ])
  assert.deepEqual(parseInline('`a*b*` mac_studio/my_model 2 * 3 * 4'), [
    { type: 'code', text: 'a*b*' },
    text(' mac_studio/my_model 2 * 3 * 4'),
  ])
})

test('parseInline makes only safe links', () => {
  assert.deepEqual(parseInline('[Connect](/connect), https://a.example/b_c.'), [
    { type: 'link', href: '/connect', children: [text('Connect')] },
    text(', '),
    { type: 'link', href: 'https://a.example/b_c', children: [text('https://a.example/b_c')] },
    text('.'),
  ])
  assert.deepEqual(parseInline('[a](https://a.example/b_(c)) (https://a.example/d_(e))'), [
    { type: 'link', href: 'https://a.example/b_(c)', children: [text('a')] },
    text(' ('),
    { type: 'link', href: 'https://a.example/d_(e)', children: [text('https://a.example/d_(e)')] },
    text(')'),
  ])
  for (const href of ['javascript:x', 'JaVaScRiPt:x', 'data:text/html,x', '//evil.example', '/\\evil.example', '/\t/evil.example', 'x']) {
    assert.equal(isSafeLink(href), false, href)
  }
  assert.deepEqual(parseInline('[a](javascript:x)'), [text('[a](javascript:x)')])
  assert.deepEqual(parseInline('<img src=x onerror=y>'), [text('<img src=x onerror=y>')])
})
