import { expect, it } from 'vitest'
import { showUdpWarning } from './connectScope'

it.each(['hysteria', 'amneziawg', 'mieru'])('limits %s results to TCP reachability', (protocol) => {
  expect(showUdpWarning({ protocol, probe: 'tcp' })).toBe(true)
})

it('preserves legacy skip and leaves other checks alone', () => {
  expect(showUdpWarning({ protocol: 'legacy', probe: 'skip' })).toBe(true)
  expect(showUdpWarning({ protocol: 'shadowsocks', probe: 'tcp' })).toBe(false)
  expect(showUdpWarning({ protocol: 'xray', probe: 'tls' })).toBe(false)
})
