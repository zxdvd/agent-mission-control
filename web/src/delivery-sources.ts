import { useEffect, useRef } from 'react'
import { api, useData } from './shared'
import type { Page } from './delivery-ui'

export type DiscoverySource = {
  provider: string
  instance?: string
  transport?: string
  configured: boolean
  discovery_enabled: boolean
  discovery_coverage?: string
  status: string
  checked_at?: string
  last_success_at?: string
  last_error?: string
  refresh_queued?: boolean
}

export function discoveryProviderName(provider: string) {
  return provider === 'gitlab' ? 'GitLab' : provider === 'gerrit' ? 'Gerrit' : provider
}

export function useDiscoveryStatus(onChange: () => void, expedited = false) {
  const status = useData<Page<DiscoverySource>>('scm-discovery-status', signal => api('/discovery', { signal }))
  const reload = status.reload
  const configured = Boolean(status.data?.items.some(source => source.configured || source.status === 'misconfigured'))
  const notifyChange = useRef(onChange)
  notifyChange.current = onChange
  const previous = useRef('')
  const fingerprint = status.data || status.error ? JSON.stringify([status.error, status.data?.items.map(source => [
    source.provider, source.configured, source.discovery_enabled, source.status, source.discovery_coverage,
    source.checked_at, source.last_success_at, source.refresh_queued,
  ])]) : ''

  useEffect(() => {
    if (!fingerprint) return
    const changed = previous.current !== fingerprint
    const known = Boolean(previous.current)
    previous.current = fingerprint
    // Watch can change cached artifact facts without writing Discovery status.
    const watching = configured && !expedited && !status.error
    if (watching || changed && (known || configured || status.error)) notifyChange.current()
  }, [fingerprint, configured, expedited, status.data, status.error])

  useEffect(() => {
    if (!configured && !expedited && !status.error) return
    const poll = () => { if (document.visibilityState === 'visible') reload() }
    const interval = window.setInterval(poll, expedited ? 500 : 3000)
    document.addEventListener('visibilitychange', poll)
    return () => {
      window.clearInterval(interval)
      document.removeEventListener('visibilitychange', poll)
    }
  }, [configured, expedited, reload, status.error])

  return status
}
