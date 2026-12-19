import { CORE_SCHEMA, YAML11_SCHEMA, YAMLException, constructFromEvents, getScalarValue, parseEvents,
  EVENT_ALIAS, EVENT_DOCUMENT, EVENT_MAPPING, EVENT_POP, EVENT_SCALAR, EVENT_SEQUENCE, type Event } from 'js-yaml'
import type { Locale } from '@/lib/i18n'
import type { FormValues } from '@/contours/profiles/lib/profileFormValues'
import { isObject } from './createInbound'

const issues = {
  ru: {
    alias: 'Ссылки YAML здесь недоступны',
    document: 'Ожидается один документ YAML',
    version: 'Неподдерживаемая версия YAML',
    syntax: 'Ошибка YAML',
    section: 'Ожидается раздел конфигурации',
    field: 'Поле не поддерживается профилем',
    proxy: 'Ожидается proxy с rewriteHost: true',
    url: 'Введите адрес HTTP или HTTPS',
    password: 'Проверьте пароль Salamander',
    range: 'Введите скорость от 1 до 10000 mbps',
    direction: 'Укажите up или down',
    ignore: 'При заданной скорости уберите ignoreClientBandwidth',
  },
  en: {
    alias: 'YAML aliases are not supported here',
    document: 'Enter one YAML document',
    version: 'Unsupported YAML version',
    syntax: 'Invalid YAML syntax',
    section: 'Expected a configuration mapping',
    field: 'This field is not supported by the profile',
    proxy: 'Use proxy mode with rewriteHost: true',
    url: 'Enter an HTTP or HTTPS URL',
    password: 'Check the Salamander password',
    range: 'Enter a rate from 1 to 10000 mbps',
    direction: 'Specify up or down',
    ignore: 'Remove ignoreClientBandwidth when a rate is set',
  },
}

const mask = '••••••••••••'
export const isNativeHysteria = (v: FormValues) => v.protocol === 'hysteria' && v.engine === 'native'
export const hysteriaFile = { file: 'config.yaml', engine: 'hysteria' }

export function printHysteria(v: FormValues): string {
  const sections: string[] = []
  if (v.hyObfsPassword) {
    sections.push('obfs:\n  type: salamander\n  salamander:\n    password: ' + JSON.stringify(mask))
  }
  if (v.hyMasqueradeUrl) {
    // JSON quoting is valid YAML. YAML also treats some C1 characters as line breaks.
    const url = JSON.stringify(v.hyMasqueradeUrl).replace(/[\u007f-\u009f\u2028\u2029]/gu,
      char => '\\u' + char.charCodeAt(0).toString(16).padStart(4, '0'))
    sections.push('masquerade:\n  type: proxy\n  proxy:\n    url: ' + url + '\n    rewriteHost: true')
  }
  if (v.hyBrutalUp || v.hyBrutalDown) {
    const rates = ['bandwidth:']
    if (v.hyBrutalUp) rates.push('  up: ' + v.hyBrutalUp + ' mbps')
    if (v.hyBrutalDown) rates.push('  down: ' + v.hyBrutalDown + ' mbps')
    sections.push(rates.join('\n'))
  } else sections.push('ignoreClientBandwidth: true')
  return sections.join('\n\n')
}

function locationError(text: string, offset: number, reason: string): Error {
  const lines = text.slice(0, offset).split(/\r\n|\r|\n/)
  return Error(reason + ' (line ' + lines.length + ' column ' + (lines[lines.length - 1]!.length + 1) + ')')
}

/** Locate a mapping value in the original document, including flow maps and quoted keys. */
function valueOffset(source: string, events: Event[], path: readonly string[]): number {
  let index = 1
  function skipNode() {
    let depth = 0
    do {
      const node = events[index++]
      if (node?.type === EVENT_MAPPING || node?.type === EVENT_SEQUENCE) depth++
      else if (node?.type === EVENT_POP) depth--
    } while (depth > 0 && index < events.length)
  }
  for (const part of path) {
    if (events[index++]?.type !== EVENT_MAPPING) return 0
    while (events[index] && events[index]!.type !== EVENT_POP) {
      const key = events[index]
      skipNode()
      if (key?.type === EVENT_SCALAR && getScalarValue(source, key) === part) break
      skipNode()
    }
  }
  const value = events[index]
  if (!value) return 0
  if (value.type === EVENT_SCALAR) return value.valueStart
  return 'start' in value ? value.start : 0
}

export function readHysteria(text: string, v: FormValues, locale: Locale = 'ru'): FormValues {
  const words = issues[locale]
  let events: Event[]
  let raw: unknown
  try {
    events = parseEvents(text, {})
    const alias = events.find(event => event.type === EVENT_ALIAS)
    if (alias) throw locationError(text, Math.max(0, alias.anchorStart - 1), words.alias)
    const documents = events.filter(event => event.type === EVENT_DOCUMENT)
    if (documents.length !== 1) throw locationError(text, 0, words.document)
    const directive = documents[0]!.directives.find(d => d.kind === 'yaml')
    const version = directive?.version
    if (version && version !== '1.1' && version !== '1.2') throw locationError(text, 0, words.version)
    const schema = version === '1.1' ? YAML11_SCHEMA : CORE_SCHEMA
    raw = constructFromEvents(events, { source: text, schema, maxAliases: 0 })[0]
  } catch (error) {
    if (error instanceof YAMLException) throw locationError(text, error.mark?.position ?? 0, words.syntax)
    throw error
  }
  function fail(path: string, reason: string, field?: string): never {
    const parts = path ? path.split('.') : []
    if (field !== undefined) parts.push(field)
    throw locationError(text, valueOffset(text, events, parts), reason)
  }
  function section(value: unknown, path: string, keys: string[]): Record<string, unknown> {
    if (!isObject(value)) fail(path, words.section)
    for (const key of Object.keys(value)) {
      if (!keys.includes(key)) fail(path, words.field, key)
    }
    return value
  }
  const root = section(raw, '', ['masquerade', 'obfs', 'bandwidth', 'ignoreClientBandwidth'])
  const next: FormValues = { ...v, hyMasqueradeUrl: '', hyObfsPassword: '', hyBrutalUp: '', hyBrutalDown: '' }
  if ('masquerade' in root) {
    const m = section(root.masquerade, 'masquerade', ['type','proxy'])
    const proxy = section(m.proxy, 'masquerade.proxy', ['url','rewriteHost'])
    if (m.type !== 'proxy' || ('rewriteHost' in proxy && proxy.rewriteHost !== true)) fail('masquerade', words.proxy)
    let url: URL | undefined
    try { if (typeof proxy.url === 'string') url = new URL(proxy.url) } catch { /* The field error below keeps the draft open. */ }
    if (!url || !['https:', 'http:'].includes(url.protocol) || typeof proxy.url !== 'string' || /\s/.test(proxy.url)) fail('masquerade.proxy.url', words.url)
    next.hyMasqueradeUrl = proxy.url
  }
  if ('obfs' in root) {
    const block = section(root.obfs, 'obfs', ['type','salamander'])
    const detail = section(block.salamander, 'obfs.salamander', ['password'])
    if (block.type !== 'salamander' || typeof detail.password !== 'string' || !detail.password || (detail.password === mask && !v.hyObfsPassword)) fail('obfs', words.password)
    next.hyObfsPassword = detail.password === mask ? v.hyObfsPassword : detail.password
  }
  if ('bandwidth' in root) {
    const bw = section(root.bandwidth, 'bandwidth', ['up','down'])
    function rate(key: string): number | '' {
      if (!(key in bw)) return ''
      const match = /^(\d+) mbps$/i.exec(String(bw[key]))
      const value = Number(match?.[1])
      if (!Number.isInteger(value) || value < 1 || value > 10000) fail('bandwidth.' + key, words.range)
      return value
    }
    next.hyBrutalUp = rate('up')
    next.hyBrutalDown = rate('down')
    if (!next.hyBrutalUp && !next.hyBrutalDown) fail('bandwidth', words.direction)
  }
  if ('ignoreClientBandwidth' in root && (root.ignoreClientBandwidth !== true || 'bandwidth' in root)) fail('ignoreClientBandwidth', words.ignore)
  return next
}
