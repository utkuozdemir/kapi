import assert from 'node:assert/strict'
import { test } from 'node:test'

import { overallAccess, runningRequests, slotsLabel } from '../src/pools.ts'

const pool = (concurrency) => ({ concurrency })

test('runningRequests adds up all pools', () => {
  assert.deepEqual(
    runningRequests([
      pool({ in_flight: 2, counted: 2, max: 4, streaming: 1, streamed_tokens: 30 }),
      pool({ in_flight: 1, counted: 0, max: 0 }),
    ]),
    { in_flight: 3, streaming: 1, streamed_tokens: 30 },
  )
  assert.deepEqual(runningRequests([]), { in_flight: 0, streaming: 0, streamed_tokens: 0 })
})

test('slotsLabel shows the slots only when there is a limit', () => {
  assert.equal(slotsLabel({ in_flight: 3, counted: 2, max: 4 }), '2/4 slots')
  assert.equal(slotsLabel({ in_flight: 3, counted: 2, max: 0 }), '3 active')
})

test('overallAccess is waiting only when no pool is open', () => {
  assert.deepEqual(overallAccess({ pools: [{ access: 'waiting' }, { access: 'top' }] }), { access: 'allowed' })
  assert.deepEqual(
    overallAccess({
      pools: [
        { access: 'waiting', available_at: '2026-01-01T13:00:00Z' },
        { access: 'waiting', available_at: '2026-01-01T14:00:00+02:00' },
        { access: 'waiting' },
      ],
    }),
    { access: 'waiting', available_at: '2026-01-01T14:00:00+02:00' },
  )
})

test('overallAccess of a paused user is paused in every pool', () => {
  const until = '2026-01-01T13:00:00Z'
  assert.deepEqual(overallAccess({ pause: { until }, pools: [] }), {
    access: 'paused',
    available_at: until,
  })
})
