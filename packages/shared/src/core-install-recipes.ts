import { CORE_VERSIONS, coreReleaseOf } from './core-versions.js';

export type CoreInstallRecipe =
  | { engine: 'naive'; caddy: string; xcaddy: string; forwardproxy: string }
  | { engine: 'amneziawg'; moduleTag: string; moduleCommit: string; toolsTag: string; toolsCommit: string }
  | { engine: 'tproxy-server'; commit: string };

export type CoreRecipeEngine = CoreInstallRecipe['engine'];
export type CoreRecipeSelections = { [E in CoreRecipeEngine]?: Extract<CoreInstallRecipe, { engine: E }> };

function awgPin(component: 'amneziawg-module' | 'amneziawg-tools') {
  const pin = CORE_VERSIONS[component].pinned;
  const release = pin && coreReleaseOf(component, pin);
  if (!release || !release.commit) throw new Error('Missing pinned source for ' + component);
  return { tag: release.tag, commit: release.commit };
}

const modulePin = awgPin('amneziawg-module');
const toolsPin = awgPin('amneziawg-tools');
export const CORE_RECIPE_DEFAULTS = {
  naive: { engine: 'naive', caddy: 'v2.11.7', xcaddy: 'v0.4.7', forwardproxy: 'v0.0.0-20261006113151-c096d6a00cb2' },
  amneziawg: { engine: 'amneziawg', moduleTag: modulePin.tag, moduleCommit: modulePin.commit, toolsTag: toolsPin.tag, toolsCommit: toolsPin.commit },
  'tproxy-server': { engine: 'tproxy-server', commit: 'acc252ece3a25c29e9b83f608499a5567a33ab2a' },
} as const satisfies Required<CoreRecipeSelections>;
