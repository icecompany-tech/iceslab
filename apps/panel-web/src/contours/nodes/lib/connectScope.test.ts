import { expect, it } from 'vitest'
import { connectFailureKind, showUdpWarning } from './connectScope'

it.each(['hysteria', 'amneziawg', 'mieru'])('limits %s results to TCP reachability', (protocol) => {
  expect(showUdpWarning({ protocol, probe: 'tcp' })).toBe(true)
})

it('preserves legacy skip and leaves other checks alone', () => {
  expect(showUdpWarning({ protocol: 'legacy', probe: 'skip' })).toBe(true)
  expect(showUdpWarning({ protocol: 'shadowsocks', probe: 'tcp' })).toBe(false)
  expect(showUdpWarning({ protocol: 'xray', probe: 'tls' })).toBe(false)
})

it('distinguishes an endpoint refusal from a failed probe', () => {
  expect(connectFailureKind('endpoint not approved')).toBe('endpoint-not-approved')
  expect(connectFailureKind('probe failed: timeout')).toBe('probe-failed')
  expect(connectFailureKind('ECONNRESET')).toBeNull()
})
