import assert from 'node:assert/strict'
import { test } from 'node:test'

import { apiDuration, durationWords, parseDuration, windowID } from '../src/durations.ts'
import { matchesAny, matchesPattern, patternForSearch, togglePattern } from '../src/modelPatterns.ts'
import { freeID, idFromName, isValidID, sameAddress, withScheme } from '../src/upstreams.ts'

// The same rules as TestOffersModel in internal/config/upstream_test.go.
test('matchesPattern has the rules of the API', () => {
  for (const [pattern, name, want] of [
    ['openai/*', 'openai/gpt-5', true],
    ['openai/*', 'x/openai/gpt-5', false],
    ['*:free', 'meta/llama:free', true],
    ['*:free', 'meta/llama:free2', false],
    ['*gpt*mini*', 'openai/GPT-5-mini-high', true],
    ['*gpt*mini*', 'openai/mini-gpt', false],
    ['a*a', 'a', false],
    ['exact', 'exact', true],
    ['Exact', 'eXact', true],
    ['exact', 'exact2', false],
    ['*', 'anything', true],
  ]) {
    assert.equal(matchesPattern(pattern, name), want, `${pattern} ${name}`)
  }
  assert.equal(matchesAny([], 'a'), false)
})

test('a search becomes a pattern for what it shows', () => {
  assert.equal(patternForSearch(' claude '), '*claude*')
  assert.equal(patternForSearch('openai/*'), 'openai/*')
  assert.deepEqual(togglePattern(['a'], 'b'), ['a', 'b'])
  assert.deepEqual(togglePattern(['a', 'B'], 'b'), ['a'])
})

test('durations of the API', () => {
  assert.equal(parseDuration('168h0m0s'), 7 * 86400)
  assert.equal(parseDuration('1h30m'), 5400)
  assert.equal(parseDuration('500ms'), 0.5)
  assert.equal(parseDuration('1m0.5s'), 60.5)
  assert.equal(parseDuration(undefined), 0)
  assert.equal(apiDuration(5400), '90m')
  assert.equal(apiDuration(0), '0s')
  assert.equal(durationWords(86400), '1 day')
  assert.equal(durationWords(5400), '1.5 hours')
  assert.equal(windowID(7 * 86400), '7d')
  assert.equal(windowID(5 * 3600), '5h')
})

test('names become IDs like in the API', () => {
  assert.equal(idFromName("  Alice's Mac! "), 'alice_s_mac')
  assert.equal(freeID('Alice', 'user', ['alice', 'alice_2']), 'alice_3')
  assert.equal(freeID('???', 'user', []), 'user')
  assert.equal(isValidID('a_1'), true)
  assert.equal(isValidID('A-1'), false)
})

test('sameAddress ignores what does not change the address', () => {
  assert.equal(withScheme('10.0.0.2:8000'), 'http://10.0.0.2:8000')
  assert.equal(sameAddress('10.0.0.2:8000', 'http://10.0.0.2:8000/'), true)
  assert.equal(sameAddress('http://a/v1', 'http://a'), true)
  assert.equal(sameAddress('http://a/api', 'http://a'), false)
})
