import { useState } from 'preact/hooks'

import { copyTextToClipboard } from '../portalBaseUrl'

interface CopyButtonProps {
  text: string
  label?: string
  describe?: string
  primary?: boolean
}

function CopyButton({ text, label = 'Copy', describe, primary }: CopyButtonProps) {
  const [copied, setCopied] = useState(false)
  const copy = async () => {
    if (await copyTextToClipboard(text)) {
      setCopied(true)
      window.setTimeout(() => setCopied(false), 1800)
    }
  }
  return (
    <button
      type="button"
      class={`btn ${primary ? 'primary' : 'sm'}`}
      data-autofocus={primary ? '' : undefined}
      aria-label={describe}
      onClick={() => void copy()}
    >
      {copied ? 'Copied' : label}
    </button>
  )
}

interface KeyRevealProps {
  secret: string
  proxyURL: string
}

// Everything a client needs. The key is shown only once, because kapi saves only its hash.
export function KeyReveal({ secret, proxyURL }: KeyRevealProps) {
  const rows = [
    { label: 'Address', value: proxyURL },
    { label: 'API key', value: secret },
  ]
  return (
    <div class="key-reveal">
      {rows.map(({ label, value }) => (
        <div key={label} class="copy-row">
          <span class="copy-label">{label}</span>
          <code class="mono copy-value">{value}</code>
          <CopyButton text={value} describe={`Copy ${label}`} />
        </div>
      ))}
      <p class="field-hint">
        Copy the key now. kapi saves only a fingerprint of it and cannot show it again.
      </p>
      <CopyButton
        primary
        text={rows.map(({ label, value }) => `${label}: ${value}`).join('\n')}
        label="Copy both"
      />
    </div>
  )
}
