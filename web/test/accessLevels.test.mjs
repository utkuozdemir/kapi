import assert from 'node:assert/strict'
import { test } from 'node:test'

import { abortableRequests, raisedAccessLevels } from '../src/accessLevels.ts'

function status(levels, maintenance = false) {
  return {
    maintenance: { enabled: maintenance },
    pools: [{ id: 'default', access_levels: levels.map(([user, level]) => ({ user, user_name: user, level })) }],
    requests: ['alice', 'bob', 'carol'].map((user, i) => ({ id: i, user, pool: 'default' })),
  }
}

const abortableUsers = (s) => abortableRequests(s).map((r) => r.user)

test('abortableRequests keeps the requests of users above normal', () => {
  assert.deepEqual(abortableUsers(status([])), ['alice', 'bob', 'carol'])
  assert.deepEqual(abortableUsers(status([['alice', 'top'], ['bob', 'high'], ['carol', 'low']])), ['carol'])
})

test('abortableRequests keeps only the exclusive user', () => {
  assert.deepEqual(abortableUsers(status([['alice', 'exclusive'], ['bob', 'top']])), ['bob', 'carol'])
})

test('abortableRequests stops everything during maintenance', () => {
  assert.deepEqual(abortableUsers(status([['alice', 'exclusive']], true)), ['alice', 'bob', 'carol'])
})

test('raisedAccessLevels leaves out low', () => {
  assert.deepEqual(raisedAccessLevels(status([['alice', 'high'], ['bob', 'low']]).pools[0]).map((l) => l.user), ['alice'])
})
