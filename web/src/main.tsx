import { render } from 'preact'

import { App } from './App'
import { openLinksInNewTabs } from './router'
import './fonts.css'
import './styles.css'
import { showTitlesOnTap } from './touchTitles'

async function main() {
  if (import.meta.env.MODE === 'demo') {
    const { startDemo } = await import('./demo')
    await startDemo()
  }
  const root = document.getElementById('app')
  if (root) {
    render(<App />, root)
    showTitlesOnTap()
    openLinksInNewTabs()
  }
}

void main()
