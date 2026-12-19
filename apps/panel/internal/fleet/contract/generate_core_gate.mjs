// Regenerate the Go save-time gate data from the panel's shared release manifest.
import { writeFileSync } from 'node:fs';
import { CORE_COMPONENTS, CORE_VERSIONS, coreEnvPair, ENGINE_BOOTSTRAP } from '../../../../../packages/shared/src/core-versions.ts';
const components = CORE_COMPONENTS.map(name => {
  const v = CORE_VERSIONS[name];
  return {name, engine:v.reportedBy.engine, field:v.reportedBy.field, pinned:v.pinned, pair:coreEnvPair(name), knownBad:v.knownBad, ceiling:v.ceiling, releases:v.releases.map(r=>({
    version:r.version, tag:r.tag, commit:r.commit, hashes:Object.fromEntries(Object.entries(r.assets ?? {}).map(([arch, asset])=>[arch,asset.sha256]))
  }))};
});
const output = process.env.CORE_GATE_OUTPUT ?? new URL('core_gate_manifest.json', import.meta.url);
writeFileSync(output, JSON.stringify({scripts:ENGINE_BOOTSTRAP,components},null,2)+'\n');
