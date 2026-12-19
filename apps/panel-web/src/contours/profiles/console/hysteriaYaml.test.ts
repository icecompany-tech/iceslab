import { describe, expect, it } from 'vitest'
import { defaults } from '@/contours/profiles/lib/profileDefaults'
import { printHysteria, readHysteria } from './hysteriaYaml'

const initial = { ...defaults(null), protocol: 'hysteria' as const, hyMasqueradeUrl: 'https://one.example', hyObfsPassword: 'synthetic-test', hyPortHopStart: 3000, hyPortHopEnd: 3010 }
describe('Hysteria YAML', () => {
  it('preserves a masked password, non-editor fields and a change of URL', () => {
    const text = printHysteria(initial)
    expect(text).not.toContain(initial.hyObfsPassword)
    expect(readHysteria(text.replace('one.example', 'two.example'), initial)).toEqual({ ...initial, hyMasqueradeUrl: 'https://two.example' })
  })
  it('preserves URL punctuation, escaping and a Unicode control character in a quoted value', () => {
    const config = { ...initial, hyMasqueradeUrl: 'https://one.example/a"b\\c?q=1:2#x\u0085y' }
    expect(readHysteria(printHysteria(config), config)).toEqual(config)
  })
  it('round trips one-way and two-way limits', () => {
    for (const config of [{ ...initial, hyBrutalUp: 25 }, { ...initial, hyBrutalUp: 25, hyBrutalDown: 50 }]) {
      expect(readHysteria(printHysteria(config), config)).toEqual(config)
    }
  })
  it('keeps directives, quoted keys and flow mappings readable', () => {
    const text = '%YAML 1.1\n---\nignoreClientBandwidth: yes\n"masquerade": {type: proxy, proxy: {url: "https://one.example/a#b"}}'
    expect(readHysteria(text, initial).hyMasqueradeUrl).toBe('https://one.example/a#b')
  })

  it('points to a bad nested value without echoing the YAML source', () => {
    expect(() => readHysteria('bandwidth:\r\n  "up": bad', initial))
      .toThrow(/^Введите скорость от 1 до 10000 mbps \(line 2 column 9\)$/)
    expect(() => readHysteria('obfs: [private-draft', initial)).toThrow(/^Ошибка YAML \(line \d+ column \d+\)$/)
  })

  it('rejects aliases, an unsupported directive and multiple documents', () => {
    expect(() => readHysteria('a: &example true\nignoreClientBandwidth: *example', initial)).toThrow(/Ссылки YAML/)
    expect(() => readHysteria('%YAML 1.3\n---\nignoreClientBandwidth: true', initial)).toThrow(/версия YAML/)
    expect(() => readHysteria('---\n{}\n---\n{}', initial)).toThrow(/один документ/)
  })

  it('reports an unknown field in English without repeating draft input', () => {
    expect(() => readHysteria('private-draft-key: private-draft-value', initial, 'en'))
      .toThrow(/^This field is not supported by the profile \(line 1 column 20\)$/)
  })

  it.each(['port: 100', 'bandwidth: [', 'bandwidth: {down: 0 mbps}', 'obfs: null','ignoreClientBandwidth: true\nignoreClientBandwidth: true','masquerade: {type: proxy, proxy: {url: file:///data}}'])('rejects an invalid document', text => {
    expect(() => readHysteria(text, initial)).toThrow()
  })
})
