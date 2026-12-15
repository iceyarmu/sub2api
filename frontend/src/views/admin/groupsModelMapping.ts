const openAIGrokSources = ['gpt-*-astra', 'gpt-*-sol', 'gpt-*-terra', 'gpt-*-luna']

const claudeGrokSources = ['fable', 'opus', 'sonnet', 'haiku'].map(family => `claude-${family}-*@grok`)

export function grokMappingSources(platform?: string): string[] {
  if (platform === 'anthropic') return claudeGrokSources
  return platform === 'openai' ? openAIGrokSources : []
}

export interface GroupModelMappingRow {
  grok?: boolean
  source: string
  target: string
}

export function groupModelMappingToRows(mapping?: Record<string, string>): GroupModelMappingRow[] {
  return Object.entries(mapping || {}).map(([source, target]) => ({ source, target, grok: openAIGrokSources.includes(source) || claudeGrokSources.includes(source) }))
}

export function groupModelMappingToAPI(rows: GroupModelMappingRow[], platform?: string): Record<string, string> {
  const entries = rows.filter(row => !row.grok).map(({ source, target }) => [source.trim(), target.trim()] as const)
  if (entries.some(([source, target]) => !source || !target || source.slice(0, -1).includes('*') || target.includes('*')) ||
      new Set(entries.map(([source]) => source)).size !== entries.length) {
    throw new Error('Invalid model mapping: use unique source models, non-empty targets, and only a trailing * in sources.')
  }
  const allowed = grokMappingSources(platform)
  for (const { grok, source, target } of rows) {
    if (!grok || !allowed.includes(source) || !target.trim()) continue
    if (target.includes('*')) throw new Error('Invalid Grok model mapping')
    entries.push([source, target.trim()])
  }
  return Object.fromEntries(entries)
}
