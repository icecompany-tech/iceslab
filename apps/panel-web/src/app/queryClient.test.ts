import { describe, expect, it } from 'vitest'
import { ApiError, queryRetryDelay, shouldRetryQuery } from '@/lib/net/errors'

describe('query retry policy', () => {
  it('does not retry a rate limit refusal', () => {
    expect(shouldRetryQuery(0, new ApiError({ status: 429, retryAfter: 12 }))).toBe(false)
  })

  it('honours Retry-After for retryable server failures', () => {
    expect(queryRetryDelay(0, new ApiError({ status: 503, retryAfter: 7 }))).toBe(7000)
  })

  it('keeps network/server retries bounded without a header', () => {
    expect(shouldRetryQuery(0, new ApiError({ status: 503 }))).toBe(true)
    expect(shouldRetryQuery(2, new ApiError({ status: 503 }))).toBe(false)
    expect(queryRetryDelay(8, new Error('offline'))).toBe(30_000)
  })
})
