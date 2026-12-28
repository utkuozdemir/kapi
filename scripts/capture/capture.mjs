// Takes the pictures and the recording for the README from kapi in demo mode.
//
//   node capture.mjs <kapi binary> <output directory>

import { execFileSync, spawn } from 'node:child_process'
import { mkdirSync, mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { setTimeout as sleep } from 'node:timers/promises'

import { chromium } from 'playwright-core'

const [binary, out] = process.argv.slice(2)
const proxy = '127.0.0.1:18280'
const admin = '127.0.0.1:18290'
const waiting = 'Waiting for memory'

const framesPerSecond = 5
const secondsAfterLoading = 3 // how long the recording goes on after the memory bar shows the new model
const longestRecording = 60
const attempts = 3 // an answer can be over before the next poll of the memory use
const playbackSpeed = 2

const pages = {
  usage: '/usage',
  users: '/users',
  models: '/models',
  portal: '/?preview=bob',
}

function ffmpeg(...args) {
  execFileSync('ffmpeg', ['-y', '-loglevel', 'error', ...args], { stdio: 'inherit' })
}

// The UI has few colors, so a palette makes the files much smaller.
function toPalette(from, to) {
  const filter = 'split[a][b];[a]palettegen=max_colors=192[p];[b][p]paletteuse=dither=none'
  ffmpeg('-i', from, '-vf', filter, '-compression_level', '100', to)
}

async function open(page, path) {
  await page.goto(`http://${admin}${path}`)
  await page.waitForLoadState('networkidle')
  await page.evaluate(() => document.fonts.ready) // bundled fonts, so pictures do not use the fallback font
  await page.addStyleTag({ content: '.footer { display: none }' }) // it shows the version of a local build
  await sleep(1500) // chart animations
}

// Returns the user whose request waits for memory while other requests run.
async function waitingUser(page, minRequests = 2) {
  for (let i = 0; i < 600; i++) {
    const rows = await liveRequests(page)
    const row = rows.find((r) => r.includes(waiting))
    if (row && rows.length >= minRequests && rows.some((r) => r.includes('Streaming'))) {
      return row.split(/\s/)[0]
    }
    await sleep(200)
  }
  throw new Error('no request waited for memory')
}

async function liveRequests(page) {
  return page.locator('.card, section', { hasText: 'Live requests' }).last().locator('tbody tr').allInnerTexts()
}

async function modelInMemory(page, model) {
  const memory = await page.locator('section', { has: page.getByRole('heading', { name: 'Memory' }) }).last().innerText()
  return memory.includes(model.split('/').pop().slice(0, 12)) // long names are cut off
}

// Returns false when the model of the waiting user did not appear in memory in time.
async function record(page, dir) {
  const user = await waitingUser(page)
  const model = (await liveRequests(page)).find((r) => r.startsWith(user)).split(/\s+/)[2]
  let loadedAt = 0
  for (let frame = 0; frame < longestRecording * framesPerSecond; frame++) {
    const next = sleep(1000 / framesPerSecond)
    await page.screenshot({ path: join(dir, `frame-${String(frame).padStart(4, '0')}.png`) })
    const row = (await liveRequests(page)).find((r) => r.startsWith(user))
    if (!loadedAt && row?.includes('Streaming') && (await modelInMemory(page, model))) {
      loadedAt = frame
    }
    if (loadedAt && frame - loadedAt >= secondsAfterLoading * framesPerSecond) {
      break
    }
    await next
  }
  if (!loadedAt) {
    return false
  }
  const filter = 'split[a][b];[a]palettegen=max_colors=96:stats_mode=diff[p];[b][p]paletteuse=dither=none:diff_mode=rectangle'
  ffmpeg('-framerate', String(framesPerSecond * playbackSpeed), '-i', join(dir, 'frame-%04d.png'), '-vf', filter, join(out, 'demo.gif'))
  return true
}

const work = mkdtempSync(join(tmpdir(), 'kapi-capture-'))
const browser = await chromium.launch({ channel: 'chrome' })
const kapi = spawn(binary, ['--demo', '--proxy-listen', proxy, '--admin-listen', admin], { stdio: 'ignore' })
try {
  mkdirSync(out, { recursive: true })
  const context = await browser.newContext({
    viewport: { width: 1280, height: 920 },
    deviceScaleFactor: 2,
    colorScheme: 'dark',
  })
  const page = await context.newPage()
  for (let i = 0; i < 50; i++) {
    if (await fetch(`http://${admin}/healthz`).then((r) => r.ok, () => false)) {
      break
    }
    await sleep(200)
  }

  await open(page, '/')
  // Open announcements leave no space for the live requests.
  for (const title of await page.locator('.announcement-title').all()) {
    await title.click()
  }
  await sleep(12_000) // the memory use is polled every 10 seconds
  const manyLoaded = page.getByText(/[6-9] \/ \d+ loaded$/)
  do {
    await manyLoaded.waitFor({ timeout: 60_000 })
    await waitingUser(page, 3)
  } while (!(await manyLoaded.isVisible()))
  await page.screenshot({ path: join(work, 'overview.png') })
  toPalette(join(work, 'overview.png'), join(out, 'overview.png'))

  const recording = await browser.newPage({
    viewport: { width: 1100, height: 620 },
    deviceScaleFactor: 2,
    colorScheme: 'dark',
  })
  await open(recording, '/')
  // The memory and the live requests do not fit into the recording together with the pools above them.
  await recording.getByRole('heading', { name: 'Memory' }).evaluate((h) => {
    window.scrollTo(0, h.closest('section').getBoundingClientRect().top + window.scrollY - 12)
  })
  let recorded = false
  for (let i = 0; i < attempts && !recorded; i++) {
    rmSync(work, { recursive: true })
    mkdirSync(work)
    recorded = await record(recording, work)
  }
  if (!recorded) {
    throw new Error(`no model was loaded in ${attempts} recordings`)
  }

  for (const [name, path] of Object.entries(pages)) {
    await open(page, path)
    await page.screenshot({ path: join(work, `${name}.png`) })
    toPalette(join(work, `${name}.png`), join(out, `${name}.png`))
  }
} finally {
  await browser.close()
  kapi.kill()
  rmSync(work, { recursive: true })
}
