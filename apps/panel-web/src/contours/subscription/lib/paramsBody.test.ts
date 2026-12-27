import { describe, expect, it } from 'vitest'
import { cleanDead, draftOfSettings, intervalValid, paramsBody, publicHostValid, sampleBytes, supportUrlValid } from '@/contours/subscription/lib/paramsBody'
import type { AdminSettings } from '@/lib/old/settings'

const settings = (over: Partial<AdminSettings> = {}) => ({ brandName: 'Iceslab', subscriptionUpdateIntervalHours: 24, subscriptionRoutingPreset: 'proxy-all', subscriptionDefaultFormat: 'plain', subscriptionLinkShape: 'per-exit', subscriptionSupportUrl: 'https://t.me/x', ...over }) as AdminSettings

describe('paramsBody', () => {
  it('untouched form sends nothing, stored values come back as they are', () => {
    const draft = draftOfSettings(settings({ subscriptionDeadTexts: { expired: { ru: 'да' } } }))
    expect(paramsBody(draft, draft)).toEqual({})
  })

  it('a change sends only itself, an emptied field clears with null', () => {
    const stored = draftOfSettings(settings())
    expect(paramsBody(stored, { ...stored, profileTitle: ' Ice ' })).toEqual({ subscriptionProfileTitle: 'Ice' })
    expect(paramsBody(stored, { ...stored, supportUrl: '' })).toEqual({ subscriptionSupportUrl: null })
    expect(paramsBody(stored, { ...stored, interval: '12' })).toEqual({ subscriptionUpdateIntervalHours: 12 })
    expect(paramsBody(stored, { ...stored, publicHost: 'sub.example.com' })).toEqual({ subscriptionPublicHost: 'sub.example.com' })
  })

  it('whitespace is no edit', () => {
    const stored = draftOfSettings(settings())
    expect(paramsBody(stored, { ...stored, announce: '   ' })).toEqual({})
  })

  it('dead texts drop empty branches, all empty is null', () => {
    expect(cleanDead({ expired: { ru: ' ', en: 'x' }, limited: { ru: '' } })).toEqual({ expired: { en: 'x' } })
    expect(cleanDead({ expired: { ru: '' } })).toBeNull()
    const stored = draftOfSettings(settings({ subscriptionDeadTexts: { expired: { ru: 'да' } } }))
    expect(paramsBody(stored, { ...stored, dead: { expired: { ru: '' } } })).toEqual({ subscriptionDeadTexts: null })
  })
})

describe('field checks', () => {
  it('F-11: https, http and tg pass, javascript and data do not', () => {
    for (const ok of ['', 'https://t.me/x', 'http://a.example', 'tg://resolve?domain=x']) expect(supportUrlValid(ok)).toBe(true)
    for (const bad of ['javascript:alert(1)', 'data:text/html,x', 'ftp://a', 'https://', 't.me/x']) expect(supportUrlValid(bad)).toBe(false)
  })

  it('checks the final encoded size of a support link', () => {
    expect(supportUrlValid('https://example.test/' + 'а'.repeat(45))).toBe(false)
    expect(supportUrlValid('https://example.test/' + 'а'.repeat(15))).toBe(true)
  })

  it('accepts the same host and port range as settings updates', () => {
    for (const value of ['', 'sub.example.test', 'HTTPS://sub.example.test:1', 'sub.example.test:65535']) expect(publicHostValid(value)).toBe(true)
    for (const value of ['sub.example.test:0', 'sub.example.test:65536', 'sub.example.test/sub', 'sub.example.test/']) expect(publicHostValid(value)).toBe(false)
  })

  it('accepts canonical IPv4 and ASCII DNS names within the full setting length', () => {
    const longest = [63, 63, 63, 61].map((n) => 'a'.repeat(n)).join('.')
    for (const value of ['0.0.0.0', '255.255.255.255', 'http://192.0.2.1:80', 'HTTPS://SUB-Test.Example:443', '123.a1', 'a.b', 'localhost', longest]) {
      expect(publicHostValid(value), value).toBe(true)
    }
    for (const value of [longest + 'a', 'https://' + longest, 'a'.repeat(64) + '.test']) {
      expect(publicHostValid(value), value).toBe(false)
    }
  })

  it('refuses malformed hosts and numeric endings the browser rejects or rewrites', () => {
    for (const value of [
      '256.256.256.256', '192.0.2.256', '127.1', '127.0.0.01', '0177.0.0.1', '0x7f.0.0.1', '2130706433',
      'sub.123', 'sub.0Xdead', '0xFF', 'https://sub.example.test.', '.example.test', 'sub..test', '-a.test', 'a-.test',
      'a_b.test', 'пример.рф', 'xn--a.test', 'ftp://example.test', 'https://user@sub.test', '[::1]', 'host:00000',
    ]) {
      expect(publicHostValid(value), value).toBe(false)
    }
  })

  it('the interval is whole hours inside the server range', () => {
    for (const ok of ['1', '24', '168']) expect(intervalValid(ok)).toBe(true)
    for (const bad of ['0', '169', '1.5', '', 'x']) expect(intervalValid(bad)).toBe(false)
  })

  it('the sample speaks the server units', () => {
    expect(sampleBytes(45_787_091_200)).toBe('43 GiB')
    expect(sampleBytes(-5)).toBe('0 B')
  })
})
