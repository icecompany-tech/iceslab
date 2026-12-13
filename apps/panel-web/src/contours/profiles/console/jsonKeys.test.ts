import { describe, expect, it } from 'vitest'
import { defaults } from '@/contours/profiles/lib/profileDefaults'
import { consoleError, fromForm, readInbound } from './createInbound'
import { keyPositions } from './jsonKeys'

describe('profile console input', () => {
  const values = defaults(null)
  const source = JSON.stringify(fromForm(values), null, 2)
  it('rejects the second spelling of a field before JSON.parse can silently select it', () => {
    const text = source.replace('"port": null', '"port": 7777,\n  "p\\u006frt": null')
    expect.assertions(1)
    try { readInbound(text, values, 'duplicate') }
    catch (error) {
      expect(consoleError(error, text)).toEqual({ line: 5, column: 3, reason: 'duplicate' })
    }
  })
  it('handles object scopes and quoted punctuation in strings', () => {
    const text = JSON.stringify({ list: [{ name: '"}":\\' }, { name: '{' }], name: 'a' })
    expect(() => keyPositions(text, 'duplicate')).not.toThrow()
    expect(() => keyPositions('{"list":[{"a":0,"a":1}]}', 'duplicate')).toThrow('duplicate')
  })
  it('locates an invalid transport on its own line', () => {
    const text = source.replace(/"network": "[^"]+"/, '"network": "unknown"')
    expect.assertions(1)
    try { readInbound(text, values) }
    catch (error) {
      expect(consoleError(error, text).line).toBe(text.split('\n').findIndex(line => line.includes('"network"')) + 1)
    }
  })
  it.each(['raw', 'ws', 'grpc', 'httpupgrade', 'xhttp', 'kcp'] as const)('round trips %s with each Xray console', network => {
    for (const xraySubprotocol of ['vless', 'vmess', 'trojan'] as const) {
      for (const xraySecurity of ['reality', 'tls', 'none'] as const) {
        const form = { ...values, xraySubprotocol, xraySecurity, xrayNetwork: network }
        const raw = fromForm(form)
        expect(fromForm(readInbound(JSON.stringify(raw), form).values)).toEqual(raw)
      }
    }
  })
})
