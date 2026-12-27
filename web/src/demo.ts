// The demo on GitHub Pages: kapi itself runs in the page as WebAssembly, and fetch() calls go to it.

import { basePath } from './base'
import { REPOSITORY_URL } from './repository'

type KapiFetch = (method: string, path: string, contentType: string, body: string) => Promise<[number, string, string]>

interface GoRuntime {
  importObject: WebAssembly.Imports
  run(instance: WebAssembly.Instance): Promise<void>
}

declare global {
  interface Window {
    Go: new () => GoRuntime
    kapiFetch: KapiFetch
  }
}

const kapiPath = /^\/(api\/|metrics$|healthz$)/

export async function startDemo(): Promise<void> {
  const bar = document.createElement('div')
  bar.className = 'demo-bar'
  bar.textContent = 'Loading the demo...'
  document.body.prepend(bar)

  try {
    await loadScript(`${basePath}/wasm_exec.js`)
    const go = new window.Go()
    const wasm = await download(`${basePath}/kapi.wasm.gz`, (percent) => {
      bar.textContent = `Loading the demo... ${percent}%`
    })
    const { instance } = await WebAssembly.instantiateStreaming(wasm, go.importObject)
    void go.run(instance)
    await untilHealthy()
  } catch (err) {
    bar.textContent = `The demo could not start: ${err instanceof Error ? err.message : String(err)}`
    throw err
  }

  sendRequestsToKapi()
  bar.innerHTML =
    '<strong>Demo</strong> kapi runs inside this page. The users and the AI server are simulated, ' +
    'so change whatever you like. Reload to start again. ' +
    `<a href="${REPOSITORY_URL}">GitHub</a>`
}

function loadScript(src: string): Promise<void> {
  return new Promise((resolve, reject) => {
    const script = document.createElement('script')
    script.src = src
    script.onload = () => resolve()
    script.onerror = () => reject(new Error(`${src} did not load`))
    document.head.append(script)
  })
}

// GitHub Pages does not compress .wasm files, so the file is compressed already.
async function download(url: string, onProgress: (percent: number) => void): Promise<Response> {
  const res = await fetch(url)
  if (!res.ok || !res.body) {
    throw new Error(`${url} returned ${res.status}`)
  }
  const size = Number(res.headers.get('Content-Length'))
  let received = 0
  const progress = new TransformStream<Uint8Array<ArrayBuffer>, Uint8Array<ArrayBuffer>>({
    transform(chunk, controller) {
      received += chunk.length
      if (size > 0) {
        onProgress(Math.min(100, Math.round((received / size) * 100)))
      }
      controller.enqueue(chunk)
    },
  })
  const wasm = res.body.pipeThrough(progress).pipeThrough(new DecompressionStream('gzip'))
  return new Response(wasm, { headers: { 'Content-Type': 'application/wasm' } })
}

async function untilHealthy(): Promise<void> {
  for (let i = 0; i < 300; i++) {
    try {
      const [status] = await window.kapiFetch('GET', '/healthz', '', '')
      if (status === 200) {
        return
      }
    } catch {
      // not listening yet
    }
    await new Promise((resolve) => setTimeout(resolve, 100))
  }
  throw new Error('kapi did not answer')
}

function sendRequestsToKapi() {
  const realFetch = window.fetch.bind(window)
  window.fetch = async (input, init) => {
    const req = new Request(input, init)
    const url = new URL(req.url)
    if (url.origin !== window.location.origin || !kapiPath.test(url.pathname)) {
      return realFetch(input, init)
    }
    const [status, contentType, body] = await window.kapiFetch(
      req.method,
      url.pathname + url.search,
      req.headers.get('Content-Type') ?? '',
      await req.text(),
    )
    return new Response(status === 204 ? null : body, { status, headers: { 'Content-Type': contentType } })
  }

  // Links to the API and the metrics open as text, since no server is behind them.
  document.addEventListener('click', (event) => {
    const link = (event.target as Element).closest('a')
    const path = link?.getAttribute('href')?.slice(basePath.length) ?? ''
    if (!kapiPath.test(path)) {
      return
    }
    event.preventDefault()
    const tab = window.open('', '_blank') // browsers block it once the click is over
    void fetch(path)
      .then((res) => res.text())
      .then((text) => tab?.location.replace(URL.createObjectURL(new Blob([text], { type: 'text/plain' }))))
  })
}
