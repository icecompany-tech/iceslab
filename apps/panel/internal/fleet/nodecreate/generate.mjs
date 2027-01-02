// Run with node generate.mjs after editing the shared JSON catalogue.
import { readFileSync, writeFileSync } from 'node:fs';

const root = new URL('../../../../../', import.meta.url);
const source = JSON.parse(readFileSync(new URL('packages/shared/src/core-versions.catalog.json', root), 'utf8'));
const CORE_VERSIONS = source;
const entries = Object.fromEntries(Object.entries(CORE_VERSIONS).map(([key,v]) => [key, {
 pinned:v.pinned, ceiling:v.ceiling?.max ?? null, knownBad:v.knownBad.map(({from,before})=>({from,before})),
 releases:v.releases.map(({version,tag,repo,assets,commit})=>({version,tag,repo,assets,commit}))
}]));
const output = process.env.NODE_CORE_CATALOG_OUTPUT ?? new URL('builtins.json', import.meta.url);
writeFileSync(output, JSON.stringify(entries, null, 2) + '\n');
