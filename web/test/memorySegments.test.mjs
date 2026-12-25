import assert from 'node:assert/strict'
import test from 'node:test'

import { buildMemorySegments, memoryLimit, shortSegmentLabel } from '../src/memorySegments.ts'

const GiB = 1024 * 1024 * 1024

test('buildMemorySegments orders largest-first, adds overhead, and computes free space', () => {
  const layout = buildMemorySegments(60 * GiB, 100 * GiB, [
    { id: 'org/small', state: 'loaded', memoryBytes: 10 * GiB },
    { id: 'org/big', state: 'loaded', memoryBytes: 40 * GiB },
    { id: 'org/cold', state: 'unloaded', memoryBytes: 20 * GiB },
  ])

  assert.equal(layout.segments.length, 3)
  assert.equal(layout.segments[0].modelId, 'org/big')
  assert.equal(layout.segments[1].modelId, 'org/small')
  assert.equal(layout.segments[2].kind, 'overhead')
  assert.equal(layout.overheadBytes, 10 * GiB)
  assert.equal(layout.freeBytes, 40 * GiB)
  assert.equal(Math.round(layout.totalFilledPct), 60)
  assert.equal(Math.round(layout.freePct), 40)
})

test('buildMemorySegments scales widths proportionally when model sum exceeds usedBytes', () => {
  const layout = buildMemorySegments(50 * GiB, 100 * GiB, [
    { id: 'a', state: 'loaded', memoryBytes: 60 * GiB },
    { id: 'b', state: 'loading', memoryBytes: 40 * GiB },
  ])

  assert.equal(layout.segments.length, 2)
  assert.equal(layout.overheadBytes, 0)
  assert.equal(layout.segments[0].bytes, 60 * GiB)
  assert.equal(Math.round(layout.segments[0].widthPct), 30)
  assert.equal(Math.round(layout.segments[1].widthPct), 20)
  assert.equal(Math.round(layout.totalFilledPct), 50)
})

test('buildMemorySegments returns empty segments when no model memory is reported', () => {
  const layout = buildMemorySegments(30 * GiB, 100 * GiB, [{ id: 'a', state: 'loaded' }])
  assert.deepEqual(layout.segments, [])
  assert.equal(layout.freeBytes, 70 * GiB)
  assert.equal(Math.round(layout.totalFilledPct), 30)
})

test('shortSegmentLabel strips org prefix and truncates long names', () => {
  assert.equal(shortSegmentLabel('org/my-model'), 'my-model')
  assert.equal(shortSegmentLabel('org/very-long-model-name-that-exceeds-limit').endsWith('..'), true)
})

test('memoryLimit uses the memory of the pool only for its only upstream', () => {
  const pools = [
    { upstreams: ['alone'], memory_bytes: 24 * GiB },
    { upstreams: ['one', 'two'], memory_bytes: 96 * GiB },
    { upstreams: ['unknown'] },
  ]

  assert.equal(memoryLimit('alone', undefined, pools), 24 * GiB)
  assert.equal(memoryLimit('alone', 20 * GiB, pools), 20 * GiB)
  assert.equal(memoryLimit('one', undefined, pools), undefined)
  assert.equal(memoryLimit('unknown', undefined, pools), undefined)
  assert.equal(memoryLimit('alone', undefined, []), undefined)
})
