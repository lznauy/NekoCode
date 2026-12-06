// Go's strings.TrimSpace and Fields use Unicode White_Space.
const whitespace = /\p{White_Space}/u

export function trimUserInput(input: string): string {
  let start = 0
  let end = input.length
  while (start < end && whitespace.test(input[start])) start++
  while (end > start && whitespace.test(input[end - 1])) end--
  return input.slice(start, end)
}

function firstToken(input: string): string {
  return input.match(/\P{White_Space}+/u)?.[0] ?? ''
}

// Mirrors protocol.IsSlashCommandInput. Command arguments may contain paths.
export function isSlashCommandInput(input: string): boolean {
  const token = firstToken(input)
  return token.startsWith('/') && !token.includes('/', 1)
}

export function isHooksBrowserInput(input: string): boolean {
  return firstToken(input).toLowerCase() === '/hooks'
}
