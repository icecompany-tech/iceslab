import type { TestConnectResult } from '@/lib/old/profiles'

export function showUdpWarning(row: Pick<TestConnectResult, 'probe' | 'protocol'>) {
  return row.probe === 'skip' ||
    (row.probe === 'tcp' && ['hysteria', 'amneziawg', 'mieru'].includes(row.protocol))
}

export type ConnectFailureKind = 'endpoint-not-approved' | 'probe-failed'

/** Keep a server-side endpoint refusal distinct from a failed network probe. */
export function connectFailureKind(error: string | undefined): ConnectFailureKind | null {
  if (!error) return null
  const text = error.toLowerCase()
  if (text.includes('endpoint not approved')) return 'endpoint-not-approved'
  if (text.includes('probe failed')) return 'probe-failed'
  return null
}
