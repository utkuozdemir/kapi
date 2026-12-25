import { budgetPercentLabel, budgetPercentValue, budgetTone } from '../budgets'
import { formatElapsedMs } from '../format'
import type { PortalUserBudget } from '../portalApi'
import { InfoTip } from './InfoTip'

interface BudgetsCardProps {
  budgets?: PortalUserBudget[]
  nowMs: number
}

function formatBudgetDuration(ms: number): string {
  if (ms <= 0) {
    return '0s'
  }
  const totalSec = Math.ceil(ms / 1000)
  if (totalSec < 60) {
    return `${totalSec}s`
  }
  const totalMin = Math.ceil(totalSec / 60)
  if (totalMin < 60) {
    return `${totalMin}m`
  }
  const totalHours = Math.floor(totalMin / 60)
  const remMin = totalMin % 60
  if (totalHours < 24) {
    return remMin > 0 ? `${totalHours}h ${remMin}m` : `${totalHours}h`
  }
  const days = Math.floor(totalHours / 24)
  const remHours = totalHours % 24
  return remHours > 0 ? `${days}d ${remHours}h` : `${days}d`
}

function formatBudgetClock(targetMs: number, nowMs: number): string {
  const target = new Date(targetMs)
  const now = new Date(nowMs)
  const sameDay =
    target.getFullYear() === now.getFullYear() &&
    target.getMonth() === now.getMonth() &&
    target.getDate() === now.getDate()
  const clock = target.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
  if (sameDay) {
    return clock
  }
  const day = target.toLocaleDateString([], { weekday: 'short', month: 'short', day: 'numeric' })
  return `${day} ${clock}`
}

function formatResetSub(b: PortalUserBudget, nowMs: number): string {
  if (b.exhausted && b.available_at) {
    const targetMs = Date.parse(b.available_at)
    const remainMs = Math.max(0, targetMs - nowMs)
    const clock = formatBudgetClock(targetMs, nowMs)
    if (remainMs <= 0) {
      return 'Available momentarily'
    }
    return `Available again in ${formatBudgetDuration(remainMs)} (${clock})`
  }
  if (b.used_seconds <= 0) {
    return 'No recent usage'
  }
  if (!b.exhausted && b.estimated_exhaustion_at) {
    const targetMs = Date.parse(b.estimated_exhaustion_at)
    const remainMs = targetMs - nowMs
    if (remainMs > 0) {
      return `At the current rate, budget used up in ~${formatBudgetDuration(remainMs)} (${formatBudgetClock(targetMs, nowMs)})`
    }
  }
  if (b.oldest_expires) {
    const targetMs = Date.parse(b.oldest_expires)
    const remainMs = Math.max(0, targetMs - nowMs)
    if (remainMs > 0) {
      return `Oldest usage frees up in ${formatBudgetDuration(remainMs)}`
    }
  }
  return `${formatElapsedMs(b.used_seconds * 1000)} of ${formatElapsedMs(b.limit_seconds * 1000)} used`
}

export function BudgetsCard({ budgets, nowMs }: BudgetsCardProps) {
  if (!budgets || budgets.length === 0) {
    return null
  }

  return (
    <section class="panel" aria-label="Budgets">
      <div class="panel-head">
        <h2 class="panel-title">
          Budgets
          <InfoTip
            text="Rolling active request-time allowances across all models. Usage expires in one-minute steps after its window ends."
            label="About budgets"
          />
        </h2>
        <span class="muted">Rolling windows</span>
      </div>
      <div class="limits-list">
        {budgets.map((b) => {
          const tone = budgetTone(b)
          const pctUsed = budgetPercentValue(b)
          const pctLabel = `${budgetPercentLabel(b)} used`
          const releases = (b.releases ?? []).filter((r) => r.seconds > 0)
          const maxRelSec = releases.reduce((m, r) => Math.max(m, r.seconds), 0)
          const nextRelease = releases[0]
          const nextRelMs = nextRelease ? Math.max(0, Date.parse(nextRelease.at) - nowMs) : 0
          return (
            <div key={b.id} class="limit-item">
              <div class="limit-row">
                <div class="limit-meta">
                  <span class="limit-name">{b.label}</span>
                  <span class="limit-sub muted">{formatResetSub(b, nowMs)}</span>
                  {!b.enforced && <span class="limit-sub muted">This budget does not block requests</span>}
                </div>
                <div
                  class="limit-track"
                  role="progressbar"
                  aria-label={b.label}
                  aria-valuemin={0}
                  aria-valuemax={100}
                  aria-valuenow={Math.round(pctUsed)}
                >
                  <div class={`limit-fill ${tone}`} style={{ width: `${pctUsed}%` }} />
                </div>
                <div class="limit-stats">
                  <span class={`limit-pct num ${tone}`}>{pctLabel}</span>
                  <span class="limit-detail muted num">
                    {formatElapsedMs(b.used_seconds * 1000)} / {formatElapsedMs(b.limit_seconds * 1000)}
                  </span>
                </div>
              </div>
              {releases.length > 0 && maxRelSec > 0 && (
                <div class="limit-releases">
                  <div class="limit-release-bars" aria-label={`Upcoming releases for ${b.label}`}>
                    {releases.map((rel) => {
                      const hPct = Math.max(18, Math.round((rel.seconds / maxRelSec) * 100))
                      const clock = formatBudgetClock(Date.parse(rel.at), nowMs)
                      const tip = `+${formatElapsedMs(rel.seconds * 1000)} frees by ${clock}`
                      return (
                        <span
                          key={rel.at}
                          class="limit-release-bar"
                          style={{ height: `${hPct}%` }}
                          title={tip}
                        />
                      )
                    })}
                  </div>
                  <span class="muted limit-release-note num">
                    Next release: +{formatElapsedMs(nextRelease.seconds * 1000)} in{' '}
                    {formatBudgetDuration(nextRelMs)} ({formatBudgetClock(Date.parse(nextRelease.at), nowMs)})
                  </span>
                </div>
              )}
            </div>
          )
        })}
      </div>
    </section>
  )
}
