/**
 * Тексты страницы подписки, оба языка.
 *
 * Отдельным файлом, потому что меняются они чаще всего остального, а
 * правка одной фразы открывала файл на две с половиной тысячи строк и
 * показывалась в diff вперемешку с вёрсткой. Здесь же видно, что вторая
 * колонка не отстала от первой: пропущенный ключ подсвечивает компилятор,
 * а не читатель страницы.
 */

export interface StepText {
  title: string;
  text: string;
}

export interface Labels {
  stoppedCard: {
    language: string;
    missingTitle: string;
    missingBody: string;
    missingHelp: string;
    states: Record<'expired' | 'limited' | 'disabled' | 'revoked', { badge: string; title: string; body: string }>;
    expiredDate: string;
    contact: string;
    link: string;
    copy: string;
    volume: (used: string, limit: string) => string;
  };
  status: string;
  traffic: string;
  expires: string;
  username: string;
  /** Header actions. The short forms are what fits a phone: the buttons are
   *  half a screen wide there, and a clipped label is worse than a shorter one. */
  transfer: string;
  transferShort: string;
  copyLink: string;
  copyLinkShort: string;
  /** The line under the name. `{n}` is the already-pluralised day count. */
  noteActive: string;
  noteNoExpiry: string;
  noteExpiring: string;
  noteTrafficLow: string;
  /** The line for a subscription that is not in force, keyed by status. */
  noteStopped: Record<string, string>;
  /** day / days, in the three Russian forms and the two English ones. */
  days: readonly [string, string, string];
  telegram: string;
  telegramNote: string;
  pickPlatformBtn: string;
  /** Second level. `{p}` is the platform's own name. */
  allApps: string;
  allAppsNote: string;
  wholeList: string;
  showAll: string;
  hideAll: string;
  groupPlain: string;
  groupAdvanced: string;
  /** Steps. The shape is in code (icon, tint, order); only the words are here. */
  stepsGeneric: readonly StepText[];
  stepsTv: readonly StepText[];
  stepsRouter: readonly StepText[];
  enterOnTv: string;
  /** The downloads card. `formats` is keyed by the `?format=` value. */
  dlTitle: string;
  dlNote: string;
  dlWarn: string;
  dlGroupClients: string;
  dlGroupRouter: string;
  dlGroupOther: string;
  dlGet: string;
  /** Кнопка строки MTProto: ссылка открывается в самом мессенджере. */
  tgOpen: string;
  /** Поля HTTP-прокси, которые человек вводит в Telegram Desktop руками, и
   *  кнопка копирования пароля (UUID руками не набирают). */
  tgHttpFields: { server: string; port: string; login: string; password: string; copyPassword: string };
  /** Кнопки строки Outline: ключ ssconf:// копируется и открывается в приложении. */
  outlineOpen: string;
  dlCopyKey: string;
  dlCopy: string;
  dlDead: string;
  /** Подписи кнопок, что ведут за выбранным приложением и в него. */
  stepGet: string;
  stepAdd: string;
  /** Подсказка про точку, показывается только в раскрытом блоке конфигов. */
  dlHint: string;
  /** Когда подписке не выдано ни одного сервера. */
  noServersTitle: string;
  noServers: string;
  /** Короткое имя строки: чем формат ЯВЛЯЕТСЯ для читателя. */
  formatNames: Record<string, string>;
  formats: Record<string, string>;
  /** Transfer window. */
  transferTitle: string;
  transferNote: string;
  transferWarn: string;
  close: string;
  noExpiry: string;
  unlimited: string;
  lowTraffic: string;
  daysLeft: string;
  chooseApp: string;
  telegramShort: string;
  expiring: string;
  protocols: string;
  /** The switcher's chip that takes the narrowing away. */
  protocolsAll: string;
  /** Under the switcher: what picking a chip does to the link. */
  protocolsHint: string;
  /** When the protocols picked leave this subscription with nothing. */
  protocolsEmptyTitle: string;
  protocolsEmpty: (list: string) => string;
  subLink: string;
  /**
   * Said on the refusal page, under the link.
   *
   * That page has one thing a person can still act on, and it raises one
   * question every time: will I be given a new link. Answering it where the
   * link is shown is cheaper than answering it in support, and it stops people
   * throwing away a link that is about to work again.
   */
  deadLinkNote: string;
  copy: string;
  copied: string;
  copyKey: string;
  /** Stands in the place of a code that the browser has not drawn: with
   *  JavaScript off the reader gets the link itself and this one line, so the
   *  empty square does not read as a broken page. */
  qrNeedsJs: string;
  /** Under the AmneziaVPN code of a 3.1 tunnel (t07-6c): the app version
   *  that takes it. An older app imports the key and never connects. */
  awg3Client: string;
  setup: string;
  scanTitle: string;
  /** Said BEFORE the code, not after: a person with three servers must learn
   *  it before they scan the first one they see. */
  oneTunnel: string;
  oneTunnelMany: string;
  support: string;
  routerLabel: string;
  statusValues: Record<string, string>;
}

import staticLabels from './subpage-labels.json' with { type: 'json' };

type StaticLabels = Omit<Labels, 'protocolsEmpty'> & {
  stoppedCard: Omit<Labels['stoppedCard'], 'volume'> & { volumeTemplate: string };
  protocolsEmptyTemplate: string;
};

const sourceLabels = staticLabels as unknown as Record<'ru' | 'en', StaticLabels>;

function replaceOnce(template: string, marker: string, value: string): string {
  return template.replace(marker, value);
}

export const L = Object.fromEntries(
  (Object.entries(sourceLabels) as ['ru' | 'en', StaticLabels][]).map(([lang, source]) => {
    const result: Record<string, unknown> = {};
    for (const [key, value] of Object.entries(source)) {
      if (key === 'stoppedCard') {
        const card = value as StaticLabels['stoppedCard'];
        const { volumeTemplate, ...withoutTemplate } = card;
        result.stoppedCard = {
          ...withoutTemplate,
          volume: (used: string, limit: string) => replaceOnce(replaceOnce(volumeTemplate, '__USED__', used), '__LIMIT__', limit),
        };
      } else if (key === 'protocolsEmptyTemplate') {
        result.protocolsEmpty = (list: string) => replaceOnce(value as string, '__PROTOCOLS__', list);
      } else {
        result[key] = value;
      }
    }
    return [lang, result];
  }),
) as unknown as Record<'ru' | 'en', Labels>;
