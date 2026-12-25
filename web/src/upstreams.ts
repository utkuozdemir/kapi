import type { components } from './api.gen'

export type UpstreamType = components['schemas']['UpstreamType']

export interface UpstreamKind {
  type: UpstreamType
  label: string
  hint: string
  address?: string // an example for an AI server at home, providers have a fixed address
  keyPage?: string
}

export const OWN_UPSTREAMS: UpstreamKind[] = [
  { type: 'omlx', label: 'oMLX', hint: 'Apple silicon', address: 'http://192.168.1.20:8000' },
  { type: 'ollama', label: 'Ollama', hint: 'Any machine', address: 'http://192.168.1.20:11434' },
  { type: 'lmstudio', label: 'LM Studio', hint: 'Any machine', address: 'http://192.168.1.20:1234' },
  { type: 'llamacpp', label: 'llama.cpp', hint: 'llama-server', address: 'http://192.168.1.20:8080' },
  { type: 'vllm', label: 'vLLM', hint: 'GPU machines', address: 'http://192.168.1.20:8000' },
  { type: 'sglang', label: 'SGLang', hint: 'GPU machines', address: 'http://192.168.1.20:30000' },
  { type: 'generic', label: 'Other', hint: 'OpenAI API', address: 'http://192.168.1.20:8000' },
]

export const PROVIDERS: UpstreamKind[] = [
  { type: 'openrouter', label: 'OpenRouter', hint: 'Models of many companies', keyPage: 'https://openrouter.ai/settings/keys' },
  { type: 'openai', label: 'OpenAI', hint: 'GPT models', keyPage: 'https://platform.openai.com/api-keys' },
  { type: 'anthropic', label: 'Anthropic', hint: 'Claude models', keyPage: 'https://console.anthropic.com/settings/keys' },
  { type: 'google', label: 'Google', hint: 'Gemini models', keyPage: 'https://aistudio.google.com/apikey' },
]

export function upstreamKind(type: string | null | undefined): UpstreamKind | undefined {
  return [...OWN_UPSTREAMS, ...PROVIDERS].find((k) => k.type === type)
}

export function isProvider(type: string | undefined): boolean {
  return PROVIDERS.some((k) => k.type === type)
}

// People type "192.168.1.20:8000". The API needs the scheme.
export function withScheme(address: string): string {
  const trimmed = address.trim()
  return !trimmed || trimmed.includes('://') ? trimmed : `http://${trimmed}`
}

// The same address in the sense of SameAddress in internal/config/upstream.go, which decides whether a saved API key stays.
export function sameAddress(a: string, b: string): boolean {
  const base = (raw: string) => {
    try {
      const u = new URL(withScheme(raw))
      return `${u.origin}${u.pathname.replace(/\/+$/, '') || '/v1'}`
    } catch {
      return raw
    }
  }
  return base(a) === base(b)
}

// Two upstreams with the same host run on the same machine.
export function sameHost(a: string, b: string): boolean {
  try {
    return new URL(withScheme(a)).hostname === new URL(withScheme(b)).hostname
  } catch {
    return false
  }
}

// The same as IDFromName in internal/config/upstream.go.
export function idFromName(name: string): string {
  return name.toLowerCase().replace(/[^a-z0-9]+/g, '_').replace(/^_+|_+$/g, '')
}

export function freeID(name: string, fallback: string, taken: string[]): string {
  const base = idFromName(name) || fallback
  let id = base
  for (let n = 2; taken.includes(id); n++) {
    id = `${base}_${n}`
  }
  return id
}

export function isValidID(id: string): boolean {
  return /^[a-z0-9]+(_[a-z0-9]+)*$/.test(id)
}
