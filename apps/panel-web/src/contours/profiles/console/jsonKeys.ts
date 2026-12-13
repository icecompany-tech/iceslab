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
  const scopes: Set<string>[] = []
  const positions = new Map<string, number>()
  for (const token of text.matchAll(/"(?:[^"\\]|\\.)*"|[{}]/g)) {
    if (token[0] === '{') scopes.push(new Set())
    else if (token[0] === '}') scopes.pop()
    else {
      let after = token.index + token[0].length
      while (after < text.length && /\s/.test(text.charAt(after))) after++
      const scope = scopes.at(-1)
      if (!scope || text[after] !== ':') continue
      const key = JSON.parse(token[0]) as string
      if (scope.has(key)) throw new ConsoleIssue(duplicate, token.index)
      scope.add(key)
      if (!positions.has(key)) positions.set(key, token.index)
    }
  }
  return positions
}
