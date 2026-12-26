// Writes routable.json: what the old backend's isPublicRoutableIp answers.
// Run from the repository root with ICESLAB_ARCHIVE_ROOT set to the extracted
// archived build.
import { writeFileSync } from 'node:fs';
import { isAbsolute, join } from 'node:path';
import { pathToFileURL } from 'node:url';

const archiveRoot = process.env.ICESLAB_ARCHIVE_ROOT;
if (!archiveRoot || !isAbsolute(archiveRoot)) throw new Error('ICESLAB_ARCHIVE_ROOT must be an absolute extracted archived-build path');
const { isPublicRoutableIp } = await import(pathToFileURL(join(archiveRoot, 'apps/panel-backend/src/lib/util/ip.ts')).href);

const addresses = [
  '8.8.8.8', '45.33.1.1', '192.0.2.1', '198.51.100.1', '203.0.113.9', '240.0.0.1', '255.255.255.255',
  '0.1.2.3', '10.0.0.1', '100.64.0.1', '100.127.255.1', '100.128.0.1', '127.0.0.1', '169.254.1.1',
  '172.15.0.1', '172.16.0.1', '172.31.0.1', '172.32.0.1', '192.168.1.1',
  '224.0.0.1', '239.255.255.255',
  '2606:4700::1111', '::1', '::', 'fc00::1', 'fd00::1', 'fe80::1', 'FE80::1', 'fe80::1%eth0', 'ff02::1',
  '2001:db8::1', '2001:db8::', 'fec0::1',
  '0:0:0:0:0:0:0:1', '0:0:0:0:0:0:0:0', '0::1',
  'fe81::1', 'fe90::1', 'febf::1',
  '2001:0db8::1', '2001:DB8::1',
  'fc::1', 'fd::1', 'ff::1',
  '::ffff:8.8.8.8', '::ffff:10.0.0.1', '::FFFF:127.0.0.1',
  '::ffff:0808:0808', '::ffff:0a00:0001', '0:0:0:0:0:ffff:10.0.0.1', '0:0:0:0:0:ffff:8.8.8.8',
  'not an address', '', '1.2.3', '1.2.3.4.5', '01.2.3.4',
];
const out = addresses.map((ip) => ({ ip, ts: isPublicRoutableIp(ip) }));
const path = new URL('./routable.json', import.meta.url);
writeFileSync(path, `${JSON.stringify(out, null, 1)}\n`);
console.log(out.length);
