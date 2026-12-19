/**
 * Что за приложения предлагает страница и чем каждое умеет открыть подписку.
 *
 * Отдельным файлом, потому что это справочник, а не рендер: платформы,
 * реестр клиентов с их протоколами и адресами, и сборка deeplink. Меняется
 * он от внешнего мира (приложение вышло, исчезло из магазина, сменило схему
 * импорта), а не от того, как страница выглядит, и держать его рядом с
 * версткой значило открывать две тысячи строк ради одной записи.
 *
 * Комментарии у записей это проверки по вендорским страницам с датами, они
 * дороже самих строк: не удаляйте их вместе с правкой.
 *
 * Имя, платформы и адрес приложения берутся из каталога клиентов
 * (packages/shared/src/clients.ts): там же образцы User-Agent и правила,
 * по которым панель выбирает формат, и одно название не живёт в двух местах.
 * Здесь только то, что нужно странице: протоколы, действие, место в ряду.
 * Комментарии про платформы у записей ниже это проверки, по которым
 * платформы в каталоге такие, какие есть.
 */
import { CLIENTS, type ClientDef, type ClientId, type PlatformId, type ProtocolName } from '../index.js';
import type { GlyphKey } from './subscription.page-icons.js';
import pageCatalog from './page-catalog.json' with { type: 'json' };

export type { PlatformId } from '../index.js';

/** The catalog's half of an app entry: who it is, where it runs, where to get it. */
function fromCatalog(id: ClientId): Pick<AppDef, 'id' | 'name' | 'platforms' | 'site'> {
  const c: ClientDef = CLIENTS[id];
  return { id, name: c.name, platforms: [...c.platforms], ...(c.site ? { site: c.site } : {}) };
}

/** Which glyph stands for a platform in the selector.
 *
 *  The names are uneven because their origins are: the five that came with the
 *  icon library kept its spelling, and the three the library had no glyph for
 *  (both televisions and the router) were drawn for the layout and carry the
 *  prototype's `pf-` ids. Linux is Ubuntu's mark, which is the one the set has
 *  and the one people recognise. */
export const PLATFORM_GLYPH = pageCatalog.platformGlyph as Record<PlatformId, GlyphKey>;

export const PLATFORM_ORDER = pageCatalog.platformOrder as PlatformId[];

// Display labels. Most are proper nouns (same in both languages); only Router
// differs, handled in L below via routerLabel.
export const PLATFORM_LABEL = pageCatalog.platformLabel as Record<PlatformId, string>;

// ───── Apps ─────
//
// Curated, protocol-accurate. An app shows on a platform tab only when that
// platform is in `platforms` AND it speaks at least one of the subscription's
// protocols. AmneziaWG obfuscation (Jc/S/H/I) needs an AWG-aware client, so the
// xray/ss subscription clients are NOT listed for amneziawg, and vice versa.

export type AppAction =
  | {
      kind: 'deeplink';
      scheme:
        | 'hiddify'
        | 'streisand'
        | 'v2rayng'
        | 'clash'
        | 'singbox'
        | 'shadowrocket'
        | 'happ'
        | 'v2raytun';
    }
  | { kind: 'awg-vpn' } // scan the AmneziaVPN vpn:// QR below
  | { kind: 'awg-conf' } // scan the AmneziaWG .conf QR below
  | { kind: 'download' } // grab the per-node .conf below
  | { kind: 'outline' } // the per-node ssconf:// key below
  | { kind: 'manual' }; // paste the subscription link

export interface AppDef {
  id: ClientId;
  name: string;
  platforms: PlatformId[];
  protocols: ProtocolName[];
  action: AppAction;
  recommended?: boolean;
  /**
   * This one is a routing console, not a paste-the-link client.
   *
   * The split is the reader's, not ours: one group is "installed it and it
   * works", the other asks them to understand rules, chains and a TUN mode
   * before anything connects. Handing a newcomer v2rayN next to Happ, in one
   * undifferentiated list, is how they conclude the service is broken.
   *
   * Absent means the plain kind. Flagged here from the field notes in
   * docs/plan/subscription-clients.md ("Класс второй, инструмент").
   */
  advanced?: boolean;
  /**
   * Куда идти за самим приложением.
   *
   * Официальный источник проекта, один на все платформы: магазинные
   * идентификаторы у половины этих клиентов меняются и угаданный id ведёт на
   * пустую страницу, а страница проекта сама раскладывает по магазинам. Нет
   * достоверного адреса, поле пустое, и шаг остаётся без кнопки: отправить
   * человека в никуда хуже, чем не отправить никуда.
   */
  site?: string;
}

type CatalogAppSelection = Pick<AppDef, 'id' | 'protocols' | 'action' | 'recommended' | 'advanced'>;
/** Canonical ordered page projection from the neutral catalog. */
export const APPS: AppDef[] = (pageCatalog.apps as unknown as CatalogAppSelection[]).map(({ id, ...selection }) => ({
  ...fromCatalog(id),
  ...selection,
}));

export const PAGE_APP_OPTIONS = APPS.map(({ id, name, platforms }) => ({ id, name, platforms }));

export function isPageAppId(value: unknown): value is ClientId {
  return PAGE_APP_OPTIONS.some((app) => app.id === value);
}
