/** Fetch and validate the pinned recipe registry into the shared package. */
import { writeFileSync } from 'node:fs';
import { RECIPES_REGISTRY, recipesRegistryIndexUrl } from '../src/index.ts';
import { buildRecipeSnapshot, recipeSnapshotPath, serializeRecipeSnapshot } from './recipe-snapshot.ts';

const url = recipesRegistryIndexUrl(RECIPES_REGISTRY);
const response = await fetch(url, { headers: { 'User-Agent': 'iceslab-sync-recipes' } });
if (!response.ok) { console.error(`${url}: HTTP ${response.status}`); process.exit(1); }
const snapshot = buildRecipeSnapshot(new Uint8Array(await response.arrayBuffer()));
const output = recipeSnapshotPath();
writeFileSync(output, serializeRecipeSnapshot(snapshot));
console.log(`${output}: ${snapshot.recipes.length} recipe(s) from ${snapshot.repo}@${snapshot.commit}`);
