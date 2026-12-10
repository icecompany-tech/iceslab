// Run from the checkout with the backend's tsx. Go serves the resulting assets.
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { APPS, PLATFORM_GLYPH, PLATFORM_ORDER, PLATFORM_LABEL } from '../../../../panel-backend/src/modules/subscription/subscription.page-apps.js';
import { APP_MARK, GLYPHS } from '../../../../panel-backend/src/modules/subscription/subscription.page-icons.js';
import { QR_SCRIPT } from '../../../../panel-backend/src/modules/subscription/subscription.page-qr.js';
import { pageScript } from '../../../../panel-backend/src/modules/subscription/subscription.page-script.js';
import { PAGE_CSS } from '../../../../panel-backend/src/modules/subscription/subscription.page-styles.js';
import { L } from '../../../../panel-backend/src/modules/subscription/subscription.page-text.js';
import { FORMAT_DOORS, PROTOCOL_NAMES, XRAY_SUBPROTOCOLS, doorOf } from '../../../../../packages/shared/src/index.js';

const backend = new URL('../../../../panel-backend/src/modules/subscription/', import.meta.url);
const assets = new URL('assets/', import.meta.url);
mkdirSync(assets, { recursive: true });
const write = (name: string, content: string) => writeFileSync(new URL(name, assets), content);
const source = (file: string) => readFileSync(new URL(file, backend), 'utf8');

write('page.css', PAGE_CSS);
write('qr.js', QR_SCRIPT);
const qrLicense = source('subscription.page-qrcodegen.ts')
  .split(/\r?\n/)
  .map((line) => line.replace(/^ \* ?/, ''))
  .slice(1)
  .join('\n')
  .split('\n/')[0];
write('QR-LICENSE.txt', qrLicense + '\n');
for (const lang of ['ru', 'en'] as const) {
  const { copied, hideAll, showAll } = L[lang];
  const script = pageScript({
    subUrl: '__SUBPAGE_URL__',
    noTransfer: ['androidtv', 'appletv', 'router'],
    copied, hideAll, showAll, protocolOrder: PROTOCOL_NAMES,
  });
  write(`client-${lang}.js`, script);
}
const labels = Object.fromEntries(Object.entries(L).map(([lang, t]) => [
  lang, { ...t, protocolsEmpty: t.protocolsEmpty('__PROTOCOLS__') },
]));
const fallbackFormats = Object.fromEntries(PROTOCOL_NAMES.map((protocol) => {
  const doors = protocol === 'xray' ? XRAY_SUBPROTOCOLS : [doorOf({ protocol })];
  return [protocol, Object.entries(FORMAT_DOORS).filter(([, byDoor]) => doors.some((door) => byDoor[door].carried)).map(([format]) => format)];
}));
write('registry.json', JSON.stringify({
  apps: APPS,
  platformGlyph: PLATFORM_GLYPH,
  platformOrder: PLATFORM_ORDER,
  platformLabel: PLATFORM_LABEL,
  appMark: APP_MARK,
  glyphs: GLYPHS,
  protocolNames: PROTOCOL_NAMES,
  fallbackFormats,
  labels,
}));
