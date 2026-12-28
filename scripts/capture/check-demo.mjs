// Opens the browser demo once and fails when it does not start.
//
//   node check-demo.mjs <directory of the built demo>

import { createReadStream, existsSync } from 'node:fs'
import { createServer } from 'node:http'
import { extname, join } from 'node:path'

import { chromium } from 'playwright-core'

const site = process.argv[2]
const types = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css', '.png': 'image/png', '.svg': 'image/svg+xml', '.webmanifest': 'application/manifest+json' }

const server = createServer((req, res) => {
  const path = new URL(req.url, 'http://localhost').pathname.replace(/^\/kapi\//, '')
  const file = join(site, path || 'index.html')
  const found = existsSync(file)
  const served = found ? file : join(site, '404.html') // as GitHub Pages does
  res.writeHead(found ? 200 : 404, { 'Content-Type': types[extname(served)] ?? 'application/octet-stream' })
  createReadStream(served).pipe(res)
})
await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve))

const browser = await chromium.launch({ channel: 'chrome' })
try {
  const page = await browser.newPage()
  page.on('pageerror', (err) => {
    console.error(err)
    process.exitCode = 1
  })
  await page.goto(`http://127.0.0.1:${server.address().port}/kapi/users`)
  await page.getByRole('cell', { name: 'Carol' }).first().waitFor({ timeout: 60_000 })
  const open = (tab) =>
    page.getByRole('link', { name: tab }).or(page.getByRole('button', { name: tab })).first().click()
  await open('Overview')
  await page.getByText('Live requests').first().waitFor({ timeout: 10_000 })
  await open(/^Upstreams/)
  for (const pool of ['mac_studio', 'dgx_spark', 'openrouter']) {
    await page.locator(`#pool-${pool}`).waitFor({ timeout: 10_000 })
  }
  await page.locator('a.github-link[href="https://github.com/utkuozdemir/kapi"]').first().waitFor({ timeout: 10_000 })
  if (!process.exitCode) console.log('the demo works')
} finally {
  await browser.close()
  server.close()
}
