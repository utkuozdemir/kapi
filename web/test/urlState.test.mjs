import assert from 'node:assert/strict'
import test from 'node:test'

import { buildPreviewURL, buildURL, forOtherUser, normalizeHash, parsePreviewParams, patchURL } from '../src/urlState.ts'

test('normalizeHash adds leading hash and drops empty values', () => {
  assert.equal(normalizeHash(''), '')
  assert.equal(normalizeHash('#'), '')
  assert.equal(normalizeHash('models'), '#models')
  assert.equal(normalizeHash('#upstreams'), '#upstreams')
})

test('buildURL skips empty params and appends hash', () => {
  assert.equal(buildURL('/settings', { upstream: 'mac_a', empty: '', skip: null, undef: undefined }), '/settings?upstream=mac_a')
  assert.equal(buildURL('/', { upstream: 'mac_a' }, 'models'), '/?upstream=mac_a#models')
  assert.equal(buildURL('/models'), '/models')
})

test('patchURL updates, deletes, preserves unrelated params and hash', () => {
  assert.equal(
    patchURL('/users', '?filter=paused&q=ali', { user: 'alice' }),
    '/users?filter=paused&q=ali&user=alice',
  )
  assert.equal(
    patchURL('/users', '?filter=paused&user=alice', { user: null, filter: '' }, 'users'),
    '/users#users',
  )
})

test('parsePreviewParams and buildPreviewURL round-trip preview routes', () => {
  assert.deepEqual(parsePreviewParams(''), { previewUser: null, previewTo: '/' })
  assert.deepEqual(parsePreviewParams('?preview=alice'), { previewUser: 'alice', previewTo: '/' })

  const encoded = buildPreviewURL('alice', '/activity?user=alice')
  assert.equal(encoded, '/?preview=alice&preview_to=%2Factivity%3Fuser%3Dalice')
  assert.deepEqual(parsePreviewParams(encoded.slice(1)), {
    previewUser: 'alice',
    previewTo: '/activity?user=alice',
  })

  // Everything but a path falls back to '/'.
  for (const to of ['https://other.example', '//', '//other.example/activity', '/\\other.example', 'activity']) {
    assert.deepEqual(parsePreviewParams(`?${new URLSearchParams({ preview: 'alice', preview_to: to })}`), {
      previewUser: 'alice',
      previewTo: '/',
    })
  }
})

test('forOtherUser drops only what belongs to the previous user', () => {
  assert.equal(forOtherUser('/activity?client=bob_cli&id=7&result=denied'), '/activity?result=denied')
  assert.equal(forOtherUser('/usage?client=bob_cli&range=7d'), '/usage?range=7d')
  assert.equal(forOtherUser('/connect?client=claude#setup'), '/connect?client=claude#setup')
  assert.equal(forOtherUser('/'), '/')
})
