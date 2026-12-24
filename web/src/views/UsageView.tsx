import { useCallback, useEffect, useMemo, useRef, useState } from 'preact/hooks'

import {
  getSharedUsage,
  getUsage,
  type SharedUsageReport,
  type Status,
  type UsageGroupBy,
  type UsageRange,
  type UsageReport,
} from '../api'
import { Chart, readChartTheme, type ECOption } from '../components/Chart'
import { useResolvedThemeVersion } from '../theme'
import { InfoTip } from '../components/InfoTip'
import { KindPill } from '../components/KindPill'
import { UsageInsightsPanels } from '../components/UsageInsightsPanels'
import { RhythmHeatmap } from '../components/RhythmHeatmap'
import { exportJSON } from '../exportData'
import {
  denialReasonLabel,
  formatAge,
  formatDelta,
  formatDurationSeconds,
  formatNumber,
  formatPercent,
  formatTokens,
} from '../format'
import {
  getMyUsage,
  getPortalSharedUsage,
  type MemberStatus,
  type PortalUsageGroupBy,
} from '../portalApi'

interface UsageViewProps {
  status?: Status
  portalStatus?: MemberStatus
  previewMode?: boolean
  search: string
  onNavigate: (to: string, replace?: boolean) => void
}

type TimelineMetric = 'tokens' | 'requests' | 'cache' | 'active' | 'ttft' | 'decode' | 'issues'
type LeaderboardMetric = 'tokens' | 'active' | 'requests'
type ModelChartMetric = 'decode' | 'ttft' | 'tokens'

const RANGES: { value: UsageRange; label: string }[] = [
  { value: '6h', label: '6h' },
  { value: '24h', label: '24h' },
  { value: '7d', label: '7d' },
  { value: '30d', label: '30d' },
]

const GROUP_BYS: { value: UsageGroupBy; label: string }[] = [
  { value: 'user', label: 'User' },
  { value: 'model', label: 'Model' },
  { value: 'client', label: 'Client' },
  { value: 'kind', label: 'Kind' },
  { value: 'endpoint', label: 'Endpoint' },
]

const PORTAL_GROUP_BYS: { value: PortalUsageGroupBy; label: string }[] = [
  { value: 'model', label: 'Model' },
  { value: 'client', label: 'Client' },
  { value: 'kind', label: 'Kind' },
  { value: 'endpoint', label: 'Endpoint' },
]

const KIND_OPTIONS = ['chat', 'embedding', 'image', 'audio', 'rerank', 'decision']

const ENDPOINT_OPTIONS = [
  '/v1/chat/completions',
  '/v1/responses',
  '/v1/messages',
  '/v1/completions',
  '/v1/embeddings',
  '/v1/rerank',
  '/v1/systemone',
  '/v1/audio/transcriptions',
  '/v1/audio/speech',
  '/v1/images/generations',
  '/v1/images/edits',
]

const KIND_COLORS: Record<string, string> = {
  chat: '#58a6ff',
  embedding: '#39c5cf',
  rerank: '#79c0ff',
  audio: '#bc8cff',
  image: '#d29922',
  decision: '#3fb950',
}

interface ParsedUsageParams {
  range: UsageRange
  groupBy: UsageGroupBy
  user: string
  client: string
  model: string
  kind: string
  endpoint: string
  stream: '' | 'true' | 'false'
  shared: boolean
  previewUser: string
  timelineMetric: TimelineMetric
  leaderMetric: LeaderboardMetric
  modelMetric: ModelChartMetric
}

function parseParams(search: string, isPortal: boolean): ParsedUsageParams {
  const p = new URLSearchParams(search)
  const rawRange = p.get('range')
  const range: UsageRange =
    rawRange === '6h' || rawRange === '24h' || rawRange === '30d' ? rawRange : '7d'
  const rawGroup = p.get('group_by')
  const defaultGroup: UsageGroupBy = isPortal ? 'model' : 'user'
  const groupBy: UsageGroupBy =
    rawGroup === 'model' || rawGroup === 'client' || rawGroup === 'kind' || rawGroup === 'endpoint'
      ? rawGroup
      : !isPortal && rawGroup === 'user'
        ? 'user'
        : defaultGroup
  const rawStream = p.get('stream')
  const stream: '' | 'true' | 'false' =
    rawStream === 'true' || rawStream === 'false' ? rawStream : ''
  const rawTimeline = p.get('timeline')
  const timelineMetric: TimelineMetric =
    rawTimeline === 'requests' ||
    rawTimeline === 'cache' ||
    rawTimeline === 'active' ||
    rawTimeline === 'ttft' ||
    rawTimeline === 'decode' ||
    rawTimeline === 'issues'
      ? rawTimeline
      : 'tokens'
  const rawLeader = p.get('leader')
  const leaderMetric: LeaderboardMetric =
    rawLeader === 'requests' || rawLeader === 'active' ? rawLeader : 'tokens'
  const rawModelMetric = p.get('models_metric')
  const modelMetric: ModelChartMetric =
    rawModelMetric === 'ttft' || rawModelMetric === 'tokens' ? rawModelMetric : 'decode'
  return {
    range,
    groupBy,
    user: isPortal ? '' : (p.get('user') ?? ''),
    client: p.get('client') ?? '',
    model: p.get('model') ?? '',
    kind: p.get('kind') ?? '',
    endpoint: p.get('endpoint') ?? '',
    stream,
    shared: p.get('shared') === '1',
    previewUser: isPortal ? '' : (p.get('as') ?? ''),
    timelineMetric,
    leaderMetric,
    modelMetric,
  }
}

function buildUsageSearch(params: ParsedUsageParams, isPortal: boolean): string {
  const p = new URLSearchParams()
  const defaultGroup: UsageGroupBy = isPortal ? 'model' : 'user'
  if (params.range !== '7d') p.set('range', params.range)
  if (params.groupBy !== defaultGroup) p.set('group_by', params.groupBy)
  if (!isPortal && params.user) p.set('user', params.user)
  if (params.client) p.set('client', params.client)
  if (params.model) p.set('model', params.model)
  if (params.kind) p.set('kind', params.kind)
  if (params.endpoint) p.set('endpoint', params.endpoint)
  if (params.stream) p.set('stream', params.stream)
  if (params.shared) p.set('shared', '1')
  if (!isPortal && params.shared && params.previewUser) p.set('as', params.previewUser)
  if (params.timelineMetric !== 'tokens') p.set('timeline', params.timelineMetric)
  if (params.leaderMetric !== 'tokens') p.set('leader', params.leaderMetric)
  if (params.modelMetric !== 'decode') p.set('models_metric', params.modelMetric)
  const qs = p.toString()
  return qs ? `?${qs}` : ''
}

function formatBucketLabel(iso: string, range: UsageRange): string {
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) {
    return iso
  }
  if (range === '6h' || range === '24h') {
    return d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', hour12: false })
  }
  if (range === '7d') {
    return d.toLocaleDateString([], { weekday: 'short', hour: '2-digit', hour12: false })
  }
  return d.toLocaleDateString([], { month: 'short', day: 'numeric' })
}

function baseTooltip(theme: ReturnType<typeof readChartTheme>) {
  return {
    backgroundColor: theme.tipBg,
    borderColor: theme.line,
    borderWidth: 1,
    textStyle: { color: theme.text, fontSize: 12 },
    padding: [8, 11] as [number, number],
  }
}

function shortModelName(name: string): string {
  const parts = name.split('/')
  const tail = parts[parts.length - 1]
  return tail.length > 26 ? `${tail.slice(0, 24)}..` : tail
}

function buildModelLabels(models: { model: string }[]): string[] {
  const counts = new Map<string, number>()
  const shorts = models.map((m) => shortModelName(m.model))
  for (const s of shorts) {
    counts.set(s, (counts.get(s) ?? 0) + 1)
  }
  return models.map((m, i) => ((counts.get(shorts[i]) ?? 0) > 1 ? m.model : shorts[i]))
}

export function UsageView({ status, portalStatus, previewMode = false, search, onNavigate }: UsageViewProps) {
  const isPortal = Boolean(portalStatus)
  const portalUserId = portalStatus?.me.id ?? ''
  const availableModels = portalStatus ? portalStatus.models : (status?.models ?? [])
  const params = useMemo(() => parseParams(search, isPortal), [search, isPortal])
  const [adminReport, setAdminReport] = useState<UsageReport | null>(null)
  const [sharedReport, setSharedReport] = useState<SharedUsageReport | null>(null)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)

  const updateParams = useCallback(
    (patch: Partial<ParsedUsageParams>) => {
      const next = { ...params, ...patch }
      onNavigate(`/usage${buildUsageSearch(next, isPortal)}`, true)
    },
    [params, onNavigate, isPortal],
  )

  const timelineMetric = params.timelineMetric
  const leaderMetric = params.leaderMetric
  const modelMetric = params.modelMetric
  const setTimelineMetric = (next: TimelineMetric) => updateParams({ timelineMetric: next })
  const setLeaderMetric = (next: LeaderboardMetric) => updateParams({ leaderMetric: next })
  const setModelMetric = (next: ModelChartMetric) => updateParams({ modelMetric: next })
  const refreshCtrlRef = useRef<AbortController | null>(null)

  useEffect(() => {
    if (
      params.shared &&
      timelineMetric !== 'tokens' &&
      timelineMetric !== 'requests' &&
      timelineMetric !== 'cache'
    ) {
      updateParams({ timelineMetric: 'tokens' })
    }
  }, [params.shared, timelineMetric, updateParams])

  const tzOffsetMinutes = useMemo(() => -new Date().getTimezoneOffset(), [])

  const loadData = useCallback(
    async (signal?: AbortSignal) => {
      setLoading(true)
      try {
        if (params.shared) {
          const rep =
            isPortal && !previewMode
              ? await getPortalSharedUsage(params.range, signal, tzOffsetMinutes)
              : await getSharedUsage(
                  params.range,
                  isPortal ? portalUserId : (params.previewUser || undefined),
                  signal,
                  tzOffsetMinutes,
                )
          if (signal?.aborted) return
          setSharedReport(rep)
          setError(null)
        } else {
          const streamVal =
            params.stream === 'true' ? true : params.stream === 'false' ? false : undefined
          const rep =
            isPortal && !previewMode
              ? await getMyUsage(
                  {
                    range: params.range,
                    group_by: params.groupBy as PortalUsageGroupBy,
                    client: params.client || undefined,
                    model: params.model || undefined,
                    kind: params.kind || undefined,
                    endpoint: params.endpoint || undefined,
                    stream: streamVal,
                    tz_offset_minutes: tzOffsetMinutes,
                  },
                  signal,
                )
              : await getUsage(
                  {
                    range: params.range,
                    group_by: params.groupBy,
                    user: isPortal ? portalUserId : (params.user || undefined),
                    client: params.client || undefined,
                    model: params.model || undefined,
                    kind: params.kind || undefined,
                    endpoint: params.endpoint || undefined,
                    stream: streamVal,
                    tz_offset_minutes: tzOffsetMinutes,
                  },
                  signal,
                )
          if (signal?.aborted) return
          setAdminReport(rep)
          setError(null)
        }
      } catch (err: unknown) {
        if (signal?.aborted) return
        setError(err instanceof Error ? err.message : String(err))
      } finally {
        if (!signal?.aborted) {
          setLoading(false)
        }
      }
    },
    [
      isPortal,
      previewMode,
      portalUserId,
      tzOffsetMinutes,
      params.shared,
      params.range,
      params.groupBy,
      params.user,
      params.client,
      params.model,
      params.kind,
      params.endpoint,
      params.stream,
      params.previewUser,
    ],
  )

  useEffect(() => {
    refreshCtrlRef.current?.abort()
    const controller = new AbortController()
    refreshCtrlRef.current = controller
    void loadData(controller.signal)
    return () => controller.abort()
  }, [loadData])

  const handleRefresh = useCallback(() => {
    refreshCtrlRef.current?.abort()
    const controller = new AbortController()
    refreshCtrlRef.current = controller
    void loadData(controller.signal)
  }, [loadData])

  const themeVersion = useResolvedThemeVersion()
  const theme = useMemo(() => readChartTheme(), [params.shared, themeVersion]) // eslint-disable-line react-hooks/exhaustive-deps

  const activeReport = params.shared ? sharedReport : adminReport
  const summary = params.shared ? sharedReport?.server : adminReport?.summary
  const models = activeReport?.models ?? []
  const kinds = activeReport?.kinds ?? []

  const hasData =
    (summary?.requests ?? 0) > 0 ||
    (!params.shared && (adminReport?.summary.denied ?? 0) > 0) ||
    (params.shared && (sharedReport?.self?.rejections.length ?? 0) > 0)

  const historyTruncated = Boolean(
    activeReport?.oldest_at &&
      activeReport?.since &&
      Date.parse(activeReport.oldest_at) > Date.parse(activeReport.since),
  )

  const timelineOption = useMemo<ECOption>(() => {
    const tip = baseTooltip(theme)
    const isTokens = timelineMetric === 'tokens'

    if (params.shared) {
      const sts = sharedReport?.timeseries
      if (!sts || sts.timestamps.length === 0) {
        return {}
      }
      const labels = sts.timestamps.map((t) => formatBucketLabel(t, params.range))
      if (timelineMetric === 'cache') {
        const rates = sts.input_tokens.map((inTok, i) =>
          inTok <= 0 ? 0 : Math.round((sts.cache_read_tokens[i] / inTok) * 1000) / 10,
        )
        return {
          grid: { top: 20, right: 18, bottom: 28, left: 48 },
          tooltip: { ...tip, trigger: 'axis', valueFormatter: (v) => `${v}%` },
          xAxis: {
            type: 'category',
            data: labels,
            axisLine: { lineStyle: { color: theme.lineSubtle } },
            axisTick: { show: false },
            axisLabel: { color: theme.muted, fontSize: 11 },
          },
          yAxis: {
            type: 'value',
            min: 0,
            max: 100,
            splitLine: { lineStyle: { color: theme.lineSubtle } },
            axisLabel: { color: theme.muted, fontSize: 11, formatter: '{value}%' },
          },
          series: [
            {
              name: 'Server cache hit rate',
              type: 'line',
              data: rates,
              smooth: 0.35,
              showSymbol: false,
              symbolSize: 6,
              lineStyle: { width: 2.5, color: theme.ok },
              itemStyle: { color: theme.ok },
              areaStyle: {
                color: {
                  type: 'linear',
                  x: 0,
                  y: 0,
                  x2: 0,
                  y2: 1,
                  colorStops: [
                    { offset: 0, color: 'rgba(63, 185, 80, 0.28)' },
                    { offset: 1, color: 'rgba(63, 185, 80, 0.02)' },
                  ],
                },
              },
            },
          ],
        }
      }

      const selfTs = sharedReport?.self?.timeseries
      const sharedSeries: NonNullable<ECOption['series']> = [
        {
          name: isTokens ? 'Server tokens' : 'Server requests',
          type: 'bar',
          barMaxWidth: 28,
          itemStyle: { color: theme.info, borderRadius: [3, 3, 0, 0] },
          data: isTokens ? sts.tokens : sts.requests,
        },
      ]
      if (selfTs) {
        sharedSeries.push({
          name: 'You',
          type: 'line',
          smooth: 0.3,
          showSymbol: false,
          symbolSize: 6,
          lineStyle: { width: 2.5, color: theme.purple },
          itemStyle: { color: theme.purple },
          data: isTokens ? selfTs.tokens : selfTs.requests,
        })
      }

      return {
        grid: { top: selfTs ? 32 : 20, right: 16, bottom: 28, left: 54 },
        legend: selfTs
          ? {
              top: 0,
              left: 0,
              textStyle: { color: theme.muted, fontSize: 11 },
              itemWidth: 12,
              itemHeight: 8,
            }
          : undefined,
        tooltip: {
          ...tip,
          trigger: 'axis',
          axisPointer: { type: 'shadow' },
          valueFormatter: (v) => (isTokens ? formatTokens(Number(v)) : formatNumber(Number(v))),
        },
        xAxis: {
          type: 'category',
          data: labels,
          axisLine: { lineStyle: { color: theme.lineSubtle } },
          axisTick: { show: false },
          axisLabel: { color: theme.muted, fontSize: 11 },
        },
        yAxis: {
          type: 'value',
          splitLine: { lineStyle: { color: theme.lineSubtle } },
          axisLabel: {
            color: theme.muted,
            fontSize: 11,
            formatter: (val: number) => (isTokens ? formatTokens(val) : String(val)),
          },
        },
        series: sharedSeries,
      }
    }

    const timeseries = adminReport?.timeseries
    if (!timeseries || timeseries.timestamps.length === 0) {
      return {}
    }
    const labels = timeseries.timestamps.map((t) => formatBucketLabel(t, params.range))

    if (timelineMetric === 'ttft' || timelineMetric === 'decode' || timelineMetric === 'active') {
      const isTtft = timelineMetric === 'ttft'
      const isDecode = timelineMetric === 'decode'
      const rawData = isTtft
        ? (timeseries.bucket_ttft_p50_ms ?? []).map((v) => (v > 0 ? v : null))
        : isDecode
          ? (timeseries.bucket_decode_tps ?? []).map((v) => (v > 0 ? v : null))
          : (timeseries.bucket_active_seconds ?? [])
      const color = isTtft ? theme.warn : isDecode ? theme.purple : theme.info
      return {
        grid: { top: 20, right: 18, bottom: 28, left: 54 },
        tooltip: {
          ...tip,
          trigger: 'axis',
          valueFormatter: (v) => {
            if (v == null || Number.isNaN(Number(v))) return '-'
            const n = Number(v)
            if (isTtft) return `${Math.round(n)}ms`
            if (isDecode) return `${n.toFixed(1)} tok/s`
            return formatDurationSeconds(n)
          },
        },
        xAxis: {
          type: 'category',
          data: labels,
          axisLine: { lineStyle: { color: theme.lineSubtle } },
          axisTick: { show: false },
          axisLabel: { color: theme.muted, fontSize: 11 },
        },
        yAxis: {
          type: 'value',
          splitLine: { lineStyle: { color: theme.lineSubtle } },
          axisLabel: {
            color: theme.muted,
            fontSize: 11,
            formatter: (val: number) =>
              isTtft ? `${Math.round(val)}ms` : isDecode ? `${val.toFixed(0)}/s` : formatDurationSeconds(val),
          },
        },
        series: [
          {
            name: isTtft ? 'TTFT p50' : isDecode ? 'Decode tok/s' : 'Active compute',
            type: isTtft || isDecode ? 'line' : 'bar',
            barMaxWidth: 28,
            connectNulls: false,
            smooth: 0.3,
            showSymbol: false,
            lineStyle: { width: 2.5, color },
            itemStyle: { color, borderRadius: [3, 3, 0, 0] },
            data: rawData,
          },
        ],
      }
    }

    if (timelineMetric === 'issues') {
      return {
        grid: { top: 32, right: 16, bottom: 28, left: 46 },
        legend: {
          top: 0,
          left: 0,
          textStyle: { color: theme.muted, fontSize: 11 },
          itemWidth: 10,
          itemHeight: 10,
        },
        tooltip: {
          ...tip,
          trigger: 'axis',
          axisPointer: { type: 'shadow' },
        },
        xAxis: {
          type: 'category',
          data: labels,
          axisLine: { lineStyle: { color: theme.lineSubtle } },
          axisTick: { show: false },
          axisLabel: { color: theme.muted, fontSize: 11 },
        },
        yAxis: {
          type: 'value',
          minInterval: 1,
          splitLine: { lineStyle: { color: theme.lineSubtle } },
          axisLabel: { color: theme.muted, fontSize: 11 },
        },
        series: [
          {
            name: 'Denied',
            type: 'bar',
            stack: 'issues',
            barMaxWidth: 26,
            itemStyle: { color: theme.warn },
            data: timeseries.bucket_denied ?? [],
          },
          {
            name: 'Errors',
            type: 'bar',
            stack: 'issues',
            barMaxWidth: 26,
            itemStyle: { color: theme.fail },
            data: timeseries.bucket_errors ?? [],
          },
        ],
      }
    }

    if (timelineMetric === 'cache') {
      const rates = timeseries.bucket_input_tokens.map((inTok, i) => {
        if (inTok <= 0) return 0
        return Math.round((timeseries.bucket_cache_read_tokens[i] / inTok) * 1000) / 10
      })
      return {
        grid: { top: 20, right: 18, bottom: 28, left: 48 },
        tooltip: {
          ...tip,
          trigger: 'axis',
          valueFormatter: (v) => `${v}%`,
        },
        xAxis: {
          type: 'category',
          data: labels,
          axisLine: { lineStyle: { color: theme.lineSubtle } },
          axisTick: { show: false },
          axisLabel: { color: theme.muted, fontSize: 11 },
        },
        yAxis: {
          type: 'value',
          min: 0,
          max: 100,
          splitLine: { lineStyle: { color: theme.lineSubtle } },
          axisLabel: { color: theme.muted, fontSize: 11, formatter: '{value}%' },
        },
        series: [
          {
            name: 'Cache hit rate',
            type: 'line',
            data: rates,
            smooth: 0.35,
            showSymbol: false,
            symbolSize: 6,
            lineStyle: { width: 2.5, color: theme.ok },
            itemStyle: { color: theme.ok },
            areaStyle: {
              color: {
                type: 'linear',
                x: 0,
                y: 0,
                x2: 0,
                y2: 1,
                colorStops: [
                  { offset: 0, color: 'rgba(63, 185, 80, 0.28)' },
                  { offset: 1, color: 'rgba(63, 185, 80, 0.02)' },
                ],
              },
            },
          },
        ],
      }
    }

    const series = timeseries.series.map((s, idx) => ({
      name: s.label,
      type: 'bar' as const,
      stack: 'total',
      barMaxWidth: 28,
      itemStyle: {
        color: theme.palette[idx % theme.palette.length],
        borderRadius: idx === timeseries.series.length - 1 ? [3, 3, 0, 0] : [0, 0, 0, 0],
      },
      data: isTokens ? s.tokens : s.requests,
    }))

    return {
      grid: { top: 34, right: 16, bottom: 28, left: 54 },
      legend: {
        top: 0,
        right: 0,
        itemWidth: 10,
        itemHeight: 10,
        textStyle: { color: theme.muted, fontSize: 11.5 },
      },
      tooltip: {
        ...tip,
        trigger: 'axis',
        axisPointer: { type: 'shadow' },
        valueFormatter: (v) => (isTokens ? formatTokens(Number(v)) : formatNumber(Number(v))),
      },
      xAxis: {
        type: 'category',
        data: labels,
        axisLine: { lineStyle: { color: theme.lineSubtle } },
        axisTick: { show: false },
        axisLabel: { color: theme.muted, fontSize: 11 },
      },
      yAxis: {
        type: 'value',
        splitLine: { lineStyle: { color: theme.lineSubtle } },
        axisLabel: {
          color: theme.muted,
          fontSize: 11,
          formatter: (val: number) => (isTokens ? formatTokens(val) : String(val)),
        },
      },
      series,
    }
  }, [params.shared, sharedReport, adminReport, timelineMetric, params.range, theme])

  const leaderboardEntries = useMemo(() => {
    if (params.shared) {
      return (sharedReport?.leaderboard ?? []).map((u) => ({
        user: u.user,
        name: u.user_name,
        isSelf: Boolean(u.is_self),
        requests: u.requests,
        inputTokens: u.input_tokens,
        outputTokens: u.output_tokens,
        totalTokens: u.total_tokens,
        activeSeconds: u.active_seconds,
        activeShare: u.active_share,
        cacheHitRate: u.cache_hit_rate,
        favoriteModel: u.favorite_model,
      }))
    }
    return (adminReport?.users ?? [])
      .filter((u) => u.requests > 0)
      .map((u) => ({
        user: u.user,
        name: u.user_name,
        isSelf: false,
        requests: u.requests,
        inputTokens: u.input_tokens,
        outputTokens: u.output_tokens,
        totalTokens: u.total_tokens,
        activeSeconds: u.active_seconds,
        activeShare: u.active_share,
        cacheHitRate: u.cache_hit_rate as number | undefined,
        favoriteModel: u.favorite_model,
      }))
  }, [params.shared, sharedReport, adminReport])

  const leaderboardOption = useMemo<ECOption>(() => {
    const sorted = [...leaderboardEntries].sort((a, b) => {
      if (leaderMetric === 'active') return a.activeSeconds - b.activeSeconds
      if (leaderMetric === 'requests') return a.requests - b.requests
      return a.totalTokens - b.totalTokens
    })
    const selfColor = leaderMetric === 'requests' ? theme.info : theme.ok
    const values = sorted.map((u) => {
      const value =
        leaderMetric === 'active'
          ? Math.round(u.activeSeconds * 10) / 10
          : leaderMetric === 'requests'
            ? u.requests
            : u.totalTokens
      if (u.isSelf) {
        return { value, itemStyle: { color: selfColor, borderRadius: [0, 4, 4, 0] } }
      }
      return value
    })
    const tip = baseTooltip(theme)
    const color =
      leaderMetric === 'active' ? theme.purple : leaderMetric === 'requests' ? theme.ok : theme.info
    return {
      grid: { top: 8, right: 56, bottom: 16, left: 76 },
      tooltip: {
        ...tip,
        trigger: 'axis',
        axisPointer: { type: 'shadow' },
        valueFormatter: (v) =>
          leaderMetric === 'active'
            ? formatDurationSeconds(Number(v))
            : leaderMetric === 'requests'
              ? formatNumber(Number(v))
              : formatTokens(Number(v)),
      },
      xAxis: {
        type: 'value',
        splitLine: { lineStyle: { color: theme.lineSubtle } },
        axisLabel: { show: false },
      },
      yAxis: {
        type: 'category',
        data: sorted.map((u) => u.name),
        axisLine: { show: false },
        axisTick: { show: false },
        axisLabel: { color: theme.text, fontSize: 12 },
      },
      series: [
        {
          name: leaderMetric === 'active' ? 'Active time' : leaderMetric === 'requests' ? 'Requests' : 'Tokens',
          type: 'bar',
          barMaxWidth: 20,
          data: values,
          itemStyle: { color, borderRadius: [0, 4, 4, 0] },
          label: {
            show: true,
            position: 'right',
            color: theme.muted,
            fontSize: 11,
            formatter: (p) => {
              const val = Number(p.value)
              return leaderMetric === 'active'
                ? formatDurationSeconds(val)
                : leaderMetric === 'requests'
                  ? formatNumber(val)
                  : formatTokens(val)
            },
          },
        },
      ],
    }
  }, [leaderboardEntries, leaderMetric, theme])

  const modelChartOption = useMemo<ECOption>(() => {
    const tip = baseTooltip(theme)
    const rows =
      modelMetric === 'tokens'
        ? [...models].filter((m) => m.total_tokens > 0).slice(0, 8).reverse()
        : [...models].filter((m) => m.stream_samples > 0).slice(0, 8).reverse()

    if (rows.length === 0) {
      return {}
    }

    const names = buildModelLabels(rows)

    if (modelMetric === 'ttft') {
      return {
        grid: { top: 30, right: 20, bottom: 20, left: 132 },
        legend: {
          top: 0,
          right: 0,
          itemWidth: 10,
          itemHeight: 10,
          textStyle: { color: theme.muted, fontSize: 11.5 },
        },
        tooltip: {
          ...tip,
          trigger: 'axis',
          axisPointer: { type: 'shadow' },
          valueFormatter: (v) => `${Math.round(Number(v))} ms`,
        },
        xAxis: {
          type: 'value',
          splitLine: { lineStyle: { color: theme.lineSubtle } },
          axisLabel: { color: theme.muted, fontSize: 11, formatter: '{value}ms' },
        },
        yAxis: {
          type: 'category',
          data: names,
          axisLine: { show: false },
          axisTick: { show: false },
          axisLabel: { color: theme.text, fontSize: 11.5 },
        },
        series: [
          {
            name: 'p50',
            type: 'bar',
            barMaxWidth: 10,
            data: rows.map((m) => Math.round(m.ttft_p50_ms)),
            itemStyle: { color: theme.ok, borderRadius: [0, 3, 3, 0] },
          },
          {
            name: 'p95',
            type: 'bar',
            barMaxWidth: 10,
            data: rows.map((m) => Math.round(m.ttft_p95_ms)),
            itemStyle: { color: theme.warn, borderRadius: [0, 3, 3, 0] },
          },
        ],
      }
    }

    const isDecode = modelMetric === 'decode'
    return {
      grid: { top: 10, right: 56, bottom: 18, left: 132 },
      tooltip: {
        ...tip,
        trigger: 'axis',
        axisPointer: { type: 'shadow' },
        valueFormatter: (v) => (isDecode ? `${Number(v).toFixed(1)} tok/s` : formatTokens(Number(v))),
      },
      xAxis: {
        type: 'value',
        splitLine: { lineStyle: { color: theme.lineSubtle } },
        axisLabel: { show: false },
      },
      yAxis: {
        type: 'category',
        data: names,
        axisLine: { show: false },
        axisTick: { show: false },
        axisLabel: { color: theme.text, fontSize: 11.5 },
      },
      series: [
        {
          name: isDecode ? 'Decode tok/s' : 'Tokens',
          type: 'bar',
          barMaxWidth: 18,
          data: rows.map((m) => (isDecode ? Math.round(m.decode_tps * 10) / 10 : m.total_tokens)),
          itemStyle: {
            color: isDecode ? theme.purple : theme.info,
            borderRadius: [0, 4, 4, 0],
          },
          label: {
            show: true,
            position: 'right',
            color: theme.muted,
            fontSize: 11,
            formatter: (p) => (isDecode ? `${Number(p.value).toFixed(1)}/s` : formatTokens(Number(p.value))),
          },
        },
      ],
    }
  }, [models, modelMetric, theme])

  const denialsList = useMemo(() => {
    if (params.shared) {
      return (sharedReport?.self?.rejections ?? []).map((r) => ({
        reason: r.code,
        count: r.count,
        share: r.share,
      }))
    }
    return adminReport?.denials ?? []
  }, [params.shared, sharedReport, adminReport])

  const denialChartOption = useMemo<ECOption>(() => {
    if (denialsList.length === 0) {
      return {}
    }
    const rev = [...denialsList].reverse()
    return {
      grid: { top: 8, right: 44, bottom: 16, left: 110 },
      tooltip: {
        ...baseTooltip(theme),
        trigger: 'axis',
        axisPointer: { type: 'shadow' },
      },
      xAxis: {
        type: 'value',
        splitLine: { lineStyle: { color: theme.lineSubtle } },
        axisLabel: { show: false },
      },
      yAxis: {
        type: 'category',
        data: rev.map((d) => denialReasonLabel(d.reason)),
        axisLine: { show: false },
        axisTick: { show: false },
        axisLabel: { color: theme.text, fontSize: 12 },
      },
      series: [
        {
          name: 'Requests',
          type: 'bar',
          barMaxWidth: 18,
          data: rev.map((d) => d.count),
          itemStyle: { color: theme.warn, borderRadius: [0, 4, 4, 0] },
          label: {
            show: true,
            position: 'right',
            color: theme.muted,
            fontSize: 11,
          },
        },
      ],
    }
  }, [denialsList, theme])

  const totalKindSeconds = kinds.reduce((acc, k) => acc + k.active_seconds, 0)

  const tokDelta =
    adminReport && !params.shared && adminReport.summary.has_prev_window
      ? formatDelta(adminReport.summary.total_tokens, adminReport.summary.prev_total_tokens)
      : null
  const reqDelta =
    adminReport && !params.shared && adminReport.summary.has_prev_window
      ? formatDelta(adminReport.summary.requests, adminReport.summary.prev_requests)
      : null
  const cacheDelta =
    adminReport && !params.shared && adminReport.summary.has_prev_window
      ? formatDelta(adminReport.summary.cache_hit_rate, adminReport.summary.prev_cache_hit_rate, true)
      : null
  const activeDelta =
    adminReport && !params.shared && adminReport.summary.has_prev_window
      ? formatDelta(adminReport.summary.active_seconds, adminReport.summary.prev_active_seconds)
      : null

  const cacheHitShown = params.shared && sharedReport?.self
    ? sharedReport.self.cache_hit_rate
    : summary?.cache_hit_rate ?? 0

  return (
    <div class="usage-view">
      <div class="toolbar">
        <div class="toolbar-group">
          <div class="seg" role="group" aria-label="Time range">
            {RANGES.map((r) => (
              <button
                key={r.value}
                type="button"
                aria-pressed={params.range === r.value}
                onClick={() => updateParams({ range: r.value })}
              >
                {r.label}
              </button>
            ))}
          </div>

          {!params.shared && (
            <>
              <div class="seg" role="group" aria-label="Group timeseries by">
                {(isPortal ? PORTAL_GROUP_BYS : GROUP_BYS).map((g) => (
                  <button
                    key={g.value}
                    type="button"
                    aria-pressed={params.groupBy === g.value}
                    onClick={() => updateParams({ groupBy: g.value })}
                  >
                    {g.label}
                  </button>
                ))}
              </div>

              {!isPortal && status && (
                <select
                  id="usage-user"
                  class="select sm"
                  aria-label="Filter by user"
                  value={params.user}
                  onChange={(e) => updateParams({ user: (e.currentTarget as HTMLSelectElement).value })}
                >
                  <option value="">All users</option>
                  {status.users.map((u) => (
                    <option key={u.id} value={u.id}>
                      {u.name}
                    </option>
                  ))}
                </select>
              )}

              <select
                id="usage-model"
                class="select sm"
                aria-label="Filter by model"
                style={{ maxWidth: '200px' }}
                value={params.model}
                onChange={(e) => updateParams({ model: (e.currentTarget as HTMLSelectElement).value })}
              >
                <option value="">All models</option>
                {availableModels.map((m) => (
                  <option key={m.id} value={m.id}>
                    {m.id}
                  </option>
                ))}
              </select>

              {isPortal && portalStatus && portalStatus.me.clients.length > 0 && (
                <select
                  id="usage-client"
                  class="select sm"
                  aria-label="Filter by client"
                  value={params.client}
                  onChange={(e) => updateParams({ client: (e.currentTarget as HTMLSelectElement).value })}
                >
                  <option value="">All clients</option>
                  {portalStatus.me.clients.map((c) => (
                    <option key={c.id} value={c.id}>
                      {c.key ? `${c.key.name} (${c.id})` : c.id}
                    </option>
                  ))}
                </select>
              )}

              <select
                id="usage-kind"
                class="select sm"
                aria-label="Filter by model kind"
                value={params.kind}
                onChange={(e) => updateParams({ kind: (e.currentTarget as HTMLSelectElement).value })}
              >
                <option value="">All kinds</option>
                {KIND_OPTIONS.map((k) => (
                  <option key={k} value={k}>
                    {k}
                  </option>
                ))}
              </select>

              <select
                id="usage-endpoint"
                class="select sm"
                aria-label="Filter by endpoint"
                style={{ maxWidth: '170px' }}
                value={params.endpoint}
                onChange={(e) => updateParams({ endpoint: (e.currentTarget as HTMLSelectElement).value })}
              >
                <option value="">All endpoints</option>
                {ENDPOINT_OPTIONS.map((ep) => (
                  <option key={ep} value={ep}>
                    {ep}
                  </option>
                ))}
              </select>

              <select
                id="usage-stream"
                class="select sm"
                aria-label="Filter by streaming mode"
                value={params.stream}
                onChange={(e) =>
                  updateParams({ stream: (e.currentTarget as HTMLSelectElement).value as '' | 'true' | 'false' })
                }
              >
                <option value="">Stream + non-stream</option>
                <option value="true">Streaming only</option>
                <option value="false">Non-streaming only</option>
              </select>
            </>
          )}

          {params.shared && !isPortal && status && (
            <select
              id="usage-preview-as"
              class="select sm"
              aria-label="Preview shared view as user"
              value={params.previewUser}
              onChange={(e) => updateParams({ previewUser: (e.currentTarget as HTMLSelectElement).value })}
            >
              <option value="">Server-wide (anonymous)</option>
              {status.users.map((u) => (
                <option key={u.id} value={u.id}>
                  Preview as {u.name}
                </option>
              ))}
            </select>
          )}
        </div>

        <div class="toolbar-group">
          {isPortal ? (
            <div class="seg" role="group" aria-label="Usage view scope">
              <button
                type="button"
                aria-pressed={!params.shared}
                onClick={() => updateParams({ shared: false })}
              >
                My Usage
              </button>
              <button
                type="button"
                aria-pressed={params.shared}
                onClick={() => updateParams({ shared: true })}
              >
                Team &amp; Leaderboard
              </button>
            </div>
          ) : (
            <>
              <button
                type="button"
                class={`btn sm ${params.shared ? 'active' : ''}`}
                aria-pressed={params.shared}
                onClick={() => updateParams({ shared: !params.shared })}
              >
                Shared view
              </button>
              <InfoTip
                text="Previews GET /api/v1/shared/usage, which omits client names, per-request timestamps, pause states, other users' denials, and costs."
                label="About shared view"
              />
            </>
          )}
          <button type="button" class="btn sm" onClick={handleRefresh}>
            Refresh
          </button>
          {activeReport && (
            <button
              type="button"
              class="btn sm"
              onClick={() =>
                exportJSON(
                  activeReport,
                  `kapi-usage-${params.shared ? 'shared' : 'me'}-${params.range}.json`,
                )
              }
              title="Download this usage report as JSON"
            >
              JSON
            </button>
          )}
        </div>
      </div>

      {historyTruncated && activeReport?.oldest_at && (
        <div class="holds-strip">
          <div class="hold-chip">
            <span class="badge warn">PARTIAL HISTORY</span>
            <span>
              Retained history starts {formatAge(activeReport.oldest_at, Date.parse(activeReport.until))}. Totals
              cover only retained events.
            </span>
          </div>
        </div>
      )}

      {params.shared && (
        <div class="holds-strip">
          <div class="hold-chip">
            <span class="badge info">{isPortal ? 'TEAM VIEW' : 'SHARED VIEW'}</span>
            <span>
              {isPortal ? (
                'Anonymized team usage from the backend. Other users appear as User #1, User #2, etc. No peer names, client names, pause states, raw timestamps, or costs are included.'
              ) : (
                <>
                  Anonymized peer-comparison payload from <span class="mono">/api/v1/shared/usage</span>. Other
                  users appear as User #1, User #2, etc. No peer names, client names, pause states, raw timestamps,
                  or costs are included.
                </>
              )}
            </span>
          </div>
        </div>
      )}

      {error ? (
        <section class="panel">
          <div class="empty-state fail">Failed to load usage analytics: {error}</div>
        </section>
      ) : loading && !activeReport ? (
        <section class="panel">
          <div class="empty-state">Loading usage analytics...</div>
        </section>
      ) : !hasData ? (
        <section class="panel">
          <div class="empty-state">
            <div style={{ fontWeight: 600, color: 'var(--text)', marginBottom: '4px' }}>
              No inference activity in the last {params.range}
            </div>
            <div>
              {isPortal ? (
                'Send requests through kapi or expand the range to see your usage.'
              ) : (
                <>
                  Send requests through kapi or expand the range. To explore with rich sample data, run{' '}
                  <span class="mono">kapi --demo</span>.
                </>
              )}
            </div>
          </div>
        </section>
      ) : (
        <>
          <div class="kpi-grid">
            <div class="kpi-card">
              <div class="kpi-label">
                <span>Total Tokens</span>
                <InfoTip
                  text="Combined prompt input (cached plus uncached) and generated output tokens in this window."
                  label="About total tokens"
                />
              </div>
              <div class="kpi-value-row">
                <span class="kpi-value num">{formatTokens(summary?.total_tokens)}</span>
                {tokDelta && <span class={`kpi-delta ${tokDelta.tone} num`}>{tokDelta.label}</span>}
              </div>
              <div class="kpi-sub num">
                {formatTokens(summary?.input_tokens)} in · {formatTokens(summary?.output_tokens)} out
              </div>
            </div>

            <div class="kpi-card">
              <div class="kpi-label">
                <span>Requests</span>
                <InfoTip
                  text="Completed upstream inference requests in the selected window."
                  label="About request count"
                />
              </div>
              <div class="kpi-value-row">
                <span class="kpi-value num">{formatNumber(summary?.requests)}</span>
                {reqDelta && <span class={`kpi-delta ${reqDelta.tone} num`}>{reqDelta.label}</span>}
              </div>
              <div class="kpi-sub num">
                {!params.shared && adminReport
                  ? `${formatNumber(adminReport.summary.denied)} denied · ${formatNumber(adminReport.summary.errors)} errors`
                  : `${summary?.active_users ?? 0} users · ${summary?.active_models ?? 0} models`}
              </div>
            </div>

            <div class="kpi-card">
              <div class="kpi-label">
                <span>
                  {params.shared && sharedReport?.self
                    ? `Cache Hit (${sharedReport.self.user_name})`
                    : 'Prompt Cache Hit'}
                </span>
                <InfoTip
                  text="Share of prompt input tokens served directly from the upstream KV/prompt cache."
                  label="About cache hit rate"
                />
              </div>
              <div class="kpi-value-row">
                <span class="kpi-value num ok">{formatPercent(cacheHitShown)}</span>
                {cacheDelta && <span class={`kpi-delta ${cacheDelta.tone} num`}>{cacheDelta.label}</span>}
              </div>
              <div class="kpi-meter">
                <div
                  class="kpi-meter-fill"
                  style={{ width: `${Math.round(cacheHitShown * 100)}%` }}
                />
              </div>
            </div>

            <div class="kpi-card">
              <div class="kpi-label">
                <span>Active Compute</span>
                <InfoTip
                  text="Sum of upstream inference request durations across all model kinds, including image and audio."
                  label="About active compute time"
                />
              </div>
              <div class="kpi-value-row">
                <span class="kpi-value num">{formatDurationSeconds(summary?.active_seconds)}</span>
                {activeDelta && <span class={`kpi-delta ${activeDelta.tone} num`}>{activeDelta.label}</span>}
              </div>
              <div class="kpi-sub num">
                {summary?.active_users ?? 0} active user{(summary?.active_users ?? 0) === 1 ? '' : 's'} ·{' '}
                {summary?.active_models ?? 0} model{(summary?.active_models ?? 0) === 1 ? '' : 's'}
              </div>
            </div>

            <div class="kpi-card">
              <div class="kpi-label">
                <span>Speed &amp; TTFT</span>
                <InfoTip
                  text="Weighted streaming decode speed (sum of output tokens divided by sum of decode seconds) and exact time-to-first-token percentiles."
                  label="About decode speed and TTFT"
                />
              </div>
              <div class="kpi-value-row">
                <span class="kpi-value num">
                  {(summary?.avg_decode_tps ?? 0) > 0
                    ? `${(summary?.avg_decode_tps ?? 0).toFixed(1)}`
                    : '-'}
                </span>
                {(summary?.avg_decode_tps ?? 0) > 0 && <span class="kpi-unit">tok/s</span>}
              </div>
              <div class="kpi-sub num">
                {(summary?.ttft_p50_ms ?? 0) > 0
                  ? `TTFT p50 ${Math.round(summary?.ttft_p50_ms ?? 0)}ms · p95 ${Math.round(summary?.ttft_p95_ms ?? 0)}ms`
                  : 'No streaming samples'}
              </div>
            </div>
          </div>

          <section class="panel">
            <div class="panel-head">
              <h2 class="panel-title">
                {timelineMetric === 'cache'
                  ? 'Prompt Cache Efficiency Over Time'
                  : timelineMetric === 'requests'
                    ? 'Requests Over Time'
                    : timelineMetric === 'active'
                      ? 'Active Compute Over Time'
                      : timelineMetric === 'ttft'
                        ? 'Time to First Token (p50) Over Time'
                        : timelineMetric === 'decode'
                          ? 'Decode Speed (tok/s) Over Time'
                          : timelineMetric === 'issues'
                            ? 'Denials & Errors Over Time'
                            : 'Tokens Over Time'}
                <InfoTip
                  text="Gap-filled time series grouped by your selected dimension. Click any bar to jump into Activity for that exact window."
                  label="About usage timeline"
                />
              </h2>
              <div class="seg" role="group" aria-label="Timeline metric">
                <button
                  type="button"
                  aria-pressed={timelineMetric === 'tokens'}
                  onClick={() => setTimelineMetric('tokens')}
                >
                  Tokens
                </button>
                <button
                  type="button"
                  aria-pressed={timelineMetric === 'requests'}
                  onClick={() => setTimelineMetric('requests')}
                >
                  Requests
                </button>
                <button
                  type="button"
                  aria-pressed={timelineMetric === 'cache'}
                  onClick={() => setTimelineMetric('cache')}
                >
                  Cache %
                </button>
                {!params.shared && (
                  <>
                    <button
                      type="button"
                      aria-pressed={timelineMetric === 'active'}
                      onClick={() => setTimelineMetric('active')}
                    >
                      Active
                    </button>
                    <button
                      type="button"
                      aria-pressed={timelineMetric === 'ttft'}
                      onClick={() => setTimelineMetric('ttft')}
                    >
                      TTFT
                    </button>
                    <button
                      type="button"
                      aria-pressed={timelineMetric === 'decode'}
                      onClick={() => setTimelineMetric('decode')}
                    >
                      tok/s
                    </button>
                    <button
                      type="button"
                      aria-pressed={timelineMetric === 'issues'}
                      onClick={() => setTimelineMetric('issues')}
                    >
                      Issues
                    </button>
                  </>
                )}
              </div>
            </div>
            <div class="panel-body">
              <Chart
                option={timelineOption}
                height={260}
                ariaLabel="Usage over time chart"
                onClick={(p) => {
                  if (params.shared) return
                  const ts = adminReport?.timeseries.timestamps?.[p.dataIndex]
                  if (!ts) {
                    onNavigate('/activity')
                    return
                  }
                  const startMs = Date.parse(ts)
                  const bucketMs = (adminReport?.bucket_seconds ?? 3600) * 1000
                  const qs = new URLSearchParams({
                    since: ts,
                    until: new Date(startMs + bucketMs - 1).toISOString(),
                  })
                  if (params.model) qs.set('model', params.model)
                  if (params.client) qs.set('client', params.client)
                  if (params.kind) qs.set('kind', params.kind)
                  if (params.endpoint) qs.set('endpoint', params.endpoint)
                  if (!isPortal && params.user) qs.set('user', params.user)
                  onNavigate(`/activity?${qs.toString()}`)
                }}
              />
            </div>
          </section>

          {(!isPortal || params.shared) && (
          <div class="usage-grid">
            <section class="panel">
              <div class="panel-head">
                <h2 class="panel-title">
                  Leaderboard
                  <InfoTip
                    text={
                      params.shared
                        ? 'Compare anonymized usage across users. Other users are anonymized server-side as User #1, User #2, etc.'
                        : 'Compare usage across users. Click a bar to filter Activity for that user.'
                    }
                    label="About user leaderboard"
                  />
                </h2>
                <div class="seg" role="group" aria-label="Leaderboard metric">
                  <button
                    type="button"
                    aria-pressed={leaderMetric === 'tokens'}
                    onClick={() => setLeaderMetric('tokens')}
                  >
                    Tokens
                  </button>
                  <button
                    type="button"
                    aria-pressed={leaderMetric === 'active'}
                    onClick={() => setLeaderMetric('active')}
                  >
                    Active
                  </button>
                  <button
                    type="button"
                    aria-pressed={leaderMetric === 'requests'}
                    onClick={() => setLeaderMetric('requests')}
                  >
                    Reqs
                  </button>
                </div>
              </div>
              <div class="panel-body">
                <Chart
                  option={leaderboardOption}
                  height={Math.max(190, leaderboardEntries.length * 36 + 32)}
                  ariaLabel="Usage by user leaderboard"
                  onClick={(p) => {
                    if (params.shared) return
                    const match = leaderboardEntries.find((u) => u.name === p.name)
                    if (match) {
                      onNavigate(`/activity?user=${encodeURIComponent(match.user)}`)
                    }
                  }}
                />
              </div>
            </section>

            <section class="panel">
              <div class="panel-head">
                <h2 class="panel-title">
                  User Summary
                  <InfoTip
                    text="Total requests, input and output tokens, and share of active machine time per user."
                    label="About user summary table"
                  />
                </h2>
              </div>
              <div class="table-wrap">
                <table class="data">
                  <thead>
                    <tr>
                      <th>User</th>
                      <th class="right">Reqs</th>
                      <th class="right">Active</th>
                      <th class="right">In / Out</th>
                      <th class="right">Cache</th>
                      <th>Top Model</th>
                      <th style={{ width: '130px' }}>Share</th>
                    </tr>
                  </thead>
                  <tbody>
                    {leaderboardEntries.map((u) => (
                      <tr
                        key={u.user}
                        class={!params.shared ? 'clickable' : undefined}
                        onClick={() => {
                          if (!params.shared) {
                            onNavigate(`/activity?user=${encodeURIComponent(u.user)}`)
                          }
                        }}
                      >
                        <td class="cell-main">
                          {u.name}
                          {(u.isSelf || (isPortal && portalStatus && u.user === portalStatus.me.id)) && (
                            <span class="pill info" style={{ marginLeft: '6px' }}>
                              You
                            </span>
                          )}
                        </td>
                        <td class="right mono num">{formatNumber(u.requests)}</td>
                        <td class="right mono num muted">{formatDurationSeconds(u.activeSeconds)}</td>
                        <td class="right mono num muted">
                          {formatTokens(u.inputTokens)} / {formatTokens(u.outputTokens)}
                        </td>
                        <td class="right mono num ok">
                          {u.cacheHitRate !== undefined ? formatPercent(u.cacheHitRate, 0) : '-'}
                        </td>
                        <td
                          class="mono muted"
                          style={{ maxWidth: '150px', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}
                          title={u.favoriteModel || undefined}
                        >
                          {u.favoriteModel ? shortModelName(u.favoriteModel) : '-'}
                        </td>
                        <td>
                          <div class="share-cell">
                            <div class="share-bar">
                              <div
                                class="share-bar-fill"
                                style={{ width: `${Math.round(u.activeShare * 100)}%` }}
                              />
                            </div>
                            <span class="mono num muted" style={{ fontSize: '11.5px', minWidth: '34px', textAlign: 'right' }}>
                              {formatPercent(u.activeShare, 0)}
                            </span>
                          </div>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            </section>
          </div>
          )}

          <div class="usage-grid">
            <section class="panel">
              <div class="panel-head">
                <h2 class="panel-title">
                  Model Breakdown
                  <InfoTip
                    text="Per-model request volume, token counts, active compute time, decode speed, and exact TTFT percentiles."
                    label="About model breakdown"
                  />
                </h2>
              </div>
              <div class="table-wrap">
                <table class="data">
                  <thead>
                    <tr>
                      <th>Model</th>
                      <th>Kind</th>
                      <th class="right">Reqs</th>
                      <th class="right">Tokens</th>
                      <th class="right">Speed</th>
                      <th class="right">TTFT p50/p95</th>
                    </tr>
                  </thead>
                  <tbody>
                    {models.map((m) => (
                      <tr
                        key={m.model}
                        class={!params.shared ? 'clickable' : undefined}
                        onClick={() => {
                          if (!params.shared) {
                            onNavigate(`/activity?model=${encodeURIComponent(m.model)}`)
                          }
                        }}
                      >
                        <td class="mono" style={{ maxWidth: '185px', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }} title={m.model}>
                          {shortModelName(m.model)}
                        </td>
                        <td>
                          <KindPill kind={m.kind} />
                        </td>
                        <td class="right mono num">{formatNumber(m.requests)}</td>
                        <td class="right mono num muted">
                          {m.total_tokens > 0 ? formatTokens(m.total_tokens) : '-'}
                        </td>
                        <td class="right mono num">
                          {m.decode_tps > 0 ? `${m.decode_tps.toFixed(1)}/s` : '-'}
                        </td>
                        <td class="right mono num muted">
                          {m.stream_samples > 0
                            ? `${Math.round(m.ttft_p50_ms)} / ${Math.round(m.ttft_p95_ms)}ms`
                            : '-'}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            </section>

            <section class="panel">
              <div class="panel-head">
                <h2 class="panel-title">
                  Model Performance
                  <InfoTip
                    text="Compare streaming decode throughput, TTFT latency percentiles, or total token volume across models."
                    label="About model performance chart"
                  />
                </h2>
                <div class="seg" role="group" aria-label="Model chart metric">
                  <button
                    type="button"
                    aria-pressed={modelMetric === 'decode'}
                    onClick={() => setModelMetric('decode')}
                  >
                    tok/s
                  </button>
                  <button
                    type="button"
                    aria-pressed={modelMetric === 'ttft'}
                    onClick={() => setModelMetric('ttft')}
                  >
                    TTFT
                  </button>
                  <button
                    type="button"
                    aria-pressed={modelMetric === 'tokens'}
                    onClick={() => setModelMetric('tokens')}
                  >
                    Tokens
                  </button>
                </div>
              </div>
              <div class="panel-body">
                {Object.keys(modelChartOption).length === 0 ? (
                  <div class="empty-state">
                    {modelMetric === 'tokens'
                      ? 'No token usage recorded in this window.'
                      : 'No streaming samples in this window.'}
                  </div>
                ) : (
                  <Chart
                    option={modelChartOption}
                    height={Math.max(200, Math.min(8, models.length) * 34 + 44)}
                    ariaLabel="Model performance chart"
                  />
                )}
              </div>
            </section>
          </div>

          <div class="usage-grid">
            <section class="panel">
              <div class="panel-head">
                <h2 class="panel-title">
                  Workload Mix
                  <InfoTip
                    text="Share of active compute time by model kind across chat, embedding, rerank, audio, image, and decision workloads."
                    label="About workload mix"
                  />
                </h2>
              </div>
              <div class="panel-body">
                <div class="kind-mix-list">
                  {kinds.map((k) => {
                    const share = totalKindSeconds > 0 ? k.active_seconds / totalKindSeconds : 0
                    const color = KIND_COLORS[k.kind] ?? '#58a6ff'
                    return (
                      <div
                        key={k.kind}
                        class={`kind-mix-row ${!params.shared ? 'clickable' : ''}`}
                        onClick={() => {
                          if (!params.shared) {
                            onNavigate(`/activity?kind=${encodeURIComponent(k.kind)}`)
                          }
                        }}
                      >
                        <div class="kind-mix-head">
                          <span class="pill-list">
                            <KindPill kind={k.kind} />
                            <span class="mono num muted" style={{ fontSize: '12px' }}>
                              {formatNumber(k.requests)} req{k.requests === 1 ? '' : 's'}
                            </span>
                          </span>
                          <span class="mono num muted" style={{ fontSize: '12px' }}>
                            {formatDurationSeconds(k.active_seconds)} ({formatPercent(share, 0)})
                          </span>
                        </div>
                        <div class="share-bar lg">
                          <div
                            class="share-bar-fill"
                            style={{ width: `${Math.max(2, Math.round(share * 100))}%`, background: color }}
                          />
                        </div>
                      </div>
                    )
                  })}
                </div>
              </div>
            </section>

            <section class="panel">
              <div class="panel-head">
                <h2 class="panel-title">
                  {params.shared ? 'My Rejections' : 'Policy Denials'}
                  <InfoTip
                    text={
                      params.shared
                        ? 'In shared view, only your own rejection counts are shown when previewing as a user.'
                        : 'Requests blocked by exclusive access, pauses, maintenance, disabled models, or concurrency limits.'
                    }
                    label="About policy denials"
                  />
                </h2>
              </div>
              <div class="panel-body">
                {params.shared && !sharedReport?.self ? (
                  <div class="empty-state">
                    Select a user in <span class="mono">Preview as</span> to view personal rejection counts.
                    Other users&apos; denials are never exposed.
                  </div>
                ) : denialsList.length === 0 ? (
                  <div class="empty-state">
                    <span class="badge ok">NONE</span>
                    <div style={{ marginTop: '6px' }}>No policy denials recorded in this window.</div>
                  </div>
                ) : (
                  <Chart
                    option={denialChartOption}
                    height={Math.max(160, denialsList.length * 36 + 28)}
                    ariaLabel="Policy denials by reason chart"
                    onClick={(p) => {
                      if (params.shared) return
                      const match = denialsList.find((d) => denialReasonLabel(d.reason) === p.name)
                      if (match) {
                        onNavigate(`/activity?result=denied&reason=${encodeURIComponent(match.reason)}`)
                      }
                    }}
                  />
                )}
              </div>
            </section>
          </div>

          {isPortal && <RhythmHeatmap previewMode={previewMode} userId={portalUserId} />}

          <UsageInsightsPanels
            report={adminReport}
            sharedReport={sharedReport}
            shared={params.shared}
            isPortal={isPortal}
            status={status}
            portalStatus={portalStatus}
            onNavigate={onNavigate}
          />
        </>
      )}
    </div>
  )
}
