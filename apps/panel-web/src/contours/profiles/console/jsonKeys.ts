// JSON.parse checks the grammar first. It discards earlier duplicate keys,
// so walk the original tokens before accepting the resulting object.
export class ConsoleIssue extends Error {
  readonly offset: number

  constructor(message: string, offset: number) {
    super(message)
    this.offset = offset
  }
}

export function keyPositions(text: string, duplicate: string) {
  type Scope = { path: string; keys: Set<string>; index?: number }
  const scopes: Scope[] = []
  const positions = new Map<string, number>()
  let next = ''
  for (const token of text.matchAll(/"(?:[^"\\]|\\.)*"|[{}[\],]/g)) {
    const scope = scopes.at(-1)
    if (token[0] === '{' || token[0] === '[') {
      const array = token[0] === '['
      scopes.push({ path: next, keys: new Set(), index: array ? 0 : undefined })
      if (array) next += '[0]'
    } else if (token[0] === '}' || token[0] === ']') {
      scopes.pop()
    } else if (token[0] === ',') {
      if (scope?.index !== undefined) next = scope.path + '[' + (++scope.index) + ']'
    } else {
      let after = token.index + token[0].length
      while (after < text.length && /\s/.test(text.charAt(after))) after++
      if (!scope || text[after] !== ':') continue
      const key = JSON.parse(token[0]) as string
      if (scope.keys.has(key)) throw new ConsoleIssue(duplicate, token.index)
      scope.keys.add(key)
      next = scope.path ? scope.path + '.' + key : key
      positions.set(next, token.index)
    }
  }
  return positions
}
