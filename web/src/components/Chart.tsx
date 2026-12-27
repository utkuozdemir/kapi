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

const FONT_FAMILY = '"Inter Variable", system-ui, -apple-system, "Segoe UI", Roboto, sans-serif'

function applyOption(instance: echarts.ECharts, option: ECOption): void {
  // Canvas text does not inherit the page font, so set the same stack explicitly.
  // ECOption does not declare the global textStyle, so read it through a narrow view.
  const ownTextStyle = (option as ECOption & { textStyle?: Record<string, string | number> }).textStyle
  instance.setOption(
    { ...option, textStyle: { fontFamily: FONT_FAMILY, ...ownTextStyle } },
    { notMerge: true, lazyUpdate: true },
  )
}

export function Chart({ option, height = 240, onClick, ariaLabel }: ChartProps) {
  const hostRef = useRef<HTMLDivElement>(null)
  const chartRef = useRef<echarts.ECharts | null>(null)
  const clickRef = useRef(onClick)
  clickRef.current = onClick
  const optionRef = useRef(option)
  optionRef.current = option

  useEffect(() => {
    const el = hostRef.current
    if (!el) {
      return
    }

    let disposed = false
    let instance: echarts.ECharts | null = null
    let ro: ResizeObserver | null = null

    // Canvas text does not inherit the page font, so wait for Inter before the
    // first draw, otherwise labels render in the fallback font and stay that way.
    void document.fonts
      .load('12px "Inter Variable"')
      .catch(() => undefined)
      .then(() => {
        if (disposed || !el.isConnected) {
          return
        }
        instance = echarts.init(el, undefined, { renderer: 'canvas' })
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

        ro = new ResizeObserver(() => {
          instance?.resize()
        })
        ro.observe(el)

        applyOption(instance, optionRef.current)
      })

    return () => {
      disposed = true
      ro?.disconnect()
      instance?.dispose()
      chartRef.current = null
    }
  }, [])

  useEffect(() => {
    if (chartRef.current) {
      applyOption(chartRef.current, option)
    }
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
