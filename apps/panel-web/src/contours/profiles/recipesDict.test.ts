import snapshot from '@iceslab/shared/recipes.snapshot.json'
import { describe, expect, it } from 'vitest'
import { recipeText } from '@/contours/profiles/lib/recipes'
import { DICT } from '@/contours/profiles/recipesDict'

const ID = 'telegram-web-tproxy-websocket'
function sourceRecipe() {
  const candidate = snapshot.recipes.find((recipe) => recipe.id === ID)
  if (!candidate) throw new Error(`missing recipe fixture: ${ID}`)
  return candidate
}

const source = sourceRecipe()

function localized(dict: typeof DICT.ru) {
  const prefix = `recipes.cards.${ID}.`
  const card = dict.cards[ID]
  return recipeText(
    source,
    (key) => key.startsWith(prefix) && card !== undefined,
    (key) => card?.[key.slice(prefix.length) as keyof typeof card],
  )
}

describe('telegram WEB recipe words', () => {
  it('has a Russian translation and keeps the registry English fallback', () => {
    const ru = localized(DICT.ru)
    expect(ru).toEqual({
      name: 'WEB (tproxy-server, WebSocket)',
      description: 'WebSocket-переносчик, свой домен',
      details: expect.stringContaining('Telegram Web'),
      notes: ['Введите свой домен и сгенерируйте ключ: рецепт их не задаёт'],
    })

    const en = recipeText(source, () => false, () => {
      throw new Error('English registry fallback should not call translation')
    })
    expect(en).toEqual({
      name: source.name,
      description: source.description,
      details: source.details,
      notes: source.notes,
    })
  })
})
