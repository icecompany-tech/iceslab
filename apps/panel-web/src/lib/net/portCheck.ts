import { request } from '@/lib/net/client'
import { isApiError } from '@/lib/net/errors'
import type { operations } from '@/lib/net/operator'
import { arr, bool, nullable, num, obj, oneOf, str, type Parser } from '@/lib/net/parse'

type PortCheck = operations['checkNodePort']
type Input = PortCheck['requestBody']['content']['application/json']
export type PortCheckResult = PortCheck['responses'][200]['content']['application/json']
export type PortOwner = PortCheckResult['conflicts'][number]
export type PortTakenCode = 'PORT_TAKEN_PROFILE' | 'PORT_TAKEN_CASCADE' | 'PORT_TAKEN_CORE_SERVICE'

const socket = obj({ kind: oneOf(['profile', 'cascade', 'core-service']), port: num, transport: oneOf(['tcp', 'udp']) })
const owner: Parser<PortOwner> = (value, path) => {
  const { kind, port, transport } = socket(value, path)
  if (!Number.isInteger(port) || port < 1 || port > 65535) throw new Error('Invalid owner port')
  if (kind === 'core-service') return { kind, port, transport, ...obj({ ownerKey: str })(value, path) }
  return { kind, port, transport, ...obj({ name: str })(value, path) }
}

const result = obj({
  ok: bool,
  certainty: oneOf(['full', 'partial']),
  conflicts: arr(owner),
  otherTransport: nullable(obj({ holder: owner })),
  note: nullable(oneOf(['reserved-ports-unknown'])),
})

export function checkNodePort(nodeId: string, input: Input): Promise<PortCheckResult> {
  return request(`/api/nodes/${nodeId}/port-check`, (value) => {
    const data = result(value)
    const other = data.otherTransport?.holder
    if (data.ok !== (data.conflicts.length === 0) || (data.certainty === 'full') !== (data.note === null)
        || data.conflicts.some(c => c.port !== input.port || c.transport !== input.transport)
        || (other && (other.port !== input.port || other.transport === input.transport))) {
      throw new Error('Inconsistent port check')
    }
    return data
  }, { method: 'POST', body: input })
}

// A conflict can appear between the advisory check and the write.
export function portRefusalOf(err: unknown): { code: PortTakenCode; conflicts: PortOwner[] } | null {
  if (!isApiError(err)) return null
  const code = err.code
  if (code !== 'PORT_TAKEN_PROFILE' && code !== 'PORT_TAKEN_CASCADE' && code !== 'PORT_TAKEN_CORE_SERVICE') return null
  try {
    return { code, conflicts: obj({ conflicts: arr(owner) })(err.body).conflicts }
  } catch {
    return { code, conflicts: [] }
  }
}
