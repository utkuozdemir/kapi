// The same rules as matchesModelPattern in internal/config/upstream.go: "*" matches any text, also with a slash, and
// upper and lower case are the same.
export function matchesPattern(pattern: string, name: string): boolean {
  const parts = pattern.toLowerCase().split('*')
  let rest = name.toLowerCase()
  if (!rest.startsWith(parts[0])) {
    return false
  }
  rest = rest.slice(parts[0].length)
  if (parts.length === 1) {
    return rest === ''
  }
  for (const part of parts.slice(1, -1)) {
    const at = rest.indexOf(part)
    if (at < 0) {
      return false
    }
    rest = rest.slice(at + part.length)
  }
  return rest.endsWith(parts[parts.length - 1])
}

export function matchesAny(patterns: string[], name: string): boolean {
  return patterns.some((p) => matchesPattern(p, name))
}

// The pattern which covers everything that a search for this text shows.
export function patternForSearch(text: string): string {
  const trimmed = text.trim()
  return trimmed.includes('*') ? trimmed : `*${trimmed}*`
}

export function togglePattern(patterns: string[], pattern: string): string[] {
  const same = (p: string) => p.toLowerCase() === pattern.toLowerCase()
  return patterns.some(same) ? patterns.filter((p) => !same(p)) : [...patterns, pattern]
}
