export interface ConnectModelCapabilities {
  tools?: boolean
  reasoning?: boolean
  vision?: boolean
}

export interface ConnectModelScores {
  overall?: number
  coding?: number
  general?: number
  source?: string
  rank?: number
  scored_total?: number
}

export interface ConnectModel {
  id: string
  short_name?: string
  kind?: string
  upstream?: string
  tags?: string[]
  scores?: ConnectModelScores
  context_window?: number
  max_output_tokens?: number
  capabilities?: ConnectModelCapabilities
  member_enabled?: boolean
  admin_only?: boolean
  member_access_changed_at?: string
  disabled_since?: string
}

// The name which clients use in requests.
export function connectModelName(m: ConnectModel): string {
  return m.short_name ?? m.id
}

export type ConnectAuthMode = 'trusted' | 'api_key'

export interface ConnectTarget {
  baseURL: string
  anthropicBaseURL: string
  authMode: ConnectAuthMode
  apiKey: string
}

export function deriveAnthropicBaseURL(baseURL: string): string {
  const trimmed = baseURL.trim().replace(/\/+$/, '')
  if (trimmed.endsWith('/openai/v1')) {
    return trimmed.slice(0, -'/openai/v1'.length)
  }
  if (trimmed.endsWith('/v1')) {
    return trimmed.slice(0, -'/v1'.length)
  }
  return trimmed
}

export function makeConnectTarget(rawBaseURL: string, authMode: ConnectAuthMode): ConnectTarget {
  const baseURL = rawBaseURL.trim().replace(/\/+$/, '')
  return {
    baseURL,
    anthropicBaseURL: deriveAnthropicBaseURL(baseURL),
    authMode,
    apiKey: authMode === 'api_key' ? 'YOUR_API_KEY' : 'kapi',
  }
}

export function isOcrTagged(model: ConnectModel): boolean {
  return Boolean(model.tags?.some((tag) => tag.trim().toLowerCase() === 'ocr'))
}

export function formatContextWindow(tokens?: number): string | undefined {
  if (!tokens || tokens <= 0) {
    return undefined
  }
  if (tokens >= 1_048_576 && tokens % 1_048_576 === 0) {
    return `${tokens / 1_048_576}M ctx`
  }
  if (tokens >= 1024) {
    return `${Math.round(tokens / 1024)}k ctx`
  }
  return `${tokens} ctx`
}

export function eligibleChatModels(models: ConnectModel[]): ConnectModel[] {
  return models
    .filter((m) => m.kind === 'chat')
    .slice()
    .sort((a, b) => {
      const aOcr = isOcrTagged(a) ? 1 : 0
      const bOcr = isOcrTagged(b) ? 1 : 0
      if (aOcr !== bOcr) {
        return aOcr - bOcr
      }
      const aPrimary = a.scores?.coding ?? a.scores?.overall ?? -1
      const bPrimary = b.scores?.coding ?? b.scores?.overall ?? -1
      if (aPrimary !== bPrimary) {
        return bPrimary - aPrimary
      }
      const aOverall = a.scores?.overall ?? -1
      const bOverall = b.scores?.overall ?? -1
      if (aOverall !== bOverall) {
        return bOverall - aOverall
      }
      return a.id.localeCompare(b.id)
    })
}

export function defaultChatModelId(models: ConnectModel[]): string {
  const chat = eligibleChatModels(models)
  return chat.length > 0 ? chat[0].id : ''
}

export function defaultOpenCodeModelIds(models: ConnectModel[]): string[] {
  const chat = eligibleChatModels(models)
  const nonOcr = chat.filter((m) => !isOcrTagged(m))
  const chosen = nonOcr.length > 0 ? nonOcr : chat
  return chosen.map((m) => m.id)
}

export function reconcileSelectedIds(prev: string[] | null, chatModels: ConnectModel[]): string[] {
  if (prev === null) {
    return defaultOpenCodeModelIds(chatModels)
  }
  const allowed = new Set(chatModels.map((m) => m.id))
  return prev.filter((id) => allowed.has(id))
}

export function posixSingleQuote(value: string): string {
  return `'${value.replace(/'/g, "'\\''")}'`
}

export function tomlString(value: string): string {
  return JSON.stringify(value)
}

interface OpenCodeModelEntry {
  name: string
  capabilities?: {
    tools?: boolean
    reasoning?: { supported: boolean }
    input?: string[]
  }
  limit?: {
    context?: number
    output?: number
  }
}

function buildOpenCodeModelEntry(m: ConnectModel): OpenCodeModelEntry {
  const entry: OpenCodeModelEntry = { name: connectModelName(m) }

  if (m.capabilities) {
    const caps: NonNullable<OpenCodeModelEntry['capabilities']> = {}
    if (m.capabilities.tools !== undefined) {
      caps.tools = m.capabilities.tools
    }
    if (m.capabilities.reasoning !== undefined) {
      caps.reasoning = { supported: m.capabilities.reasoning }
    }
    if (m.capabilities.vision === true) {
      caps.input = ['text', 'image']
    }
    if (Object.keys(caps).length > 0) {
      entry.capabilities = caps
    }
  }

  const limit: NonNullable<OpenCodeModelEntry['limit']> = {}
  if (m.context_window && m.context_window > 0) {
    limit.context = m.context_window
  }
  if (m.max_output_tokens && m.max_output_tokens > 0) {
    limit.output = m.max_output_tokens
  }
  if (Object.keys(limit).length > 0) {
    entry.limit = limit
  }

  return entry
}

export function buildOpenCodeConfig(
  target: ConnectTarget,
  selectedModels: ConnectModel[],
  mode: 'merge' | 'full',
): string {
  const models: Record<string, OpenCodeModelEntry> = {}
  for (const m of selectedModels) {
    models[connectModelName(m)] = buildOpenCodeModelEntry(m)
  }

  const provider = {
    name: 'kapi',
    package: '@opencode/ai/providers/openai-compatible',
    settings: {
      baseURL: target.baseURL,
      apiKey: target.apiKey,
    },
    models,
  }

  if (mode === 'full') {
    return JSON.stringify(
      {
        $schema: 'https://opencode.ai/config.json',
        providers: {
          kapi: provider,
        },
      },
      null,
      2,
    )
  }

  const snippet = JSON.stringify({ kapi: provider }, null, 2)
  const lines = snippet.split('\n')
  return lines.slice(1, -1).map((line) => line.replace(/^ {2}/, '')).join('\n')
}

// Claude Code does not read the limits of a model from the proxy.
function claudeCodeLimits(model: ConnectModel): Record<string, string> {
  const env: Record<string, string> = {}
  if (model.context_window) {
    env.CLAUDE_CODE_MAX_CONTEXT_TOKENS = String(model.context_window)
  }
  if (model.max_output_tokens) {
    env.CLAUDE_CODE_MAX_OUTPUT_TOKENS = String(model.max_output_tokens)
  }
  return env
}

export function buildClaudeCodeShell(target: ConnectTarget, model: ConnectModel): string {
  const qOrigin = posixSingleQuote(target.anthropicBaseURL)
  const qKey = posixSingleQuote(target.apiKey)
  const qModel = posixSingleQuote(connectModelName(model))
  return [
    'unset ANTHROPIC_API_KEY',
    `ANTHROPIC_BASE_URL=${qOrigin} \\`,
    `ANTHROPIC_AUTH_TOKEN=${qKey} \\`,
    `ANTHROPIC_MODEL=${qModel} \\`,
    `ANTHROPIC_DEFAULT_HAIKU_MODEL=${qModel} \\`,
    `ANTHROPIC_DEFAULT_SONNET_MODEL=${qModel} \\`,
    `ANTHROPIC_DEFAULT_OPUS_MODEL=${qModel} \\`,
    `CLAUDE_CODE_SUBAGENT_MODEL=${qModel} \\`,
    ...Object.entries(claudeCodeLimits(model)).map(([key, value]) => `${key}=${value} \\`),
    'CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1 \\',
    'claude',
  ].join('\n')
}

export function buildClaudeCodeSettings(target: ConnectTarget, model: ConnectModel): string {
  return JSON.stringify(
    {
      env: {
        ANTHROPIC_API_KEY: '',
        ANTHROPIC_BASE_URL: target.anthropicBaseURL,
        ANTHROPIC_AUTH_TOKEN: target.apiKey,
        ANTHROPIC_MODEL: connectModelName(model),
        ANTHROPIC_DEFAULT_HAIKU_MODEL: connectModelName(model),
        ANTHROPIC_DEFAULT_SONNET_MODEL: connectModelName(model),
        ANTHROPIC_DEFAULT_OPUS_MODEL: connectModelName(model),
        CLAUDE_CODE_SUBAGENT_MODEL: connectModelName(model),
        ...claudeCodeLimits(model),
        CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC: '1',
      },
    },
    null,
    2,
  )
}

export function buildCodexConfig(
  target: ConnectTarget,
  model: ConnectModel,
): { topOfFile: string; providerTable: string; envHint?: string } {
  const lines = [
    '[model_providers.kapi]',
    'name = "kapi"',
    `base_url = ${tomlString(target.baseURL)}`,
    'wire_api = "responses"',
  ]
  let envHint: string | undefined
  if (target.authMode === 'api_key') {
    lines.push('env_key = "KAPI_API_KEY"')
    envHint = `export KAPI_API_KEY=${posixSingleQuote(target.apiKey)}`
  }
  const topOfFile = ['model_provider = "kapi"', `model = ${tomlString(connectModelName(model))}`]
  if (model.context_window) {
    topOfFile.push(`model_context_window = ${model.context_window}`)
  }
  return {
    topOfFile: topOfFile.join('\n'),
    providerTable: lines.join('\n'),
    envHint,
  }
}

export function buildQuickTestCommands(
  target: ConnectTarget,
  chatModelId: string,
): { statusCmd: string; modelsCmd: string; chatCmd?: string } {
  const authHeader =
    target.authMode === 'api_key'
      ? ` -H ${posixSingleQuote(`Authorization: Bearer ${target.apiKey}`)}`
      : ''
  const statusCmd = `curl -fsS${authHeader} ${posixSingleQuote(`${target.baseURL}/kapi/status`)}`
  const modelsCmd = `curl -fsS${authHeader} ${posixSingleQuote(`${target.baseURL}/models`)}`
  if (!chatModelId) {
    return { statusCmd, modelsCmd }
  }
  const payload = JSON.stringify({
    model: chatModelId,
    messages: [{ role: 'user', content: 'Say hello in one sentence.' }],
    max_tokens: 64,
  })
  const chatLines = [`curl -fsS ${posixSingleQuote(`${target.baseURL}/chat/completions`)} \\`]
  if (target.authMode === 'api_key') {
    chatLines.push(`  -H ${posixSingleQuote(`Authorization: Bearer ${target.apiKey}`)} \\`)
  }
  chatLines.push("  -H 'Content-Type: application/json' \\")
  chatLines.push(`  -d ${posixSingleQuote(payload)}`)
  return { statusCmd, modelsCmd, chatCmd: chatLines.join('\n') }
}

const NON_CHAT_ENDPOINTS: Record<string, string> = {
  embedding: 'POST /v1/embeddings',
  image: 'POST /v1/images/generations, POST /v1/images/edits',
  audio: 'POST /v1/audio/transcriptions (STT), POST /v1/audio/speech (TTS)',
  rerank: 'POST /v1/rerank',
  decision: 'POST /v1/systemone',
}

const NON_CHAT_ORDER = ['embedding', 'image', 'audio', 'rerank', 'decision']

export function nonChatEndpointRows(
  models: ConnectModel[],
): Array<{ kind: string; endpoints: string; models: string[] }> {
  const grouped = new Map<string, string[]>()
  for (const m of models) {
    if (!m.kind || m.kind === 'chat') {
      continue
    }
    const list = grouped.get(m.kind) ?? []
    list.push(connectModelName(m))
    grouped.set(m.kind, list)
  }

  const rows: Array<{ kind: string; endpoints: string; models: string[] }> = []
  for (const kind of NON_CHAT_ORDER) {
    const ids = grouped.get(kind)
    if (ids && ids.length > 0) {
      rows.push({
        kind,
        endpoints: NON_CHAT_ENDPOINTS[kind] ?? '',
        models: ids.slice().sort((a, b) => a.localeCompare(b)),
      })
    }
  }
  return rows
}
