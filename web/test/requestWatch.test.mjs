import assert from 'node:assert/strict'
import { test } from 'node:test'

import { watchPhases, watchTransition } from '../src/requestWatch.ts'

test('queued to running is started, running to absent is finished', () => {
  const prev = new Map([[1, 'queued'], [2, 'running'], [3, 'running']])
  const t = watchTransition(prev, [], [1, 3])
  assert.deepEqual(t.started, [1])
  assert.deepEqual(t.finished, [2])
  assert.deepEqual(t.dropped, [])
})

test('queued to absent is dropped, not finished', () => {
  const t = watchTransition(new Map([[4, 'queued']]), [], [])
  assert.deepEqual(t.dropped, [4])
  assert.deepEqual(t.finished, [])
})

test('watchPhases only tracks watched ids present in either set', () => {
  const phases = watchPhases(new Set([1, 2, 3]), [2], [1])
  assert.deepEqual([...phases], [[1, 'running'], [2, 'queued']])
})
