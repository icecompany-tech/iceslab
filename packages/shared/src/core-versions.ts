import type { EngineName } from './transport.js';
import coreCatalog from './core-versions.catalog.json' with { type: 'json' };

/**
 * Which version of every core a node is meant to run, in one place.
 *
 * Until this file the answer lived in six shell scripts and one Go test, each
 * holding its own copy (the xray pin twice), and the panel had no idea what any
 * of them said. So a node's reported version could be printed but never judged:
 * nothing could tell "the pin" from "drifted" from "a version we know breaks
 * cascades". This is the one list the installers, the panel and the node card
 * read from.
 *
 * What a mark means:
 *   pinned    the release a node gets when nobody says otherwise;
 *   ceiling   the highest version allowed, with why; nothing above it is
 *             offered or accepted as an intent;
 *   knownBad  version ranges measured or read to be wrong for this fleet, with
 *             why. Stronger than the ceiling: a known-bad version is bad even
 *             where no ceiling is set.
 *
 * Versions are written the way the binary REPORTS them (`xray version` says
 * 26.3.27, not v26.3.27), because that is what they are compared against; the
 * upstream tag to download sits beside it, and they are not always the same
 * string.
 */

/** Machine architectures a node can be, as the installers map `uname -m`. */
export const CORE_ARCHES = ['amd64', 'arm64', 'armv7'] as const;
export type CoreArch = (typeof CORE_ARCHES)[number];

/**
 * What gets installed on a node, one entry per thing with its own version.
 *
 * Not EngineName: AmneziaWG is one engine made of two separately versioned
 * pieces (the kernel module and the `awg` tools), and naive is an engine whose
 * binary is Caddy built with a plugin. `reportedBy` says which engine row and
 * which field carries each one's version.
 */
export const CORE_COMPONENTS = [
  'xray',
  'singbox',
  'hysteria',
  'amneziawg-module',
  'amneziawg-tools',
  'mtg',
  'mita',
  'caddy-naive',
] as const;
export type CoreComponent = (typeof CORE_COMPONENTS)[number];

/** One downloadable file of a release, with the sha256 upstream published. */
export interface CoreAsset {
  /** Direct GitHub Release asset URL. The node downloads the file and verifies sha256 before installing it. */
  url?: string;
  file: string;
  sha256: string;
}

/**
 * One release of a component, as much as an installer needs to fetch it and
 * refuse anything else. This is also what travels in the bootstrap payload.
 *
 * Exactly one of `assets` / `commit`: a release binary is checked by its
 * sha256, a component built from source by the commit its tag must resolve to
 * (a tag can be moved, a commit cannot).
 */
export interface CoreRelease {
  /** A catalogue install must resolve an artifact for the target architecture. */
  catalog?: boolean;
  /** As the binary reports it, e.g. "26.3.27", "1.0.20260618-2". */
  version: string;
  /** The upstream tag to fetch, e.g. "v26.3.27", "app/v2.12.3". */
  tag: string;
  /**
   * The GitHub repository the release is fetched from, "owner/name", when it
   * is not the component's upstream: a build of ours published in our own
   * repository (sing-box since A-212). Absent = the bootstrap's own upstream.
   */
  repo?: string;
  /** Per arch. An arch that is missing is one upstream does not ship. */
  assets?: Partial<Record<CoreArch, CoreAsset>>;
  commit?: string;
}

/** A release as the manifest keeps it: plus why it is here and when it was read. */
export interface CoreReleaseRecord extends CoreRelease {
  why: string;
  /** When the sha256 / commit above were read off upstream, YYYY-MM-DD. */
  checkedAt: string;
}

/** The highest version allowed, inclusive. */
export interface CoreCeiling {
  max: string;
  reason: string;
}

/**
 * A version range known to be wrong: `from` inclusive, `before` exclusive,
 * either end open. At least one end is set.
 */
export interface CoreKnownBad {
  from?: string;
  before?: string;
  reason: string;
}

export interface CoreVersionEntry {
  /** Which engine row on a node reports this component, and in which field. */
  reportedBy: { engine: EngineName; field: 'version' | 'toolsVersion' };
  /**
   * The version of the release a node gets by default, one of `releases`.
   * null = the repository pins nothing for this component yet, see
   * `unpinnedReason`.
   */
  pinned: string | null;
  unpinnedReason?: string;
  /** Every release an operator may choose for a node. The pin is one of them. */
  releases: CoreReleaseRecord[];
  ceiling?: CoreCeiling;
  knownBad: CoreKnownBad[];
}

export const CORE_VERSIONS: Record<CoreComponent, CoreVersionEntry> =
  coreCatalog as Record<CoreComponent, CoreVersionEntry>;

/**
 * The variable prefix each component's bootstrap script reads, as the scripts
 * already named them (an operator who exported MIERU_VERSION last month must
 * not find it silently ignored). One table for everyone who names those
 * variables: the generated pin blocks, the agent's `core-env`
 * (componentEnv in apps/node/internal/payload/coreenv.go, held equal by
 * core-pins.test.ts), the installer and the node card's update command.
 */
export const CORE_ENV_PREFIX: Record<CoreComponent, string> = {
  xray: 'XRAY',
  singbox: 'SINGBOX',
  hysteria: 'HYSTERIA',
  'amneziawg-module': 'AWG_MODULE',
  'amneziawg-tools': 'AWG_TOOLS',
  mtg: 'MTG',
  mita: 'MIERU',
  'caddy-naive': 'CADDY_NAIVE',
};

/**
 * The two variables a script takes a chosen release by, always as a pair: a
 * release binary by `<P>_VERSION` and `<P>_SHA256` (the file for the machine's
 * arch), a core built from a commit by `<P>_TAG` and `<P>_SHA` (the commit).
 * null for a component with nothing to choose (caddy-naive).
 */
export function coreEnvPair(component: CoreComponent): [string, string] | null {
  const entry = CORE_VERSIONS[component];
  const release = entry.releases[0];
  if (!release) return null;
  const p = CORE_ENV_PREFIX[component];
  return release.commit ? [`${p}_TAG`, `${p}_SHA`] : [`${p}_VERSION`, `${p}_SHA256`];
}

/**
 * What an operator chose for one node, per component. A missing key means "the
 * pin", so a node nobody touched follows the manifest when the pin moves.
 * Every value has to be one of that component's `releases`.
 */
export type NodeCoreVersions = Partial<Record<CoreComponent, string>>;

/**
 * What the bootstrap payload carries: the release of every component the node
 * should get, resolved from its intent. The installer takes these as its
 * defaults; an explicit env on the machine still wins. A component with no pin
 * and no choice is absent, and the installer keeps its own behaviour for it.
 */
export type BootstrapCoreVersions = Partial<Record<CoreComponent, CoreRelease>>;

const VERSION_SHAPE = /^v?(\d+(?:\.\d+)*)(?:-([0-9A-Za-z.]+))?$/;

/** A reported version cleaned to the manifest's form, or null when it is not one. */
export function normalizeCoreVersion(raw: string | null | undefined): string | null {
  const v = raw?.trim();
  if (!v) return null;
  const m = VERSION_SHAPE.exec(v);
  if (!m) return null;
  return m[2] ? `${m[1]}-${m[2]}` : m[1]!;
}

/**
 * Orders two versions: -1, 0, 1, or undefined when it cannot be said.
 *
 * Numbers first, segment by segment ("1.0" equals "1.0.0"). When the numbers
 * are equal and only the suffixes differ, the answer is undefined on purpose:
 * upstreams do not agree on what a suffix means (semver reads "-2" as BEFORE
 * the bare version, amneziawg-tools uses it for a re-release AFTER it), and a
 * wrong guess here would call a good version bad. Callers read undefined as
 * "cannot claim", never as either side.
 */
export function compareCoreVersions(a: string, b: string): -1 | 0 | 1 | undefined {
  const ma = VERSION_SHAPE.exec(a.trim());
  const mb = VERSION_SHAPE.exec(b.trim());
  if (!ma || !mb) return undefined;
  const na = ma[1]!.split('.').map(Number);
  const nb = mb[1]!.split('.').map(Number);
  for (let i = 0; i < Math.max(na.length, nb.length); i++) {
    const x = na[i] ?? 0;
    const y = nb[i] ?? 0;
    if (x !== y) return x < y ? -1 : 1;
  }
  return (ma[2] ?? '') === (mb[2] ?? '') ? 0 : undefined;
}

/** The manifest's record of one release, or undefined when it is not listed. */
export function coreReleaseOf(
  component: CoreComponent,
  version: string,
): CoreReleaseRecord | undefined {
  const v = normalizeCoreVersion(version);
  return CORE_VERSIONS[component].releases.find((r) => r.version === v);
}

/**
 * What is wrong with an intent, one line per component, or [] when nothing is.
 * A choice has to be a listed release: the manifest is where a version gets its
 * checksum, and a version without one is not installed.
 */
export function checkCoreVersionIntent(intent: NodeCoreVersions): string[] {
  const problems: string[] = [];
  for (const [key, version] of Object.entries(intent)) {
    if (!(CORE_COMPONENTS as readonly string[]).includes(key)) {
      problems.push(`${key}: not a core component`);
      continue;
    }
    const component = key as CoreComponent;
    if (version === undefined) continue;
    if (!coreReleaseOf(component, version)) {
      const listed = CORE_VERSIONS[component].releases.map((r) => r.version);
      problems.push(
        listed.length
          ? `${component}: ${version} is not a listed release (${listed.join(', ')})`
          : `${component}: nothing is listed to choose from`,
      );
    }
  }
  return problems;
}

/**
 * The release of every component for a node with this intent: its choice where
 * it made one, the pin elsewhere. Throws on an intent that fails
 * checkCoreVersionIntent, which the write path refuses first; a stored intent
 * that stopped being valid (its release was taken off the list) has to fail the
 * install loudly rather than quietly hand out the pin instead.
 */
export function resolveCoreVersions(intent: NodeCoreVersions = {}): BootstrapCoreVersions {
  const problems = checkCoreVersionIntent(intent);
  if (problems.length) throw new Error(`core version intent: ${problems.join('; ')}`);
  const out: BootstrapCoreVersions = {};
  for (const component of CORE_COMPONENTS) {
    const version = intent[component] ?? CORE_VERSIONS[component].pinned;
    if (version === null) continue;
    const r = coreReleaseOf(component, version)!;
    out[component] = {
      version: r.version,
      tag: r.tag,
      ...(r.repo ? { repo: r.repo } : {}),
      ...(r.assets ? { assets: r.assets } : {}),
      ...(r.commit ? { commit: r.commit } : {}),
    };
  }
  return out;
}

/**
 * How one reported version stands against the manifest and the node's intent.
 *
 *   unknown        nothing reported, or not something shaped like a version;
 *   known-bad      inside a knownBad range. Checked first: bad is bad even
 *                  when somebody intended it;
 *   above-ceiling  newer than the ceiling;
 *   unpinned       the repository pins nothing for this component and the
 *                  node chose nothing, so there is nothing to hold it to;
 *   intended       what the node is meant to run (`isPin`: and that is the pin);
 *   drift          something else, `intended` says what it should be.
 *
 * known-bad and above-ceiling are claimed only when the order is certain; a
 * version whose order cannot be decided falls through to drift or intended.
 */
export type CoreVersionVerdict =
  | { kind: 'unknown' }
  | { kind: 'known-bad'; reason: string }
  | { kind: 'above-ceiling'; ceiling: string; reason: string }
  | { kind: 'unpinned'; reason: string }
  | { kind: 'intended'; isPin: boolean }
  | { kind: 'drift'; intended: string };

export function judgeCoreVersion(
  component: CoreComponent,
  reported: string | null | undefined,
  intent: NodeCoreVersions = {},
): CoreVersionVerdict {
  const v = normalizeCoreVersion(reported);
  if (v === null) return { kind: 'unknown' };
  const entry = CORE_VERSIONS[component];

  for (const bad of entry.knownBad) {
    const fromOk = bad.from === undefined || isAtLeast(v, bad.from);
    const beforeOk = bad.before === undefined || compareCoreVersions(v, bad.before) === -1;
    if (fromOk && beforeOk) return { kind: 'known-bad', reason: bad.reason };
  }
  if (entry.ceiling && compareCoreVersions(v, entry.ceiling.max) === 1) {
    return { kind: 'above-ceiling', ceiling: entry.ceiling.max, reason: entry.ceiling.reason };
  }

  const intended = intent[component] ?? entry.pinned;
  if (intended === null) {
    return { kind: 'unpinned', reason: entry.unpinnedReason ?? '' };
  }
  // The agent reports a version number. The catalogue UUID identifies the chosen source.
  const intendedVersion = intended.replace(/^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}@/i, '');
  if (compareCoreVersions(v, intendedVersion) === 0) {
    return { kind: 'intended', isPin: intended === entry.pinned };
  }
  return { kind: 'drift', intended };
}

/** Where the installer keeps the node repository (`ICESLAB_NODE_DIR`). */
export const CORE_NODE_DIR = '/opt/iceslab-node';

/** The bootstrap that puts an engine on a machine, under apps/node/scripts. */
export const ENGINE_BOOTSTRAP: Record<EngineName, string> = {
  xray: 'bootstrap-xray.sh',
  singbox: 'bootstrap-singbox.sh',
  hysteria: 'bootstrap-hysteria.sh',
  amneziawg: 'bootstrap-amneziawg.sh',
  mtproto: 'bootstrap-mtg.sh',
  mieru: 'bootstrap-mieru.sh',
  naive: 'bootstrap-naive.sh',
};

/** The components an engine reports (AmneziaWG: module and tools). */
export function componentsOfEngine(engine: string): CoreComponent[] {
  return CORE_COMPONENTS.filter((c) => CORE_VERSIONS[c].reportedBy.engine === engine);
}

/**
 * The ssh line that installs an engine on a node, at the version the node is
 * meant to run (its intent, else the pin).
 *
 *   pinned  every component of the engine goes with its pair of variables, so
 *           the node's checkout of the scripts, which can be older than the
 *           panel's manifest, cannot install something else;
 *   why     set when the pair could not be written for at least one component:
 *             no-arch   the node never reported its arch, and every file and
 *                       sha256 is per arch;
 *             no-asset  upstream ships nothing for this arch;
 *             unpinned  nothing to pin (caddy-naive is built from a branch).
 *           The command then runs the script on its own defaults.
 *
 * `sudo env X=…`, not `X=… sudo`: sudo resets the environment. `bash`: the
 * scripts carry no executable bit. `--restart-agent`: the bootstrap writes its
 * core into the agent's env and restarts the agent itself, which is what makes
 * the agent see the new core (a `&& systemctl restart` after it would be a
 * second restart).
 */
export function coreInstallCommand(
  engine: EngineName,
  intent: NodeCoreVersions = {},
  arch?: CoreArch,
): { command: string; pinned: boolean; why?: 'no-arch' | 'no-asset' | 'unpinned' } {
  const vars: string[] = [];
  let why: 'no-arch' | 'no-asset' | 'unpinned' | undefined;
  for (const component of componentsOfEngine(engine)) {
    const version = intent[component] ?? CORE_VERSIONS[component].pinned;
    const release = version === null ? undefined : coreReleaseOf(component, version);
    const pair = coreEnvPair(component);
    if (!release || !pair) {
      why ??= 'unpinned';
      continue;
    }
    if (release.commit) {
      vars.push(`${pair[0]}=${release.tag}`, `${pair[1]}=${release.commit}`);
      continue;
    }
    if (!arch) {
      why ??= 'no-arch';
      continue;
    }
    const asset = release.assets?.[arch];
    if (!asset) {
      why ??= 'no-asset';
      continue;
    }
    vars.push(`${pair[0]}=${release.version}`, `${pair[1]}=${asset.sha256}`);
  }
  const script = `bash ${CORE_NODE_DIR}/apps/node/scripts/${ENGINE_BOOTSTRAP[engine]}`;
  return {
    command: `${vars.length ? `sudo env ${vars.join(' ')} ` : 'sudo '}${script} --restart-agent`,
    pinned: why === undefined,
    ...(why ? { why } : {}),
  };
}

/**
 * The ssh line that takes an engine off a node (core-lifecycle.md section 8):
 * the same bootstrap as the install, with --remove.
 *
 * No version pair: nothing is downloaded. And the command checks nothing the
 * panel knows. Whether hosts or a cascade still need the core is said on the
 * screen, before the command is shown, because the panel cannot know what the
 * operator changes in the minute before running it; the script refuses on the
 * one fact it can see itself, the core still running with the agent's config.
 * `--restart-agent`: the agent then reports the engine as not installed.
 */
export function coreRemoveCommand(engine: EngineName): { command: string } {
  return {
    command: `sudo bash ${CORE_NODE_DIR}/apps/node/scripts/${ENGINE_BOOTSTRAP[engine]} --remove --restart-agent`,
  };
}

function isAtLeast(v: string, bound: string): boolean {
  const c = compareCoreVersions(v, bound);
  return c === 0 || c === 1;
}
