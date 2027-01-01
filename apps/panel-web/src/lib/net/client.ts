// The one door to the server. Credentials are the httpOnly session cookie: no token is
// read, kept or sent by this code (F-14), the login response's `token` field is ignored.
import { ApiError, NO_ANSWER } from '@/lib/net/errors'
import { isRecord, type Parser } from '@/lib/net/parse'

function retryAfterOf(res: Response): number | null {
  const header = res.headers.get('retry-after')?.trim()
  if (!header) return null
  if (/^\d+$/.test(header)) {
    const seconds = Number(header)
    return Number.isSafeInteger(seconds) ? seconds : null
  }
  const at = Date.parse(header)
  if (Number.isNaN(at)) return null
  // RFC 9110 dates are relative to the server clock. Prefer its Date header;
  // performance's epoch clock is the browser-side fallback when a proxy omits it.
  const serverDate = res.headers.get('date')
  const serverNow = serverDate === null ? performance.timeOrigin + performance.now() : Date.parse(serverDate)
  const now = Number.isNaN(serverNow) ? performance.timeOrigin + performance.now() : serverNow
  return Math.max(0, Math.ceil((at - now) / 1000))
}

async function refusalOf(res: Response): Promise<ApiError> {
  let body: unknown = null
  try {
    body = await res.json()
  } catch {
    // A proxy's HTML page or an empty body: the status is all there is.
  }
  const record = isRecord(body) ? body : {}
  return new ApiError({
    status: res.status,
    code: typeof record.error === 'string' ? record.error : null,
    serverMessage: typeof record.message === 'string' ? record.message : null,
    body,
    retryAfter: retryAfterOf(res),
  })
}

interface Send {
  method?: 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE'
  body?: unknown
  params?: Record<string, string | number | boolean | undefined>
  timeoutMs?: number
  cache?: 'no-store'
  headers?: Record<string, string>
}

function urlOf(path: string, params: Send['params']): string {
  if (!params) return path
  const query = new URLSearchParams()
  for (const [key, value] of Object.entries(params)) {
    if (value !== undefined) query.set(key, String(value))
  }
  const text = query.toString()
  return text ? `${path}?${text}` : path
}

async function send({ method = 'GET', body, params, timeoutMs, cache, headers: extraHeaders }: Send, path: string): Promise<Response> {
  let res: Response
  try {
    const headers = new Headers(extraHeaders)
    if (body !== undefined && !(body instanceof FormData)) headers.set('Content-Type', 'application/json')
    res = await fetch(urlOf(path, params), {
      method,
      credentials: 'same-origin',
      ...(cache ? { cache } : {}),
      // A file upload sets its own boundary; negotiated response headers remain safe.
      headers: headers.has('Content-Type') || [...headers.keys()].length > 0 ? headers : undefined,
      body: body === undefined || body instanceof FormData ? body : JSON.stringify(body),
      signal: timeoutMs === undefined ? undefined : AbortSignal.timeout(timeoutMs),
    })
  } catch {
    throw new ApiError({ status: NO_ANSWER })
  }
  if (!res.ok) throw await refusalOf(res)
  return res
}

/** A JSON answer, read through its parser. A shape the parser refuses is a failure, not data. */
export async function request<T>(path: string, parse: Parser<T>, options: Send = {}): Promise<T> {
  const res = await send(options, path)
  let json: unknown
  try {
    json = await res.json()
  } catch {
    throw new ApiError({ status: res.status, code: 'BAD_RESPONSE' })
  }
  try {
    return parse(json)
  } catch (err) {
    throw new ApiError({ status: res.status, code: 'BAD_RESPONSE', serverMessage: err instanceof Error ? err.message : null, body: json })
  }
}

/** For the frozen domain layer only (lib/old): the body as it came, nothing when it is empty. */
export async function requestLoose(path: string, options: Send = {}): Promise<unknown> {
  return (await requestLooseWithHeaders(path, options)).data
}

/** The frozen domain layer normally needs only JSON; inventory editing also needs its version headers. */
export async function requestLooseWithHeaders(path: string, options: Send = {}): Promise<{ data: unknown; headers: Headers }> {
  const res = await send(options, path)
  const text = await res.text()
  if (text === '') return { data: undefined, headers: res.headers }
  try {
    return { data: JSON.parse(text), headers: res.headers }
  } catch {
    return { data: text, headers: res.headers }
  }
}

/** An answer whose body nothing reads: 204, or a write that only has to go through. */
export async function requestVoid(path: string, options: Send = {}): Promise<void> {
  await send(options, path)
}

/** An authenticated installation download. Reject a proxy HTML fallback. */
export async function requestTextFile(path: string, body: unknown): Promise<Blob> {
  const res = await send({ method: 'POST', body }, path)
  if (!res.headers.get('content-type')?.startsWith('text/plain')) throw new ApiError({ status: res.status, code: 'BAD_RESPONSE' })
  return res.blob()
}
