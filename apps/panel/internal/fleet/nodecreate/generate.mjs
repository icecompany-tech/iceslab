// Run with node --experimental-strip-types generate.mjs after editing the shared manifest.
import { writeFileSync } from 'node:fs';
import {CORE_VERSIONS} from '../../../../../packages/shared/src/core-versions.ts';
const entries = Object.fromEntries(Object.entries(CORE_VERSIONS).map(([key,v]) => [key, {
 pinned:v.pinned, ceiling:v.ceiling?.max ?? null, knownBad:v.knownBad.map(({from,before})=>({from,before})),
 releases:v.releases.map(({version,tag,repo,assets,commit})=>({version,tag,repo,assets,commit}))
}]));
writeFileSync(new URL('builtins.json',import.meta.url),JSON.stringify(entries,null,2)+'\n');

