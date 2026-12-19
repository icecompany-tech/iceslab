import {
  CORE_COMPONENTS,
  checkCoreVersionIntent,
  type CoreArch,
  type CoreComponent,
  type NodeCoreVersions,
} from '@iceslab/shared';
import type { Prisma } from '../../generated/prisma/client.js';
import { prisma } from '../../prisma.js';
import { adapterSchema, managedComponent } from '../core-releases/managed-adapters.js';
import { allowed, CatalogError, hysteriaAssets, catalogComponents, managedSelection, published } from '../core-releases/catalog.js';

/**
 * Node.coreVersions: which core versions the operator wants on one node.
 *
 * An intent, not a report (that is `cores`). Stored as { component: version };
 * a missing key follows the configured catalogue default or the built-in pin.
 * Managed pins can identify a custom catalogue as UUID@version. An assignment requires
 * an asset URL and digest for the node architecture. Mieru uses the server component mita.
 */

/**
 * What a PUT may send, per component: a version sets it, null puts it back on
 * the pin, and a component the body leaves out is not touched. Three values,
 * because the read side has three (chosen, pin, and "this edit is not about
 * it"); a PUT that could only send the whole map would reset every choice the
 * screen does not show.
 */
export type CoreVersionsPatch = Partial<Record<CoreComponent, string | null>>;

export class CoreVersionIntentError extends Error {
  readonly code = 'CORE_VERSION_NOT_LISTED';

  constructor(public problems: string[]) {
    super(`Core versions refused: ${problems.join('; ')}`);
    this.name = 'CoreVersionIntentError';
  }
}

/**
 * The stored intent as the code reads it. The column is an object by
 * constraint; anything else in it (a hand edit) reads as "the pins" rather than
 * crashing a node page.
 */
export function readCoreVersions(raw: unknown): NodeCoreVersions {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return {};
  const out: NodeCoreVersions = {};
  for (const [key, value] of Object.entries(raw as Record<string, unknown>)) {
    if ((CORE_COMPONENTS as readonly string[]).includes(key) && typeof value === 'string') {
      out[key as CoreComponent] = value;
    }
  }
  return out;
}

/**
 * The intent after a patch: set what it sets, drop what it nulls, keep the
 * rest. Throws CoreVersionIntentError when the RESULT names anything the
 * manifest does not list, including a stored choice whose release has since
 * been taken off the list: the operator sees it named and can put that
 * component back on the pin.
 */
export function applyCoreVersionsPatch(
  stored: NodeCoreVersions,
  patch: CoreVersionsPatch | null,
  catalogSelections: NodeCoreVersions = {},
): NodeCoreVersions {
  const next: NodeCoreVersions = patch === null ? {} : { ...stored };
  if (patch) {
    for (const [key, value] of Object.entries(patch)) {
      const component = key as CoreComponent;
      if (value === undefined) continue;
      if (value === null) delete next[component];
      else next[component] = value;
    }
  }
  const validated = { ...next };
  for (const component of catalogComponents) {
    if (catalogSelections[component] === validated[component]) delete validated[component];
  }
  const problems = checkCoreVersionIntent(validated);
  if (problems.length) throw new CoreVersionIntentError(problems);
  return next;
}


export async function applyCatalogPatch(
  stored: NodeCoreVersions, patch: CoreVersionsPatch | null, arch?: CoreArch, db: Prisma.TransactionClient = prisma,
) {
  const label = patch && ('hysteria' in patch ? patch.hysteria : stored.hysteria);
  const valid: NodeCoreVersions = {};
  if (label && checkCoreVersionIntent({ hysteria: label }).length) {
    const release = await published(label, db);
    const assets = release && hysteriaAssets(release);
    if (release && allowed(release.version) && (label === stored.hysteria || (release.issue !== 'UPSTREAM_CHANGED' && assets?.length && assets.every(a => a.verified) && (!arch || assets.some(a => a.arch === arch))))) {
      valid.hysteria = label;
    }
  }
  for (const adapter of adapterSchema.options) {
    const component = managedComponent(adapter);
    const pin = patch && (component in patch ? patch[component] : stored[component]);
    if (arch && stored[component] && (patch === null || patch[component] === null)) {
      const { managedChoices } = await import('../core-releases/xray-catalog.js');
      if (!(await managedChoices(adapter, arch, db, adapter)).recommended) {
        throw new CoreVersionIntentError([component + ': the catalogue default has no verified release for ' + arch]);
      }
    }
    if (!pin) continue;
    const { managedCatalog } = await import('../core-releases/xray-catalog.js');
    try {
      const { catalogId, version } = managedSelection(adapter, pin);
      const { releases } = await managedCatalog(catalogId, db, adapter);
      const release = releases.find(r => r.version === version && r.compatible);
      // Existing pins survive hiding. New assignments require a visible, verified file.
      const usable = release && (stored[component] === pin
        ? release.assets.some(a => a.verified)
        : arch ? release.visibleArches.includes(arch) : release.visibleArches.length > 0);
      if (!usable) {
        const problems = checkCoreVersionIntent({ [component]: pin });
        throw new CoreVersionIntentError(!release && problems.length ? problems : [component + ': release unavailable for this node']);
      }
      valid[component] = pin;
    } catch (err) {
      if (err instanceof CatalogError && (err.status === 400 || err.status === 404)) {
        throw new CoreVersionIntentError([component + ': unknown catalogue']);
      }
      throw err;
    }
  }
  return applyCoreVersionsPatch(stored, patch, valid);
}
