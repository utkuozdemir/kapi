import { BarChart, LineChart, type BarSeriesOption, type LineSeriesOption } from 'echarts/charts'
import {
  GridComponent,
  LegendComponent,
  TooltipComponent,
  type GridComponentOption,
  type LegendComponentOption,
  type TooltipComponentOption,
} from 'echarts/components'
import * as echarts from 'echarts/core'
import { CanvasRenderer } from 'echarts/renderers'
import { useEffect, useRef } from 'preact/hooks'

echarts.use([BarChart, LineChart, GridComponent, TooltipComponent, LegendComponent, CanvasRenderer])

export type ECOption = echarts.ComposeOption<
  BarSeriesOption | LineSeriesOption | GridComponentOption | TooltipComponentOption | LegendComponentOption
>

export interface ChartClickParams {
  name: string
  seriesName: string
  dataIndex: number
  value: unknown
}

export interface ChartTheme {
  text: string
  muted: string
  line: string
  lineSubtle: string
  tipBg: string
  ok: string
  info: string
  purple: string
  warn: string
  fail: string
  palette: string[]
}

export function readChartTheme(): ChartTheme {
  const cs = getComputedStyle(document.documentElement)
  const get = (name: string, fallback: string) => cs.getPropertyValue(name).trim() || fallback
  const info = get('--info', '#58a6ff')
  const ok = get('--ok', '#3fb950')
  const purple = get('--purple', '#bc8cff')
  const warn = get('--warn', '#d29922')
  const fail = get('--fail', '#f85149')
  return {
    text: get('--text', '#e6edf3'),
    muted: get('--muted', '#8b949e'),
    line: get('--line', '#30363d'),
    lineSubtle: get('--line-subtle', '#21262d'),
    tipBg: get('--tip-bg', '#22272e'),
    ok,
    info,
    purple,
    warn,
    fail,
    palette: [
      info,
      purple,
      ok,
      warn,
      '#39c5cf',
      '#f778ba',
      '#ffa657',
      '#79c0ff',
      get('--muted', '#8b949e'),
    ],
  }
}

interface ChartProps {
  option: ECOption
  height?: number
  onClick?: (params: ChartClickParams) => void
  ariaLabel?: string
}

export function Chart({ option, height = 240, onClick, ariaLabel }: ChartProps) {
  const hostRef = useRef<HTMLDivElement>(null)
  const chartRef = useRef<echarts.ECharts | null>(null)
  const clickRef = useRef(onClick)
  clickRef.current = onClick

  useEffect(() => {
    const el = hostRef.current
    if (!el) {
      return
    }

    const instance = echarts.init(el, undefined, { renderer: 'canvas' })
    chartRef.current = instance

    instance.on('click', (raw) => {
      if (clickRef.current) {
        clickRef.current({
          name: raw.name,
          seriesName: raw.seriesName ?? '',
          dataIndex: typeof raw.dataIndex === 'number' ? raw.dataIndex : -1,
          value: raw.value,
        })
      }
    })

    const ro = new ResizeObserver(() => {
      instance.resize()
    })
    ro.observe(el)

    return () => {
      ro.disconnect()
      instance.dispose()
      chartRef.current = null
    }
  }, [])

  useEffect(() => {
    const instance = chartRef.current
    if (!instance) {
      return
    }
    // Canvas text does not inherit the page font, so set the same stack explicitly.
    const ownTextStyle = (option as unknown as { textStyle?: Record<string, string | number> }).textStyle
    instance.setOption(
      {
        ...option,
        textStyle: {
          fontFamily: '"Inter Variable", system-ui, -apple-system, "Segoe UI", Roboto, sans-serif',
          ...ownTextStyle,
        },
      },
      { notMerge: true, lazyUpdate: true },
    )
  }, [option])

  return (
    <div
      ref={hostRef}
      class="chart-box"
      style={{ height: `${height}px` }}
      role="img"
      aria-label={ariaLabel}
    />
  )
}
