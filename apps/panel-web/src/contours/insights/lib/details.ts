import { ApiError } from '@/lib/net/errors'
import { arr, nullable, num, obj, str } from '@/lib/net/parse'

const text = nullable(str)
const device = obj({ id: str, userId: str, username: str, hwid: str, label: text, client: text,
  firstSeenAt: str, lastSeenAt: str, used: num, cap: nullable(num) })
export const devices = obj({ rows: arr(device), total: num, users: num, atLimit: num,
  distribution: arr(obj({bucket: str, users: num})) })
export type Device = ReturnType<typeof device>

export const fetches = obj({ rows: arr(obj({ id: str, username: str, at: str, client: str, userAgent: text, format: text, address: text })),
  total: num, users: num, clients: arr(obj({client: str, count: num})), byHourUtc: arr(num), hostChangedAt: text })
export const oldServer = (err: unknown) => err instanceof ApiError && (err.status === 501 || (err.status === 404 && err.code !== 'HOST_NOT_FOUND'))
export const PAGE_SIZE = 50
