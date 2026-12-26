import { createHash } from 'node:crypto';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname, join } from 'node:path';
import { z } from 'zod';
import { RECIPE_ENGINES, RECIPE_SCHEMA_VERSION, RECIPE_XRAY_SUBPROTOCOLS, RECIPES_REGISTRY, type Recipe, type RecipeSnapshot } from '../src/index.ts';

const RATING = z.union([z.literal(1), z.literal(2), z.literal(3), z.literal(4), z.literal(5)]);
const RANDOMIZE = z.object({ field: z.string().min(1).max(48).regex(/^[a-zA-Z][a-zA-Z0-9]*$/), kind: z.enum(['token8', 'path', 'password16', 'awgHeader']) });
const APPLY_VALUE = z.union([z.string().max(512), z.number(), z.boolean()]);
const COMMON_KEYS = ['protocol', 'engine', 'name', 'description', 'enabled'];
const RECIPE = z.object({
  schemaVersion: z.number().int(), id: z.string().min(1).max(64).regex(/^[a-z0-9][a-z0-9-]*$/), engine: z.enum(RECIPE_ENGINES),
  protocol: z.string().min(1).max(32), subprotocol: z.enum(RECIPE_XRAY_SUBPROTOCOLS).optional(), emoji: z.string().min(1).max(8),
  name: z.string().min(1).max(80), description: z.string().min(1).max(200), details: z.string().min(1).max(2000),
  dpiResistance: RATING, speed: RATING,
  apply: z.record(z.string().min(1).max(48).regex(/^[a-zA-Z][a-zA-Z0-9]*$/), APPLY_VALUE).refine((v) => Object.keys(v).length <= 40, 'too many apply keys').refine((v) => !COMMON_KEYS.some((key) => key in v), 'apply may not set common profile fields'),
  randomize: z.array(RANDOMIZE).max(16).optional(), notes: z.array(z.string().max(400)).max(16).optional(), region: z.enum(['GLOBAL', 'RU', 'IR', 'CN', 'BY', 'OTHER']).optional(),
  author: z.string().max(80).optional(), verified: z.boolean().optional(), minPanelVersion: z.string().regex(/^\d+\.\d+\.\d+/, 'minPanelVersion must be semver').optional(),
}).superRefine((recipe, ctx) => {
  if (recipe.protocol === 'xray') {
    if (recipe.subprotocol === undefined) ctx.addIssue({ code: 'custom', path: ['subprotocol'], message: 'an xray recipe names its subprotocol' });
    else if (recipe.apply.xraySubprotocol !== undefined && recipe.apply.xraySubprotocol !== recipe.subprotocol) ctx.addIssue({ code: 'custom', path: ['apply', 'xraySubprotocol'], message: 'xraySubprotocol contradicts subprotocol' });
    if (recipe.subprotocol === 'vmess' && recipe.apply.xraySecurity === 'reality') ctx.addIssue({ code: 'custom', path: ['apply', 'xraySecurity'], message: 'vmess cannot set REALITY' });
  } else if (recipe.subprotocol !== undefined) ctx.addIssue({ code: 'custom', path: ['subprotocol'], message: 'only xray recipes take a subprotocol' });
});
const INDEX = z.union([z.object({ schemaVersion: z.number().int().optional(), recipes: z.array(z.unknown()) }), z.array(z.unknown())]);

export class RecipeSnapshotError extends Error { constructor(message: string) { super(message); this.name = 'RecipeSnapshotError'; } }
export function sha256Hex(bytes: Uint8Array | string): string { return createHash('sha256').update(bytes).digest('hex'); }
export function buildRecipeSnapshot(index: Uint8Array, pin = RECIPES_REGISTRY): RecipeSnapshot {
  const got = sha256Hex(index);
  if (got !== pin.indexSha256) throw new RecipeSnapshotError(`index.json sha256 ${got} does not match the pinned value`);
  let payload: unknown;
  try { payload = JSON.parse(new TextDecoder().decode(index)); } catch (error) { throw new RecipeSnapshotError(`index.json is not JSON: ${(error as Error).message}`); }
  const parsed = INDEX.safeParse(payload);
  if (!parsed.success) throw new RecipeSnapshotError('index.json is not a recipe registry');
  const raws = Array.isArray(parsed.data) ? parsed.data : parsed.data.recipes;
  const recipes: Recipe[] = []; const seen = new Set<string>();
  for (const [index, raw] of raws.entries()) {
    const result = RECIPE.safeParse(raw); const id = typeof (raw as { id?: unknown })?.id === 'string' ? (raw as { id: string }).id : `#${index}`;
    if (!result.success) throw new RecipeSnapshotError(`recipe ${id}: ${result.error.issues[0]?.message ?? 'invalid'}`);
    if (result.data.schemaVersion !== RECIPE_SCHEMA_VERSION) throw new RecipeSnapshotError(`recipe ${id}: unsupported schemaVersion`);
    if (seen.has(result.data.id)) throw new RecipeSnapshotError(`recipe ${id} is in the index twice`);
    seen.add(result.data.id); recipes.push(result.data as Recipe);
  }
  return { repo: pin.repo, commit: pin.commit, indexSha256: pin.indexSha256, recipes };
}
export function serializeRecipeSnapshot(snapshot: RecipeSnapshot): string { return `${JSON.stringify(snapshot, null, 2)}\n`; }
export function recipeSnapshotPath(): string { return join(dirname(dirname(fileURLToPath(import.meta.url))), 'src', 'recipes.snapshot.json'); }
export function readRecipeSnapshot(): RecipeSnapshot { return JSON.parse(readFileSync(recipeSnapshotPath(), 'utf8')) as RecipeSnapshot; }
