export function diffHeaderPath(line: string): string | undefined {
  if (!line.startsWith('[') || !line.endsWith(']')) return undefined
  if (line.startsWith('[write ')) return line.slice(7, -1) || undefined
  const hash = line.lastIndexOf('#')
  if (hash > 1 && hash < line.length - 2) return line.slice(1, hash)
}

export function* diffBody(content: string) {
  for (const row of content.split(/\r?\n/)) {
    if (row.trim() === '---') break
    yield row
  }
}

export const diffRowPrefix = /^[ \t]*([+-]?)(\d+):/

export function isUnifiedDiffContent(content: string): boolean {
  const header = content.split(/\r?\n/, 1)[0] ?? ''
  if (diffHeaderPath(header)) return true
  for (const row of diffBody(content)) {
    if (diffRowPrefix.exec(row)?.[1]) return true
  }
  return false
}
