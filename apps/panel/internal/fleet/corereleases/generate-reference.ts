// Generated resources are the operator's static descriptions, compatibility table
// and build recipes from the shared source. No runtime TypeScript is required.
import {writeFileSync} from 'node:fs';
import {isAbsolute,join} from 'node:path';
import {pathToFileURL} from 'node:url';
import {CORE_VERSIONS} from '../../../../../packages/shared/src/core-versions.ts';

const archiveRoot=process.env.ICESLAB_ARCHIVE_ROOT;
if(!archiveRoot||!isAbsolute(archiveRoot))throw new Error('ICESLAB_ARCHIVE_ROOT must be an absolute extracted archived-build path');
const {coreInventory}=await import(pathToFileURL(join(archiveRoot,'apps/panel-backend/src/modules/core-releases/inventory.js')).href);
const {recipeDetail}=await import(pathToFileURL(join(archiveRoot,'apps/panel-backend/src/modules/core-releases/install-recipes.js')).href);
const recipes=Object.fromEntries((['naive','amneziawg','tproxy-server'] as const).map(e=>[e,recipeDetail(e)]));
const manifest=Object.fromEntries(Object.entries(CORE_VERSIONS).filter(([id])=>['hysteria','xray','singbox','mita','mtg'].includes(id)).map(([id,v])=>[id,{pinned:v.pinned,knownBad:v.knownBad.map(({from,before})=>({from,before})),ceiling:v.ceiling?.max,releases:v.releases.map(({version,tag,repo,assets})=>({version,tag,repo,assets}))}]));
writeFileSync(new URL('./resources.json',import.meta.url),JSON.stringify({inventory:{ru:coreInventory('ru',null),en:coreInventory('en',null)},recipes,manifest},null,2)+'\n');
