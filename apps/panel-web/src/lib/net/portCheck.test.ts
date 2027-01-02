import { afterEach, expect, it, vi } from 'vitest'
import { checkNodePort, portRefusalOf } from '@/lib/net/portCheck'
import { ApiError } from '@/lib/net/errors'

afterEach(() => vi.unstubAllGlobals())

const port = 443
const tcp = { port, transport: 'tcp' } as const
const profile = { ...tcp, kind: 'profile', name: 'fixture' }
const clear = { ok: true, certainty: 'full', conflicts: [], otherTransport: null, note: null }

function check(body: unknown) {
  vi.stubGlobal('fetch', async () => Response.json(body))
  return checkNodePort('node', tcp)
}

it('keeps a UDP owner separate from TCP conflicts', async () => {
  const data = { ...clear, otherTransport: { holder: { ...profile, transport: 'udp' } } }
  await expect(check(data)).resolves.toEqual(data)
})

it.each([
  { ...clear, ok: false },
  { ...clear, conflicts: [profile] },
  { ...clear, ok: false, conflicts: [{ ...profile, port: 444 }] },
  { ...clear, ok: false, conflicts: [{ ...profile, transport: 'udp' }] },
  { ...clear, ok: false, conflicts: [{ ...profile, kind: 'core-service' }] },
  { ...clear, otherTransport: { holder: profile } },
  { ...clear, note: 'reserved-ports-unknown' },
  { ...clear, certainty: 'known' },
])('rejects inconsistent port data %#', async (data) => {
  await expect(check(data)).rejects.toMatchObject({ code: 'BAD_RESPONSE' })
})

it('retains a write refusal even when the proxy drops conflict details', () => {
  const code = 'PORT_TAKEN_CASCADE'
  const conflict = { ...profile, kind: 'cascade' }
  for (const conflicts of [[conflict], undefined, [{ kind: 'unexpected' }]]) {
    const result = portRefusalOf(new ApiError({ status: 409, code, body: { conflicts } }))
    expect(result).toEqual({ code, conflicts: conflicts?.[0] === conflict ? [conflict] : [] })
  }
  expect(portRefusalOf(new ApiError({ status: 409, code: 'OTHER' }))).toBeNull()
})
