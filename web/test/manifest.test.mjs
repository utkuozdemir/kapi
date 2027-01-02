import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import test from 'node:test'

test('the HTML links the web app manifest', async () => {
  const html = await readFile(new URL('../index.html', import.meta.url), 'utf8')
  assert.match(html, /<link rel="manifest" href="%BASE_URL%manifest\.webmanifest">/)
})
