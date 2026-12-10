// The name comparator and the tag lower-casing of the render, as TS has them, on
// the names they can meet. `localeCompare` with no locale takes the process's, so
// the vector is written for one named locale and the others are compared with it.
// node comparator-vector.mjs [out.json]   (no key, no secret, no database)
import { writeFileSync } from 'node:fs';

const sets = ['c2-a', 'c2a', 'c2-1', 'c21', 'sites', 'geosite', 'geoip', 'a-b', 'a', 'ab', 'a1', '1a', 'z', 'set-1', 'set-10', 'set-2'];
const tags = [
  'ads', 'ads-x', 'ads_x', 'adsx', 'ads1', '9ads', 'ads@attr', 'ads@cn', '!ads', 'ads.x', 'ads+x', 'category-ru', 'category_ru', 'categoryru',
  'category-ads-all', 'geolocation-!cn', 'tld-!cn', 'google@cn', 'private',
  'реклама', 'ёлка', 'елка', 'яблоко', 'аб', 'аб-в', 'аб_в', 'ру1', 'cn', 'ru', 'ß', 'straße', 'strasse', 'é', 'e', 'f', '日本', '한국', '🙂', 'a🙂', 'i̇',
];
const lower = (s) => s.toLowerCase();

const ruleSetTags = [...new Set(sets.flatMap((s) => tags.map((t) => `geo-${s}-${lower(t)}`)))];
const fileNames = [
  'geosite.dat',
  'geoip.dat',
  ...sets.map((s) => `iceslab-${s}.dat`),
  ...sets.flatMap((s) => tags.map((t) => `iceslab-${s}.${lower(t)}.json`)),
];

const by = (loc) => (a, b) => a.localeCompare(b, loc);
const bytes = (a, b) => (Buffer.compare(Buffer.from(a), Buffer.from(b)));
const sameOrder = (a, b) => a.length === b.length && a.every((x, i) => x === b[i]);

const LOCALES = ['en-US', 'ru-RU', 'de-DE', 'und'];
const defaultLocale = new Intl.Collator().resolvedOptions().locale;
console.log(`node ${process.version}, icu ${process.versions.icu}, cldr ${process.versions.cldr}, process locale ${defaultLocale}, LANG=${process.env.LANG ?? ''}`);

function report(name, list) {
  const sorted = Object.fromEntries(LOCALES.map((l) => [l, [...list].sort(by(l))]));
  const byteSorted = [...list].sort(bytes);
  const processSorted = [...list].sort((a, b) => a.localeCompare(b));
  console.log(`${name}: ${list.length} names`);
  for (const l of LOCALES) {
    console.log(`  ${l} equal to en-US: ${sameOrder(sorted[l], sorted['en-US'])}; equal to bytes: ${sameOrder(sorted[l], byteSorted)}`);
  }
  console.log(`  process locale equal to en-US: ${sameOrder(processSorted, sorted['en-US'])}`);
  return { enUS: sorted['en-US'], bytes: byteSorted };
}

const rs = report('rule_set tags', ruleSetTags);
const files = report('geo.files names', fileNames);

// Pairs, the shortest proof of where a byte comparator goes wrong.
const pairs = [
  ['ads-x', 'ads_x'], ['ads_x', 'ads1'], ['ads1', 'adsx'], ['ads_x', 'adsx'], ['ads', 'ads-x'], ['ads', 'ads.x'], ['ads-x', 'ads.x'], ['ads@cn', 'ads1'], ['ads+x', 'ads-x'],
  ['a', 'A'], ['ab', 'aB'], ['ёлка', 'елка'], ['елка', 'яблоко'], ['ёлка', 'яблоко'], ['z', 'а'], ['é', 'e'], ['é', 'f'], ['ß', 'ss'], ['straße', 'strasse'], ['set-10', 'set-2'], ['日本', '한국'], ['🙂', 'a'],
].map(([a, b]) => ({ a, b, enUS: Math.sign(a.localeCompare(b, 'en-US')), bytes: Math.sign(bytes(a, b)) }));
const flipped = pairs.filter((p) => p.enUS !== p.bytes);
console.log(`pairs: ${pairs.length}, byte order disagrees on ${flipped.length}: ${flipped.map((p) => `${p.a}|${p.b}`).join(' ')}`);
console.log(`first difference in rule_set: ${rs.enUS.find((x, i) => x !== rs.bytes[i])}`);

// toLowerCase: Unicode, with special cases Go's strings.ToLower does not have.
const cases = ['ADS', 'РЕКЛАМА', 'Ёлка', 'İstanbul', 'I', 'ΑΣ', 'ΑΣ Β', 'Σ', 'ǅ', 'ẞ', 'K', 'Å', 'Ⅷ', 'Ⓐ', '𝐀'];
const lowers = cases.map((s) => ({ in: s, out: lower(s), codepoints: [...lower(s)].map((c) => c.codePointAt(0).toString(16)).join(' ') }));
for (const c of lowers) console.log(`  lower ${c.in} -> ${c.out} [${c.codepoints}]`);

const out = process.argv[2];
if (out) {
  writeFileSync(out, JSON.stringify({ node: process.version, icu: process.versions.icu, locale: 'en-US', ruleSetTags: rs.enUS, fileNames: files.enUS, pairs, lowers }, null, 1));
  console.log(`written ${out}`);
}
