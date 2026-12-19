import { CORE_RECIPE_DEFAULTS, CORE_VERSIONS, type CoreInstallRecipe, type CoreRecipeSelections } from '@iceslab/shared';
import { z } from 'zod';
import { CatalogError } from './catalog-error.js';

const goVersion = z.string().max(64).regex(/^v[0-9]+\.[0-9]+\.[0-9]+$/);
const commit = z.string().regex(/^[a-f0-9]{40}$/);
const gitTag = z.string().max(64).regex(/^v(?:3\.1|1\.0)\.[0-9]+(?:-[0-9]+)?$/);
const naive = z.object({ engine: z.literal('naive'), caddy: goVersion, xcaddy: goVersion, forwardproxy: z.string().regex(/^v0\.0\.0-[0-9]{14}-[0-9a-f]{12}$/) }).strict();
const amneziawg = z.object({ engine: z.literal('amneziawg'), moduleTag: gitTag, moduleCommit: commit, toolsTag: gitTag, toolsCommit: commit }).strict()
  .refine((r) => {
    if (/^v3\.1\./.test(r.moduleTag) && /^v3\.1\./.test(r.toolsTag)) return true;
    return /^v1\.0\./.test(r.moduleTag) && /^v1\.0\./.test(r.toolsTag)
      && CORE_VERSIONS['amneziawg-module'].releases.some(x => x.tag === r.moduleTag && x.commit === r.moduleCommit)
      && CORE_VERSIONS['amneziawg-tools'].releases.some(x => x.tag === r.toolsTag && x.commit === r.toolsCommit);
  }, 'Incompatible AmneziaWG module and tools');
const web = z.object({ engine: z.literal('tproxy-server'), commit }).strict();
export const installRecipe = z.discriminatedUnion('engine', [naive, amneziawg, web]);
export const recipeEngine = z.enum(['naive', 'amneziawg', 'tproxy-server']);
export const recipeSelectionsInput = z.object({
  naive: naive.optional(), amneziawg: amneziawg.optional(), 'tproxy-server': web.optional(),
}).strict();
export const recipePatchInput = z.object({
  naive: naive.nullish(), amneziawg: amneziawg.nullish(), 'tproxy-server': web.nullish(),
}).strict();

type RecipeEngine = CoreInstallRecipe['engine'];
const sources = {
  naive: [
    { component: 'caddy', repository: 'caddyserver/caddy' },
    { component: 'xcaddy', repository: 'caddyserver/xcaddy' },
    { component: 'forwardproxy', repository: 'klzgrad/forwardproxy' },
  ],
  amneziawg: [
    { component: 'module', repository: 'amnezia-vpn/amneziawg-linux-kernel-module' },
    { component: 'tools', repository: 'amnezia-vpn/amneziawg-tools' },
  ],
  'tproxy-server': [
    { component: 'server', repository: 'telegramdesktop/tproxy-server' },
    { component: 'Caddy', repository: 'caddyserver/caddy', version: '2.11.4' },
    { component: 'MTProxy', repository: 'TelegramMessenger/MTProxy', version: 'f36d8af769ffaeac36978d38c2c0f6d1104c2137' },
  ],
};
export function recipeDetail(engine: RecipeEngine) {
  return { engine, default: CORE_RECIPE_DEFAULTS[engine], sources: sources[engine] };
}

const record = z.object({ revision: z.number().int().positive(), recipe: installRecipe.nullable() });
const records = z.partialRecord(recipeEngine, record);
export function recipeSelection(raw: unknown, engine: RecipeEngine) {
  const row = records.parse(raw ?? {})[engine];
  if (row?.recipe && row.recipe.engine !== engine) throw new CatalogError(409, 'RECIPE_INVALID');
  return row ?? { recipe: null, revision: 0 };
}
export function patchRecipes(raw: unknown, patch: z.infer<typeof recipePatchInput>) {
  const next = records.parse(raw ?? {});
  for (const engine of recipeEngine.options) {
    const recipe = patch[engine];
    if (recipe !== undefined) next[engine] = { recipe, revision: (next[engine]?.revision ?? 0) + 1 };
  }
  return next;
}
export function payloadRecipes(raw: unknown): CoreRecipeSelections {
  const stored = records.parse(raw ?? {});
  const out = Object.fromEntries(Object.entries(stored).flatMap(([engine, row]) => row?.recipe ? [[engine, row.recipe]] : []));
  return recipeSelectionsInput.parse(out);
}
