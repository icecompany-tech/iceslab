import type { FastifyInstance } from 'fastify';
import { z } from 'zod';
import { randomUUID } from 'node:crypto';
import { connect as tlsConnect } from 'node:tls';
import { request } from 'undici';
import { DEFAULT_FORMAT_NAMES, ROUTING_PRESET_IDS } from '@iceslab/shared';
import { requireAuth } from '../auth/auth.hook.js';
import { prisma } from '../../prisma.js';
import { redis } from '../../lib/infra/redis.js';
import { subscriptionSupportUrl } from '../../lib/util/header-url.js';
import { config, subscriptionOrigin } from '../../config.js';
import { buildSubscriptionPage } from '../subscription/subscription.page.js';
import { isPageAppId, PAGE_APP_OPTIONS } from '@iceslab/shared/subpage/subscription.page-apps';
import {
  getSubscriptionSettings,
  invalidateSubscriptionSettingsCache,
  normalizeSubscriptionPublicHost,
} from './settings.service.js';
import { readCapped, subscriptionProbeAnswered } from './settings.probe.js';
import { audit } from '../audit/audit.hook.js';

/** JSON with object keys sorted: jsonb hands an object back in its own key
 *  order, so a plain stringify would call an unchanged object changed. */
function stableJson(v: unknown): string {
  return JSON.stringify(v, (_k, x: unknown) =>
    x && typeof x === 'object' && !Array.isArray(x)
      ? Object.fromEntries(Object.entries(x as Record<string, unknown>).sort(([a], [b]) => a.localeCompare(b)))
      : x,
  );
}

/**
 * When the certificate on that address runs out, or null when there is none
 * to read (plain http, or a handshake that never completed).
 *
 * Read with a bare TLS handshake rather than from the HTTP response: undici
 * does not hand back the peer certificate, and the operator's question here
 * ("is this going to expire on me") is worth its own five seconds.
 */
async function peerCertificateExpiry(url: string): Promise<string | null> {
  const parsed = new URL(url);
  if (parsed.protocol !== 'https:') return null;
  return new Promise((resolve) => {
    const socket = tlsConnect(
      {
        host: parsed.hostname,
        port: Number(parsed.port || 443),
        servername: parsed.hostname,
        // A self-signed or mismatched certificate still has an expiry, and
        // saying when it runs out is more useful than refusing to look.
        rejectUnauthorized: false,
        timeout: 5000,
      },
      () => {
        const cert = socket.getPeerCertificate();
        socket.end();
        const to = cert && typeof cert.valid_to === 'string' ? new Date(cert.valid_to) : null;
        resolve(to && !Number.isNaN(to.getTime()) ? to.toISOString() : null);
      },
    );
    socket.on('error', () => resolve(null));
    socket.on('timeout', () => {
      socket.destroy();
      resolve(null);
    });
  });
}

/**
 * Panel-wide settings (brand name, future feature flags). Two surfaces:
 *
 *   GET /api/settings/public: no auth, returns public-flagged keys
 *                                only. LoginPage fetches this before the
 *                                user authenticates so the page can show
 *                                the right brand.
 *
 *   GET /api/settings: requireAuth, returns ALL keys
 *   PUT /api/settings: requireAuth, upsert keys
 *
 * Keys we use today:
 *   - `brandName` (string, public): title shown on LoginPage + sidebar
 *   - `subscriptionProfileTitle` (string): Profile-Title header on /sub
 *                                                   (NULL → fall back to brandName)
 *   - `subscriptionUpdateIntervalHours` (number): Profile-Update-Interval header,
 *                                                   default 24
 *   - `subscriptionSupportUrl` (string): Support-URL header + announce
 *                                                   {{SUPPORT_URL}} placeholder
 *   - `subscriptionAnnounceTemplate` (string): Announce header template,
 *                                                   placeholders: {{TRAFFIC_LEFT}},
 *                                                   {{DAYS_LEFT}}, {{SUPPORT_URL}}
 *   - `subscriptionRoutingPreset` (enum, R1a + H2) - routing rules emitted into
 *                                                   clash/singbox/xrayjson:
 *                                                   'proxy-all' (default) |
 *                                                   'ru-split' | 'cn-split'
 *   - `subscriptionTlsFragment` (boolean)         - when true, the Xray JSON
 *                                                   format splits the client's
 *                                                   outgoing ClientHello via a
 *                                                   freedom `fragment` outbound
 *                                                   so SNI-based DPI cannot
 *                                                   cleanly match the handshake.
 *                                                   Default false. Xray JSON only.
 *
 * Future keys land in the same table; flip `isPublic` per key.
 */

const PUBLIC_KEYS = new Set(['brandName']);

const UpsertInput = z.object({
  brandName: z.string().min(1).max(64).optional(),
  subscriptionProfileTitle: z.string().min(1).max(128).nullable().optional(),
  subscriptionUpdateIntervalHours: z.number().int().min(1).max(168).optional(),
  // A-168: stored in the form a header carries (punycode host, percent-
  // encoded path and query), so the value the operator sees back is the one
  // clients get. The 255 cap is checked on that form.
  subscriptionSupportUrl: z
    .string()
    .url()
    .transform((v, ctx) => {
      const safe = subscriptionSupportUrl(v);
      if (!safe) {
        ctx.addIssue({ code: 'custom', message: 'use a valid http://, https:// or tg:// URL' });
        return z.NEVER;
      }
      return safe;
    })
    .pipe(z.string().max(255))
    .nullable()
    .optional(),
  subscriptionAnnounceTemplate: z.string().max(512).nullable().optional(),
  subscriptionRoutingPreset: z.enum(ROUTING_PRESET_IDS).optional(),
  // Entry pool cap. 0 = hand out every node the subscriber is entitled to,
  // which is the default and what an operator expects after deploying a
  // profile to a node. See SubscriptionSettings.entryPoolSize.
  subscriptionEntryPoolSize: z.number().int().min(0).max(64).optional(),
  // TLS-fragment - split the client's outgoing ClientHello so SNI-based DPI
  // (RU TSPU / RKN) cannot cleanly match the handshake. Xray JSON format only.
  subscriptionTlsFragment: z.boolean().optional(),
  // R3-b - raw custom xray routing rules (array of rule objects), or null to
  // clear. Applied to xray/xkeen subscription output ahead of the preset.
  subscriptionCustomRoutingRules: z
    .array(z.record(z.string(), z.unknown()))
    .max(50)
    .nullable()
    .optional(),
  // R3 - operator-defined custom domain lists (direct/proxy/block), or null to
  // clear. Emitted into xray/xkeen + clash routing rules ahead of the preset.
  subscriptionCustomDomainLists: z
    .object({
      direct: z.array(z.string().min(1).max(253)).max(500).optional(),
      proxy: z.array(z.string().min(1).max(253)).max(500).optional(),
      block: z.array(z.string().min(1).max(253)).max(500).optional(),
    })
    .nullable()
    .optional(),
  // Subscription landing-page default language. The panel's LanguageSwitcher
  // mirrors its UI language here so the human /sub page defaults to the same
  // language the operator runs the panel in. The page also carries an in-page
  // RU/EN selector (?lang=) that overrides per visitor, so this is the default,
  // not a hard lock.
  defaultLocale: z.enum(['ru', 'en']).optional(),
  subscriptionPageLocale: z.enum(['ru', 'en']).nullable().optional(),
  subscriptionPageApps: z.array(z.custom<import('@iceslab/shared').ClientId>(isPageAppId))
    .max(PAGE_APP_OPTIONS.length).transform((ids) => [...new Set(ids)]).nullable().optional(),
  // What the bare link hands a client that asked for nothing: no ?format=, no
  // user-agent rule, no JSON in Accept. Was hard-coded to `plain`.
  // From the shared list: the frontend's selector reads the same one, so the
  // screen cannot offer a value this refuses. The refusal names the value,
  // because "Invalid enum" about a field the operator did not type by hand is
  // a message with nothing in it.
  subscriptionDefaultFormat: z
    .enum(DEFAULT_FORMAT_NAMES, {
      message: `not a format the bare link can default to. Available: ${DEFAULT_FORMAT_NAMES.join(', ')}`,
    })
    .optional(),
  // One line per server, or one line per server-and-protocol. See
  // SubscriptionSettings.linkShape for the collapsing rule.
  subscriptionLinkShape: z.enum(['per-node', 'per-exit']).optional(),
  // The operator's own wording for a subscription that is not in force. One
  // setting rather than six keys: they are written on one screen, saved by one
  // button and read together. An absent state, or an absent language inside
  // one, means the page's built-in text.
  subscriptionDeadTexts: z
    .object({
      expired: z.object({ ru: z.string().max(400), en: z.string().max(400) }).partial().optional(),
      limited: z.object({ ru: z.string().max(400), en: z.string().max(400) }).partial().optional(),
      disabled: z.object({ ru: z.string().max(400), en: z.string().max(400) }).partial().optional(),
    })
    .nullable()
    .optional(),
  // Host only, no scheme and no path: `nw.example.com`. A scheme is stripped
  // on read rather than rejected here, because an operator pasting a URL is
  // the expected mistake, not a malformed request.
  subscriptionPublicHost: z
    .string()
    .max(253)
    .refine(
      (value) => normalizeSubscriptionPublicHost(value) !== null,
      'Host only, with an optional port between 1 and 65535. No path or trailing slash.',
    )
    .nullable()
    .optional(),
});

/**
 * Read-only values the delivery screen has to show and must not offer to edit.
 *
 * The path prefix is not writable, and not for lack of trying: the
 * subscription route is REGISTERED with it at boot
 * (`app.get(\`${config.SUBSCRIPTION_PATH_PREFIX}/:token\`)`), so a value from
 * the database would not move the route. It would only make the panel
 * advertise an address nothing answers on.
 *
 * `…Source` rather than an `…Editable` boolean, because a boolean reads as
 * "sometimes you may". It is never editable here; what changes is where the
 * value came from, and that is what the screen should say.
 */

const PreviewChoice = z.object({
  state: z.enum(['active', 'expiring', 'expired', 'limited', 'disabled']).optional(),
  lang: z.enum(['ru', 'en']).optional(),
});
const PreviewDraft = UpsertInput.pick({
  subscriptionProfileTitle: true, subscriptionPageLocale: true,
  subscriptionPageApps: true, subscriptionDeadTexts: true,
}).strict();
const PreviewInput = PreviewChoice.extend({ draft: PreviewDraft.optional() });
const PREVIEW_SECONDS = 900;

async function previewTicket(input: z.infer<typeof PreviewInput>) {
  const token = randomUUID();
  const { state = 'active', lang, draft } = input;
  await redis.set(`sub:preview:${token}`, JSON.stringify({ state, lang, draft }), 'EX', PREVIEW_SECONDS);
  const url = `${config.PUBLIC_URL.replace(/\/$/, '')}/api/settings/subscription/preview/${token}`;
  return { url: lang ? `${url}?lang=${lang}` : url, expiresInSeconds: PREVIEW_SECONDS };
}

const READ_ONLY_KEYS = {
  subscriptionPageAppOptions: () => PAGE_APP_OPTIONS,
  subscriptionPathPrefix: async () => config.SUBSCRIPTION_PATH_PREFIX,
  subscriptionPathPrefixSource: async () => 'env' as const,
  /**
   * How many live subscriptions the current address is serving.
   *
   * On the screen before the host is changed, not after: every one of these
   * people is holding a link built on the old host, and no redirect we control
   * can save them, because the old name may stop resolving to us at all.
   * A number makes that concrete in a way "this will break existing links"
   * never does.
   */
  subscriptionActiveCount: async () =>
    prisma.user.count({ where: { deletedAt: null, subRevokedAt: null, status: 'active' } }),
} as const;

export async function settingsRoutes(app: FastifyInstance): Promise<void> {
  app.get('/api/settings/public', async (_req, reply) => {
    const rows = await prisma.appSetting.findMany({
      where: { isPublic: true },
    });
    const out: Record<string, unknown> = {};
    for (const r of rows) out[r.key] = r.value;
    return reply.send(out);
  });

  app.register(async (admin) => {
    admin.addHook('onRequest', requireAuth);

    admin.get('/api/settings', async (_req, reply) => {
      const rows = await prisma.appSetting.findMany();
      const out: Record<string, unknown> = {};
      /**
       * Every writable key is present, as null when nobody has set it.
       *
       * The read used to dump the rows that exist, so a key nobody had ever
       * saved was simply absent. The screen fell back to its defaults and
       * looked right, but "the operator never set this" and "the operator
       * cleared it" arrived as the same thing, and no screen can tell the
       * difference between a missing key and a missing answer.
       *
       * The list is taken from the schema that accepts writes rather than
       * written out again here: a second list would go stale the first time a
       * setting was added, and go stale invisibly, because a missing key looks
       * exactly like the state this is fixing.
       */
      for (const key of Object.keys(UpsertInput.shape)) out[key] = null;
      for (const r of rows) out[r.key] = r.value;
      // Values the screen must show and must not offer to edit. Emitted after
      // the rows so a stale hand-written row can never shadow the truth.
      for (const [key, read] of Object.entries(READ_ONLY_KEYS)) out[key] = await read();
      return reply.send(out);
    });

    admin.put('/api/settings', async (req, reply) => {
      const input = UpsertInput.parse(req.body);
      const entries = Object.entries(input).filter(([, v]) => v !== undefined);
      // The audit log keeps which settings changed, never their values (the
      // announce template, the support URL and the routing rules are the
      // operator's own text). The screen sends every key on each save, so a
      // key counts only when its value differs from the stored one; a save
      // that changes nothing leaves no row.
      const stored = new Map(
        (await prisma.appSetting.findMany({ where: { key: { in: entries.map(([k]) => k) } }, select: { key: true, value: true } })).map(
          (r) => [r.key, stableJson(r.value)],
        ),
      );
      const changed = entries.filter(([k, v]) => stored.get(k) !== stableJson(v)).map(([k]) => k);
      if (changed.length > 0) {
        audit(req, {
          action: 'settings.update',
          target: { kind: 'settings', id: null, label: 'panel settings' },
          detail: { changed },
        });
      }
      await prisma.$transaction(entries.map(([key, value]) => {
        // Prisma's `Json` column accepts any JSON-serialisable value at the
        // SQL layer, but the TS surface insists on `Prisma.InputJsonValue`.
        // Strings ARE valid JSON, so the cast is sound, TS just refuses
        // string→object without the explicit `unknown` step.
        const jsonValue = value as unknown as object;
        return prisma.appSetting.upsert({
          where: { key },
          create: { key, value: jsonValue, isPublic: PUBLIC_KEYS.has(key) },
          update: { value: jsonValue },
        });
      }));
      // B5 - bust the /sub settings cache so admin changes take effect now.
      invalidateSubscriptionSettingsCache();
      return reply.send({ ok: true, updated: entries.map(([k]) => k) });
    });

    /**
     * Does the subscription address answer?
     *
     * ⚠ It answers THE PANEL. The request leaves this container, so it can
     * take an internal route where the outside world is firewalled off, and
     * a green result here is not proof that a subscriber can reach it. The
     * screen says "the address answers the panel" for exactly that reason:
     * the alternative is an operator with a closed 443 spending a day on a
     * green tick.
     */
    admin.post('/api/settings/subscription/probe', async (_req, reply) => {
      const settings = await getSubscriptionSettings();
      const origin = settings.publicHost
        ? `https://${settings.publicHost}`
        : subscriptionOrigin();
      // A token that cannot belong to anybody: the probe wants the transport
      // and the certificate, not somebody's subscription. A 404 from the app
      // is a perfectly good answer, it means the address reached us.
      const url = `${origin}${config.SUBSCRIPTION_PATH_PREFIX}/probe-${randomUUID()}`;
      const started = Date.now();
      const checkedAt = new Date().toISOString();
      try {
        const res = await request(url, {
          method: 'GET',
          headers: { 'user-agent': 'iceslab-panel-probe/1' },
          // A probe that hangs is a probe that tells the operator nothing.
          headersTimeout: 5000,
          bodyTimeout: 5000,
        });
        const body = await readCapped(res.body, 4096);
        const contentType = String(res.headers['content-type'] ?? '');
        // Only the subscription route's own answer for a token nobody owns
        // (A-137, 22.10). It was anything under 500, and with a prefix the
        // frontend's nginx did not route, the SPA's index.html came back with
        // 200 and the probe was green while every subscriber got HTML.
        const ok = subscriptionProbeAnswered(res.statusCode, contentType, body);
        return reply.send({
          ok,
          ...(ok
            ? {}
            : {
                error:
                  `the address answered ${res.statusCode} (${contentType || 'no content type'}), ` +
                  'not the subscription route: the request did not reach the panel backend at this prefix',
              }),
          status: res.statusCode,
          ms: Date.now() - started,
          tlsExpiresAt: await peerCertificateExpiry(url),
          checkedAt,
          url,
        });
      } catch (err) {
        return reply.send({
          ok: false,
          status: 0,
          ms: Date.now() - started,
          tlsExpiresAt: null,
          checkedAt,
          url,
          error: err instanceof Error ? err.message : String(err),
        });
      }
    });

    /**
     * A URL the panel can drop into an iframe to show the real page.
     *
     * The token is random, lives fifteen minutes, and resolves to INVENTED
     * data. Never a live subscriber's: their link in an iframe means their
     * access in the browser history, in the referrer and in every proxy log
     * on the way. `?state=` picks which card to preview, which is the only
     * way to see the expired one without expiring somebody.
     */
    admin.get('/api/settings/subscription/preview-url', async (req, reply) => {
      return reply.header('Cache-Control', 'no-store').send(await previewTicket(PreviewChoice.parse(req.query)));
    });
    admin.post('/api/settings/subscription/preview-url', async (req, reply) => {
      return reply.header('Cache-Control', 'no-store').send(await previewTicket(PreviewInput.parse(req.body)));
    });
  });

  /**
   * The preview itself, public BY THE TOKEN and by nothing else.
   *
   * Outside the authenticated plugin on purpose: an iframe cannot attach the
   * panel's bearer token, so the URL has to carry its own proof. That proof is
   * a random uuid with a fifteen-minute life, and what it unlocks is a page
   * built from invented data, so leaking one costs nothing.
   */
  app.get('/api/settings/subscription/preview/:token', async (req, reply) => {
    const { token } = z.object({ token: z.string().uuid() }).parse(req.params);
    const q = z.object({ lang: z.enum(['ru', 'en']).optional() }).parse(req.query);
    reply.header('Cache-Control', 'no-store').header('Referrer-Policy', 'no-referrer');
    const raw = await redis.get(`sub:preview:${token}`);
    if (!raw) {
      return reply.code(404).send({ error: 'NOT_FOUND', message: 'Preview link expired' });
    }
    const { state, lang: tokenLang, draft } = PreviewInput.parse(JSON.parse(raw));
    const settings = await getSubscriptionSettings();
    const title = draft?.subscriptionProfileTitle === undefined ? settings.profileTitle : draft.subscriptionProfileTitle;
    const locale = draft?.subscriptionPageLocale === undefined ? settings.pageLocale : draft.subscriptionPageLocale;
    const apps = draft?.subscriptionPageApps === undefined ? settings.pageApps : draft.subscriptionPageApps;
    const deadTexts = draft?.subscriptionDeadTexts === undefined ? settings.deadTexts : draft.subscriptionDeadTexts;
    const daysUntilExpiry = state === 'expired' ? -5 : state === 'expiring' ? 3 : 82;
    const day = 86_400_000;
    const gib = 1024 ** 3;
    // Invented, and obviously so: the name says preview and the host is the
    // documentation domain. Nothing here reads the database.
    const html = buildSubscriptionPage({
      brandTitle: title ?? settings.brandName ?? 'Iceslab',
      // Same order the real page uses: the ?lang= in front of the visitor,
      // then what the token was minted with, then the panel default. The page
      // footer's RU/EN links are plain `?lang=` hrefs, so this is what makes
      // them work inside the preview as well.
      lang: q.lang ?? tokenLang ?? locale ?? settings.defaultLocale ?? 'ru',
      // The operator's OWN wording for the dead states, which is the single
      // thing this preview exists to show them and was not being passed at
      // all: they could switch the state, see our built-in sentence, and never
      // find out what their own looked like on the page.
      deadTexts,
      appIds: apps,
      subUrl: `${subscriptionOrigin()}${config.SUBSCRIPTION_PATH_PREFIX}/preview-token`,
      supportUrl: settings.supportUrl,
      user: {
        username: 'preview',
        status: state === 'expiring' ? 'active' : state ?? 'active',
        expireAt: new Date(Date.now() + daysUntilExpiry * day).toISOString(),
        trafficLimitBytes: 200 * gib,
        trafficUsedBytes: (state === 'limited' ? 200 : 118) * gib,
      },
      protocols: state === undefined || state === 'active' || state === 'expiring' ? ['xray', 'hysteria', 'shadowsocks'] : [],
    });
    return reply.type('text/html; charset=utf-8').send(html);
  });
}
