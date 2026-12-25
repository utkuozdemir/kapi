import type { ConfigSummary, Status } from '../api'
import { appURL } from '../base'

interface SetupChecklistProps {
  status: Status
  config: ConfigSummary
  onNavigate: (to: string) => void
}

// The way from an empty installation to the first API key, whose dialog leads to the settings for clients.
export function SetupChecklist({ status, config, onNavigate }: SetupChecklistProps) {
  const hasUpstream = config.upstreams.length > 0
  const hasPerson = status.users.some((u) => u.clients.length > 0)
  if (hasUpstream && hasPerson) {
    return null
  }
  const steps = [
    {
      done: hasUpstream,
      title: 'Add an upstream',
      text: 'An AI server such as Ollama or LM Studio, or a provider such as OpenRouter.',
      to: '/upstreams?add=choose',
      action: 'Choose one',
    },
    {
      done: hasPerson,
      title: 'Add yourself or a friend',
      text: 'Everyone gets their own API key, so you see who uses what.',
      to: '/users?add=1',
      action: 'Add user',
    },
  ]
  const next = steps.findIndex((s) => !s.done)
  return (
    <section class="panel setup" aria-label="Set up kapi">
      <h2>Welcome to kapi</h2>
      <p>Two steps, and you can send the first request.</p>
      <ol>
        {steps.map((s, i) => (
          <li key={s.title} class={s.done ? 'done' : i === next ? 'next' : ''}>
            <span class="setup-mark" aria-hidden="true">
              {s.done ? '✓' : i + 1}
            </span>
            <div class="setup-text">
              <strong>{s.title}</strong>
              <span>{s.text}</span>
            </div>
            {!s.done && (
              <a
                class={`btn ${i === next ? 'primary' : ''}`}
                href={appURL(s.to)}
                onClick={(e) => {
                  e.preventDefault()
                  onNavigate(s.to)
                }}
              >
                {s.action}
              </a>
            )}
          </li>
        ))}
      </ol>
    </section>
  )
}
