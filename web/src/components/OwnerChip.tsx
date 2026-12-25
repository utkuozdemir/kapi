import { InfoTip } from './InfoTip'

// Marks an object which belongs to the config files, so that kapi can only show it.
export function OwnerChip({ what }: { what: 'upstream' | 'pool' | 'user' | 'budget' | 'model' }) {
  return (
    <InfoTip
      label={`Why this ${what} cannot be changed here`}
      text={`This ${what} is in a config file, so it can only be changed there. Edit the file and restart kapi.`}
      triggerClass="owner-chip"
      trigger={
        <>
          <svg viewBox="0 0 12 12" width="10" height="10" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
            <rect x="2.25" y="5.25" width="7.5" height="5" rx="1.2" />
            <path d="M4 5.25V3.9a2 2 0 0 1 4 0v1.35" />
          </svg>
          Config file
        </>
      }
    />
  )
}
