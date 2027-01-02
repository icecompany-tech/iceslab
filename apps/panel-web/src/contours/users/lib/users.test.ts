import { describe, expect, it } from 'vitest'
import { subscriptionUrl, withProtocol } from '@/contours/users/lib/users'

describe('subscriptionUrl', () => {
  it('keeps the server prefix and produces a copyable URL from the effective public origin', () => {
    expect(subscriptionUrl('tok', { publicUrl: 'https://sub.example.test', subscriptionPathPrefix: '/sub' })).toBe('https://sub.example.test/sub/tok')
    expect(subscriptionUrl('tok', { publicUrl: 'https://sub.example.test/', subscriptionPathPrefix: '/sub/' })).toBe('https://sub.example.test/sub/tok')
    expect(withProtocol('https://sub.example.test/sub/tok', 'xray')).toBe('https://sub.example.test/sub/tok?protocols=xray')
  })

  it('refuses stale or unsafe address pieces instead of showing a wrong domain', () => {
    const valid = { publicUrl: 'https://sub.example.test', subscriptionPathPrefix: '/sub' }
    expect(subscriptionUrl('tok', { ...valid, publicUrl: 'https://panel.example.test/panel' })).toBeNull()
    expect(subscriptionUrl('tok', { ...valid, publicUrl: 'https://sub.example.test?next=panel' })).toBeNull()
    expect(subscriptionUrl('tok', { ...valid, subscriptionPathPrefix: 'sub' })).toBeNull()
    expect(subscriptionUrl('tok', { ...valid, subscriptionPathPrefix: '/sub/../other' })).toBeNull()
    expect(subscriptionUrl('tok/other', valid)).toBeNull()
    expect(subscriptionUrl('', valid)).toBeNull()
  })
})
