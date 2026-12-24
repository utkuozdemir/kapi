import assert from 'node:assert/strict'
import { test } from 'node:test'

import { buildDayCounts, heatLevel } from '../src/rhythmHeatmap.ts'

const ts = (iso, requests) => ({
  timestamps: iso.split(','),
  series: requests.map((r) => ({ requests: r })),
})

test('heatLevel scales by the busiest day and stays empty at zero', () => {
  assert.equal(heatLevel(0, 10), 0)
  assert.equal(heatLevel(3, 10), 2)
  assert.equal(heatLevel(5, 10), 2)
  assert.equal(heatLevel(6, 10), 3)
  assert.equal(heatLevel(9, 10), 4)
  assert.equal(heatLevel(0, 0), 0)
})

test('buildDayCounts sums series per local day and fills the last 30 days', () => {
  const today = new Date(2026, 11, 24, 12)
  const counts = buildDayCounts(
    ts('2026-12-22T00:00:00+01:00,2026-12-23T00:00:00+01:00,2026-12-24T00:00:00+01:00', [[2, 0, 5], [1, 3, 1]]),
    today,
  )
  assert.equal(counts.length, 30)
  assert.equal(counts[27].count, 3)
  assert.equal(counts[28].count, 3)
  assert.equal(counts[29].count, 6)
  assert.equal(counts[0].count, 0)
})

test('buildDayCounts ignores unparseable timestamps and missing report', () => {
  const today = new Date(2026, 11, 24, 12)
  assert.equal(buildDayCounts(undefined, today).every((d) => d.count === 0), true)
  assert.equal(
    buildDayCounts(ts('not-a-date', [[7]]), today).every((d) => d.count === 0),
    true,
  )
})
