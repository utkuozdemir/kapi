import assert from 'node:assert/strict'
import { test } from 'node:test'

import { cancelableRequests, raisedAccessLevels, waitBlockers } from '../src/accessLevels.ts'

function status(levels, maintenance = false) {
  return {
    maintenance: { enabled: maintenance },
    pools: [{ id: 'default', access_levels: levels.map(([user, level]) => ({ user, user_name: user, level })) }],
    requests: ['alice', 'bob', 'carol'].map((user, i) => ({ id: i, user, pool: 'default' })),
  }
}

const abortableUsers = (s) => cancelableRequests(s).map((r) => r.user)

test('cancelableRequests keeps the requests of users above normal', () => {
  assert.deepEqual(abortableUsers(status([])), ['alice', 'bob', 'carol'])
  assert.deepEqual(abortableUsers(status([['alice', 'top'], ['bob', 'high'], ['carol', 'low']])), ['carol'])
})

test('cancelableRequests keeps only the exclusive user', () => {
  assert.deepEqual(abortableUsers(status([['alice', 'exclusive'], ['bob', 'top']])), ['bob', 'carol'])
})

test('cancelableRequests stops everything during maintenance', () => {
  assert.deepEqual(abortableUsers(status([['alice', 'exclusive']], true)), ['alice', 'bob', 'carol'])
})

test('raisedAccessLevels leaves out low', () => {
  assert.deepEqual(raisedAccessLevels(status([['alice', 'high'], ['bob', 'low']]).pools[0]).map((l) => l.user), ['alice'])
})

test('waitBlockers tells who and what a request waits for', () => {
  const pool = status([['alice', 'high']]).pools[0]
  const blocker = (user, state) => ({ user, user_name: user, model: 'mac/big', state })
  const lines = (...blockers) => waitBlockers({ user: 'bob', reason: 'memory', blockers }, pool)
  assert.deepEqual(lines(blocker('alice', 'kept'), blocker('carol', 'running')), [
    'mac/big is idle, but kept for alice (High)',
    'mac/big is in use by carol',
  ])
  assert.deepEqual(lines(blocker('bob', 'recent')), ['mac/big was just used by the same user'])
  assert.deepEqual(lines(blocker('carol', 'next')), ['carol is next, with mac/big'])
  assert.deepEqual(waitBlockers({ user: 'bob', reason: 'slot' }, pool), [])
  assert.deepEqual(
    waitBlockers({ user: 'bob', reason: 'exclusive' }, status([['alice', 'exclusive']]).pools[0]),
    ['alice has exclusive access'],
  )
})
