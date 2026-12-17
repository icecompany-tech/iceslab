import clientCatalog from './subpage/page-catalog.json' with { type: 'json' };
import type { SubscriptionFormat } from './transport.js';

/**
 * The client catalog: every app a subscription is handed to, what it sends
 * when it asks for one, and what it should get.
 *
 * ONE LIST. The subscription page's app registry
 * (packages/shared/src/subpage/subscription.page-apps.ts) takes
 * names, platforms and download pages from here, and the User-Agent rules the
 * panel seeds (subscription_response_rules) are generated from CLIENT_RULES
 * below. Before this file the same client was spelt in three places: the page,
 * two seed migrations and nothing that tested either against the strings the
 * apps really send, which is how `clash-verge/...` and Loon as `Decar` ended up
 * on the plain list (docs/plan/delivery-by-client.md, section 5.2).
 *
 * User-Agent samples are the strings as each app builds them, read from its own
 * source (file:line in the comment, clones of 2026-09-23) or, for the closed
 * apps, from the best source there is, named as such. No sample is invented: a
 * client whose string could not be found has none, and says so.
 */

export const PLATFORM_IDS = [
  'ios',
  'android',
  'windows',
  'macos',
  'linux',
  'androidtv',
  'appletv',
  'router',
] as const;
export type PlatformId = (typeof PLATFORM_IDS)[number];

export interface ClientUaSample {
  /** The string with a version filled in, as the app would send it. */
  ua: string;
  /** Where it comes from: repo@commit file:line, a doc URL, or a third party. */
  source: string;
}

export interface ClientDef {
  /** The name people know it by; also what the page shows. */
  name: string;
  platforms: PlatformId[];
  /** The project's own page, one for every platform. Absent when there is no
   *  trustworthy address. */
  site?: string;
  /**
   * What this client should get when it asks without `?format=`. Absent for a
   * client that never fetches a subscription by link (it takes a file or a key),
   * and for a router recipe, which is a person pasting a link by hand.
   */
  format?: SubscriptionFormat;
  uaSamples: ClientUaSample[];
  /** Why there is no sample, when there is none but the client does fetch. */
  uaUnknown?: string;
  /** Request headers the client sends besides User-Agent, from its docs. */
  sendsHeaders?: string[];
  /**
   * What this client cannot take although its format carries it: a gap of the
   * CLIENT, not of the format (FORMAT_DOORS answers for the format).
   */
  limits?: string[];
}

type CatalogClients = { [K in keyof typeof clientCatalog.clients]: ClientDef };
/** Canonical runtime catalog. APPS and Go projections consume this source. */
export const CLIENTS = clientCatalog.clients as unknown as CatalogClients;

export type ClientId = keyof typeof CLIENTS;

/**
 * The User-Agent rules the panel seeds, in the order they are tried (priority
 * ASC, first match wins). One rule may serve several clients (every Clash-core
 * app shares one), so rules are their own list and each names the clients it is
 * for; the test beside the catalog checks that every sample lands on its
 * client's `format` through these rules, in this order.
 *
 * A pattern is a JavaScript regex; a leading `(?i)` is turned into the `i` flag
 * by the matcher (srr.service.ts).
 *
 * Changing a rule here is a migration: the rows are seeded into the database,
 * where an operator may edit them. See the latest seed migration's header for
 * how a seeded row is told apart from an edited one.
 */
export interface ClientRule {
  name: string;
  pattern: string;
  format: SubscriptionFormat;
  priority: number;
  clients: ClientId[];
}

export const CLIENT_RULES: ClientRule[] = [
  { name: 'Hiddify', pattern: 'Hiddify', format: 'singbox', priority: 10, clients: ['hiddify'] },
  // Before Clash: its UA says "Prefer ClashMeta Format", and gets exactly that.
  { name: 'NekoBox/NekoRay', pattern: 'NekoBox|NekoRay', format: 'mihomo', priority: 20, clients: ['nekobox'] },
  { name: 'sing-box', pattern: 'sing-box|SFI|SFA|SFM|SFT', format: 'singbox', priority: 30, clients: ['singbox'] },
  // Case-insensitive now: Clash Verge Rev sends `clash-verge/...` in lower case
  // and matched nothing under the old case-sensitive `Clash`.
  {
    name: 'Clash',
    pattern: '(?i)clash|mihomo',
    // A-236 step 4: by core. Every client this rule serves runs mihomo; the
    // legacy Clash core has no client in the catalog (?format=clash-legacy).
    format: 'mihomo',
    priority: 40,
    clients: ['clashVerge', 'flclash', 'clashMetaAndroid'],
  },
  // Its own rule: the old `stash` sat inside the Clash rule in lower case, and
  // the app sends `Stash`.
  { name: 'Stash', pattern: '(?i)stash', format: 'stash', priority: 45, clients: ['stash'] },
  { name: 'v2rayN', pattern: 'v2rayN|v2rayNG', format: 'xrayjson', priority: 50, clients: ['v2rayn', 'v2rayng'] },
  // No AmneziaWG client fetches by link (see CLIENTS.amneziavpn); the rule stays
  // because operators have had it since the first seed.
  { name: 'AmneziaWG-app', pattern: '(?i)amneziavpn|amneziawg|wireguard', format: 'wgconf', priority: 60, clients: [] },
  { name: 'Karing', pattern: '(?i)karing', format: 'singbox', priority: 100, clients: ['karing'] },
  { name: 'Throne', pattern: '(?i)throne', format: 'singbox', priority: 110, clients: ['throne'] },
  { name: 'FoXray', pattern: '(?i)foxray', format: 'xrayjson', priority: 120, clients: ['foxray'] },
  { name: 'Surfboard', pattern: '(?i)surfboard', format: 'surge', priority: 130, clients: ['surfboard'] },
  { name: 'Surge', pattern: '(?i)surge', format: 'surge', priority: 140, clients: ['surge'] },
  { name: 'Quantumult X', pattern: '(?i)quantumult', format: 'quantumultx', priority: 150, clients: ['quantumultx'] },
  // Loon also introduces itself as Decar.
  { name: 'Loon', pattern: '(?i)loon|decar', format: 'loon', priority: 160, clients: ['loon'] },
  { name: 'Outline', pattern: '(?i)outline', format: 'outline', priority: 170, clients: ['outline'] },
  { name: 'XKeen', pattern: '(?i)xkeen', format: 'xkeen', priority: 180, clients: ['xkeen'] },
  { name: 'Shadowrocket', pattern: '(?i)shadowrocket', format: 'plain', priority: 200, clients: ['shadowrocket'] },
  { name: 'Streisand', pattern: '(?i)streisand', format: 'plain', priority: 210, clients: ['streisand'] },
  { name: 'V2Box', pattern: '(?i)v2box', format: 'plain', priority: 220, clients: ['v2box'] },
  { name: 'Happ', pattern: '(?i)happ', format: 'plain', priority: 230, clients: ['happ'] },
  { name: 'Default', pattern: '.*', format: 'plain', priority: 900, clients: [] },
];
