import { createContext } from 'preact'
import { useContext } from 'preact/hooks'

import { appURL } from './base'
import { portalAPI, type PortalAPI } from './portalApi'

// The portal pages are the same for the signed-in user and for "View as". Everything which differs is here.
export interface Portal {
  api: PortalAPI
  readOnly: boolean
  href: (to: string) => string
}

export const PortalContext = createContext<Portal>({ api: portalAPI(), readOnly: false, href: appURL })

export const usePortal = () => useContext(PortalContext)

export const READ_ONLY_TITLE = 'Not available in "View as"'
