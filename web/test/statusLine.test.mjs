import assert from 'node:assert/strict'
import { test } from 'node:test'

import { memberAccessText, raisedAccess, requestsText } from '../src/statusLine.ts'

const pool = (id, ...levels) => ({
  id,
  name: id.toUpperCase(),
  access_levels: levels.map(([user, level]) => ({ user, user_name: user, level })),
})
const status = (running, queue, pools, maintenance = false) => ({
  maintenance: { enabled: maintenance },
  requests: Array.from({ length: running }, (_, id) => ({ id })),
  queue: queue.map((p, id) => ({ id, pool: p })),
  pools,
})

test('requestsText names the pool only when there are several', () => {
  const two = [pool('a'), pool('b')]
  assert.equal(requestsText(status(0, [], two)), 'No requests running')
  assert.equal(requestsText(status(1, ['a', 'a'], two)), '1 request running, 2 waiting on A')
  assert.equal(requestsText(status(2, ['a', 'b'], two)), '2 requests running, 2 waiting on 2 pools')
  assert.equal(requestsText(status(2, ['a'], [pool('a')])), '2 requests running, 1 waiting')
})

test('requestsText during maintenance', () => {
  assert.equal(requestsText(status(0, [], [pool('a')], true)), 'Maintenance is on')
  assert.equal(requestsText(status(1, [], [pool('a')], true)), 'Maintenance is on, 1 request is finishing')
  assert.equal(requestsText(status(2, [], [pool('a')], true)), 'Maintenance is on, 2 requests are finishing')
})

test('raisedAccess names one user and counts several', () => {
  const text = (...pools) => raisedAccess(pools, 0)?.text
  assert.equal(text(pool('a', ['bob', 'low']), pool('b')), undefined)
  assert.equal(text(pool('a', ['alice', 'high']), pool('b')), 'alice has High access on A')
  assert.equal(text(pool('a', ['alice', 'high'])), 'alice has High access')
  assert.equal(text(pool('a', ['alice', 'high'], ['bob', 'top']), pool('b', ['bob', 'high'])), '2 users have raised access on 2 pools')
  assert.equal(raisedAccess([pool('a', ['alice', 'high'], ['bob', 'top'])], 0).held, undefined)
})

test('raisedAccess shows exclusive access first', () => {
  const got = raisedAccess([pool('a', ['bob', 'high']), pool('b', ['alice', 'exclusive'], ['carol', 'top'])], 0)
  assert.equal(got.text, 'Only alice can start requests on B')
  assert.equal(got.held.pool, 'b')
  assert.equal(got.more, true)
  assert.equal(raisedAccess([pool('b', ['alice', 'exclusive'], ['carol', 'top'])], 0).more, false)
})

test('memberAccessText tells the own levels and the pools on hold, without a name', () => {
  const a = { name: 'A', access: 'waiting', holder: 'alice' }
  const b = { name: 'B', access: 'high', access_level: { level: 'high' } }
  const open = { name: 'C', access: 'allowed' }
  assert.equal(memberAccessText([a, b, open], 0), 'Another user has Exclusive access on A. You have High access on B.')
  assert.equal(memberAccessText([b], 0), 'You have High access.')
  assert.equal(memberAccessText([open], 0), 'All allowed models are ready to use.')
})
