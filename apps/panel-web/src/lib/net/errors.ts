/** Not an answer at all: the network failed, or the time limit ran out. */
export const NO_ANSWER = 0

export class ApiError extends Error {
  readonly status: number
  /** The server's machine code, `error` in its JSON body. */
  readonly code: string | null
  /** The server's own words, `message` in its JSON body. */
  readonly serverMessage: string | null
  readonly body: unknown
  /** Seconds, from the Retry-After header (delay-seconds or HTTP-date). */
  readonly retryAfter: number | null

  constructor(init: { status: number; code?: string | null; serverMessage?: string | null; body?: unknown; retryAfter?: number | null }) {
    super(init.code ?? `HTTP ${init.status}`)
    this.name = 'ApiError'
    this.status = init.status
    this.code = init.code ?? null
    this.serverMessage = init.serverMessage ?? null
    this.body = init.body
    this.retryAfter = init.retryAfter ?? null
  }

  /** The shape the helpers of the frozen panel read a refusal in (lib/old, copied libs). */
  get response(): { status: number; data: unknown } {
    return { status: this.status, data: this.body }
  }
}

/** Input checked first: null, a string and a foreign shape are "not mine" (F-K7). */
export const isApiError = (err: unknown): err is ApiError => err instanceof ApiError

const isRefusal = (err: unknown) => isApiError(err) && err.status >= 400 && err.status < 500

/** Shared TanStack Query policy: never multiply an operator-visible 4xx. */
export const shouldRetryQuery = (failureCount: number, err: unknown): boolean => !isRefusal(err) && failureCount < 2

/** Honour a server supplied Retry-After when a retry is actually allowed. */
export const queryRetryDelay = (attemptIndex: number, err: unknown): number => {
  if (isApiError(err) && err.retryAfter !== null) return Math.max(0, err.retryAfter * 1000)
  return Math.min(1000 * 2 ** attemptIndex, 30_000)
}
