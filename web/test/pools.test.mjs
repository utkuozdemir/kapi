import assert from 'node:assert/strict'
import { test } from 'node:test'

import {
  isMultiPool,
  openPoolCount,
  overallAccess,
  poolAccessDetail,
  poolBadge,
  runningRequests,
  slotsLabel,
} from '../src/pools.ts'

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

const leveledPool = (levels) => ({
  access_levels: levels.map(([user, level, until]) => ({ user, user_name: user, level, until })),
})

test('isMultiPool only counts two or more pools', () => {
  assert.equal(isMultiPool([]), false)
  assert.equal(isMultiPool([{}]), false)
  assert.equal(isMultiPool([{}, {}]), true)
})

test('poolBadge is OPEN for an unrestricted pool and reports raised levels', () => {
  assert.deepEqual(poolBadge({}, false), { tone: 'ok', label: 'OPEN' })
  assert.deepEqual(poolBadge(leveledPool([['alice', 'high']]), false), { tone: 'info', label: 'High · alice' })
  assert.deepEqual(
    poolBadge(leveledPool([['alice', 'high'], ['bob', 'top']]), false),
    { tone: 'info', label: 'High · alice +1' },
  )
  assert.deepEqual(poolBadge(leveledPool([['alice', 'exclusive'], ['bob', 'high']]), false), {
    tone: 'exclusive',
    label: 'Exclusive · alice',
  })
})

test('poolBadge gives maintenance precedence over access levels', () => {
  assert.deepEqual(poolBadge(leveledPool([['alice', 'exclusive']]), true), { tone: 'fail', label: 'MAINTENANCE' })
})

test('openPoolCount counts pools without exclusive access, none in maintenance', () => {
  const pools = [{}, leveledPool([['alice', 'exclusive']]), leveledPool([['bob', 'high']])]
  assert.equal(openPoolCount(pools, false), 2)
  assert.equal(openPoolCount(pools, true), 0)
  assert.equal(openPoolCount([], false), 0)
})

test('poolAccessDetail lists every raised user except for a single holder', () => {
  assert.equal(poolAccessDetail([]), '')
  assert.equal(poolAccessDetail(leveledPool([['alice', 'high']]).access_levels), '')
  assert.equal(poolAccessDetail(leveledPool([['alice', 'exclusive'], ['bob', 'high']]).access_levels), '')
  assert.equal(
    poolAccessDetail(leveledPool([['alice', 'high'], ['bob', 'top']]).access_levels),
    'alice: High, bob: Top.',
  )
})

test('overallAccess of a paused user is paused in every pool', () => {
  const until = '2026-01-01T13:00:00Z'
  assert.deepEqual(overallAccess({ pause: { until }, pools: [] }), {
    access: 'paused',
    available_at: until,
  })
})
