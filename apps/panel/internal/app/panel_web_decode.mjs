import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { pathToFileURL } from 'node:url';

const web = pathToFileURL(resolve('../panel-web/src')).href;
const { parseUser, parseUsersPage, parseDelivery, parseEndpoints, parseDevices } = await import(web + '/contours/users/lib/users.ts');
const { parseAdmin } = await import(web + '/lib/auth/session.ts');
const { parseOverview } = await import(web + '/lib/domain/overview.ts');
const { readTrafficSeries } = await import(web + '/contours/overview/hooks/useTrafficSeries.ts');
const { obj, optional, str } = await import(web + '/lib/net/parse.ts');
const decoders = {
  user: parseUser,
  users: parseUsersPage,
  delivery: parseDelivery,
  endpoints: parseEndpoints,
  devices: parseDevices,
  login: parseAdmin,
  session: parseAdmin,
  brand: obj({ brandName: optional(str) }),
  overview: value => {
    if (parseOverview(value).traffic === null) throw new Error('overview traffic missing or invalid');
  },
  'traffic-1h': value => readTrafficSeries(value, '1h'),
  'traffic-7d': value => readTrafficSeries(value, '7d'),
  'traffic-30d': value => readTrafficSeries(value, '30d'),
  'traffic-90d': value => readTrafficSeries(value, '90d'),
};
const replies = JSON.parse(readFileSync(0, 'utf8'));
let failed = false;
for (const [name, body] of Object.entries(replies)) {
  try {
    decoders[name](body);
  } catch {
    console.error('panel-web rejected native JSON for ' + name);
    failed = true;
  }
}
if (failed) process.exitCode = 1;
