export interface MemoryModelInput {
  id: string
  state: 'loaded' | 'loading' | 'unloaded'
  memoryBytes?: number
}

export interface MemorySegment {
  key: string
  kind: 'model' | 'overhead'
  label: string
  modelId?: string
  state?: 'loaded' | 'loading'
  bytes: number
  widthPct: number
  shareOfLimitPct: number
  colorVar: string
}

export interface MemorySegmentLayout {
  segments: MemorySegment[]
  freeBytes: number
  freePct: number
  overheadBytes: number
  totalFilledPct: number
}

const MIN_OVERHEAD_BYTES = 64 * 1024 * 1024 // 64 MiB

export const MEMORY_SEGMENT_COLORS = [
  'var(--mem-seg-0)',
  'var(--mem-seg-1)',
  'var(--mem-seg-2)',
  'var(--mem-seg-3)',
  'var(--mem-seg-4)',
  'var(--mem-seg-5)',
] as const

export function shortSegmentLabel(modelId: string): string {
  const parts = modelId.split('/')
  const tail = parts[parts.length - 1] || modelId
  return tail.length > 26 ? `${tail.slice(0, 24)}..` : tail
}

// Returns the limit which the upstream reports, or the memory of its pool. A pool with more upstreams has no single bar,
// because each one would show the memory of the others as free.
export function memoryLimit(
  upstreamId: string,
  reported: number | undefined,
  pools: { upstreams: string[]; memory_bytes?: number }[],
): number | undefined {
  if (reported) {
    return reported
  }
  const pool = pools.find((p) => p.upstreams.includes(upstreamId))
  return pool?.upstreams.length === 1 ? pool.memory_bytes : undefined
}

export function buildMemorySegments(
  usedBytes: number,
  limitBytes: number,
  models: MemoryModelInput[],
): MemorySegmentLayout {
  const cap = limitBytes > 0 ? limitBytes : usedBytes
  const active = models
    .filter((m) => (m.state === 'loaded' || m.state === 'loading') && (m.memoryBytes ?? 0) > 0)
    .sort((a, b) => (b.memoryBytes ?? 0) - (a.memoryBytes ?? 0) || a.id.localeCompare(b.id))

  if (cap <= 0 || active.length === 0) {
    return {
      segments: [],
      freeBytes: limitBytes > usedBytes ? limitBytes - usedBytes : 0,
      freePct: limitBytes > 0 && limitBytes > usedBytes ? ((limitBytes - usedBytes) / limitBytes) * 100 : 0,
      overheadBytes: 0,
      totalFilledPct: cap > 0 ? Math.min(100, (usedBytes / cap) * 100) : 0,
    }
  }

  const modelSum = active.reduce((sum, m) => sum + (m.memoryBytes ?? 0), 0)
  const scaleFactor = usedBytes > 0 && modelSum > usedBytes ? usedBytes / modelSum : 1

  const segments: MemorySegment[] = active.map((m, idx) => {
    const bytes = m.memoryBytes ?? 0
    const scaledBytes = bytes * scaleFactor
    return {
      key: `model:${m.id}`,
      kind: 'model',
      label: shortSegmentLabel(m.id),
      modelId: m.id,
      state: m.state === 'loading' ? 'loading' : 'loaded',
      bytes,
      widthPct: (scaledBytes / cap) * 100,
      shareOfLimitPct: (bytes / cap) * 100,
      colorVar: MEMORY_SEGMENT_COLORS[idx % MEMORY_SEGMENT_COLORS.length] ?? '',
    }
  })

  const rawOverhead = usedBytes > modelSum ? usedBytes - modelSum : 0
  const overheadBytes = rawOverhead >= MIN_OVERHEAD_BYTES ? rawOverhead : 0
  if (overheadBytes > 0) {
    segments.push({
      key: 'overhead',
      kind: 'overhead',
      label: 'KV cache & overhead',
      bytes: overheadBytes,
      widthPct: (overheadBytes / cap) * 100,
      shareOfLimitPct: (overheadBytes / cap) * 100,
      colorVar: 'var(--mem-seg-overhead)',
    })
  }

  const totalWidth = segments.reduce((sum, s) => sum + s.widthPct, 0)
  if (totalWidth > 100) {
    const clampScale = 100 / totalWidth
    for (const seg of segments) {
      seg.widthPct *= clampScale
    }
  }

  const totalFilledPct = Math.min(100, segments.reduce((sum, s) => sum + s.widthPct, 0))
  const freeBytes = limitBytes > usedBytes ? limitBytes - usedBytes : 0
  const freePct = Math.max(0, 100 - totalFilledPct)

  return {
    segments,
    freeBytes,
    freePct,
    overheadBytes,
    totalFilledPct,
  }
}
