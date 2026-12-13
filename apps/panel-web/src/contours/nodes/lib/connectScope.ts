import type { TestConnectResult } from '@/lib/old/profiles'

export function showUdpWarning(row: Pick<TestConnectResult, 'probe' | 'protocol'>) {
  return row.probe === 'skip' ||
    (row.probe === 'tcp' && ['hysteria', 'amneziawg', 'mieru'].includes(row.protocol))
}
