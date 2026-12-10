import { CORE_VERSIONS, type CoreInstallRecipe } from '@iceslab/shared'
import { request } from '@/lib/net/client'
import { arr, isRecord, nullable, num, obj, oneOf, optional, str, type Parser } from '@/lib/net/parse'
import { coreCatalogPath } from '@/lib/domain/coreCatalog'

export const recipeEngines = ['naive', 'amneziawg', 'tproxy-server'] as const
export type RecipeEngine = typeof recipeEngines[number]
export const isRecipeEngine = (value: string): value is RecipeEngine => recipeEngines.some(engine => engine === value)
const naive = obj({ engine: oneOf(['naive']), caddy: str, xcaddy: str, forwardproxy: str })
const awg = obj({ engine: oneOf(['amneziawg']), moduleTag: str, moduleCommit: str, toolsTag: str, toolsCommit: str })
const web = obj({ engine: oneOf(['tproxy-server']), commit: str })
export const readRecipe: Parser<CoreInstallRecipe> = (value, path) => {
  if (isRecord(value) && value.engine === 'naive') return naive(value, path)
  if (isRecord(value) && value.engine === 'amneziawg') return awg(value, path)
  return web(value, path)
}
export function blankRecipe(engine: RecipeEngine): CoreInstallRecipe {
  if (engine === 'naive') return { engine, caddy: '', xcaddy: '', forwardproxy: '' }
  if (engine === 'amneziawg') return { engine, moduleTag: '', moduleCommit: '', toolsTag: '', toolsCommit: '' }
  return { engine, commit: '' }
}
export const recipeEntries = (recipe: CoreInstallRecipe): [string, string][] =>
  Object.entries(recipe).filter(([key]) => key !== 'engine')
export function recipeCompatible(engine: string, arch?: string | null) {
  if (!arch) return true
  if (engine === 'tproxy-server') return arch === 'amd64'
  if (engine === 'naive') return arch === 'amd64' || arch === 'arm64'
  return true
}
export function recipeFieldKind(key: string) {
  if (key === 'forwardproxy') return 'pseudo'
  if (key.endsWith('Tag')) return 'tag'
  if (key === 'commit' || key.endsWith('Commit')) return 'commit'
  return 'version'
}
export function validRecipeValue(key: string, value: string) {
  const kind = recipeFieldKind(key)
  if (kind === 'commit') return /^[a-f0-9]{40}$/.test(value)
  if (kind === 'tag') return value.length <= 80 && /^v(?:3\.1|1\.0)\.[0-9]+(?:-[0-9]+)?$/.test(value)
  if (kind === 'pseudo') return /^v0\.0\.0-[0-9]{14}-[0-9a-f]{12}$/.test(value)
  return value.length <= 96 && /^v[0-9]+\.[0-9]+\.[0-9]+$/.test(value)
}
export function recipePairValid(recipe: CoreInstallRecipe) {
  if (recipe.engine !== 'amneziawg') return true
  if (recipe.moduleTag.startsWith('v3.1.') && recipe.toolsTag.startsWith('v3.1.')) return true
  return CORE_VERSIONS['amneziawg-module'].releases.some(row => row.tag === recipe.moduleTag && row.commit === recipe.moduleCommit && row.tag.startsWith('v1.0.'))
    && CORE_VERSIONS['amneziawg-tools'].releases.some(row => row.tag === recipe.toolsTag && row.commit === recipe.toolsCommit && row.tag.startsWith('v1.0.'))
}
export const recipeFilled = (recipe: CoreInstallRecipe) => recipeEntries(recipe).every(([key, value]) => validRecipeValue(key, value)) && recipePairValid(recipe)

const catalog = obj({
  engine: oneOf(recipeEngines), default: nullable(readRecipe), sources: arr(obj({ component: str, repository: str, version: optional(str) })),
})
const selection = obj({ recipe: nullable(readRecipe), revision: num })
export type RecipeSelection = ReturnType<typeof selection>
export const recipeKey = (engine: RecipeEngine) => ['core-recipe', engine] as const
export const selectionKey = (id: string, engine: RecipeEngine) => ['core-recipe-selection', id, engine] as const
const selectionPath = (id: string, engine: RecipeEngine) => '/api/nodes/' + encodeURIComponent(id) + '/core-recipe-selections/' + engine
export const getRecipe = (engine: RecipeEngine) => request(coreCatalogPath(engine) + '/recipe', catalog)
export const getSelection = (id: string, engine: RecipeEngine) => request(selectionPath(id, engine), selection)
export const saveSelection = (id: string, engine: RecipeEngine, recipe: CoreInstallRecipe | null, expectedRevision: number) =>
  request(selectionPath(id, engine), selection, { method: 'PUT', body: { recipe, expectedRevision } })
