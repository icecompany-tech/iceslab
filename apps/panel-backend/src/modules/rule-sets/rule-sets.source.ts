import { lookup } from 'node:dns';
import { BlockList, isIP } from 'node:net';
import { Agent, fetch as dispatcherFetch, type RequestInit as DispatcherRequestInit } from 'undici';
import { assertPublicHttpUrl, fetchGuarded, readBoundedBytes } from '../../lib/util/guarded-fetch.js';

const nonPublic = new BlockList();
for (const [address, prefix] of [
  ['0.0.0.0', 8], ['10.0.0.0', 8], ['100.64.0.0', 10], ['127.0.0.0', 8],
  ['169.254.0.0', 16], ['172.16.0.0', 12], ['192.0.0.0', 24], ['192.0.2.0', 24],
  ['192.88.99.0', 24], ['192.168.0.0', 16], ['198.18.0.0', 15], ['198.51.100.0', 24],
  ['203.0.113.0', 24], ['224.0.0.0', 3],
] as const) nonPublic.addSubnet(address, prefix);
const globalV6 = new BlockList();
globalV6.addSubnet('2000::', 3, 'ipv6');
nonPublic.addSubnet('2001::', 23, 'ipv6');
nonPublic.addSubnet('2001:db8::', 32, 'ipv6');
nonPublic.addSubnet('2002::', 16, 'ipv6');
nonPublic.addSubnet('3fff::', 20, 'ipv6');

function publicIp(address: string): boolean {
  if (isIP(address) === 4) return !nonPublic.check(address, 'ipv4');
  return isIP(address) === 6 && globalV6.check(address, 'ipv6') && !nonPublic.check(address, 'ipv6');
}

export function sourceUrl(raw: string): string {
  const u = assertPublicHttpUrl(raw);
  const host = u.hostname.replace(/^\[|\]$/g, '');
  if (u.protocol !== 'https:' || u.username || u.password || u.hash || (isIP(host) && !publicIp(host))) {
    throw new Error('Expected a public HTTPS list URL');
  }
  return u.href;
}

// The address selected for the TLS socket is the one we check, including on redirects.
const dispatcher = new Agent({
  connect: {
    lookup(host, options, cb) {
      lookup(host, { ...options, all: true }, (err, addresses) => {
        if (err) return cb(err, '', 0);
        if (!addresses.length || addresses.some(row => !publicIp(row.address))) {
          return cb(new Error('List source must resolve to public addresses'), '', 0);
        }
        if (options.all) return cb(null, addresses);
        return cb(null, addresses[0]!.address, addresses[0]!.family);
      });
    },
  },
});

export async function fetchPublicHttps(raw: string, init: RequestInit, checkUrl?: (url: string) => void): Promise<Response> {
  return fetchGuarded(raw, init, async (input, options) => {
    // Node can bundle a different dispatcher ABI. Keep the client and its DNS-checking Agent together.
    const url = sourceUrl(String(input));
    checkUrl?.(url);
    const res = await dispatcherFetch(url, { ...options, dispatcher } as DispatcherRequestInit);
    return new Response(res.body as ReadableStream<Uint8Array<ArrayBuffer>> | null, { status: res.status, statusText: res.statusText, headers: Array.from(res.headers) });
  });
}

export async function readSource(raw: string): Promise<string[]> {
  const response = await fetchPublicHttps(raw, { signal: AbortSignal.timeout(15000) });
  if (!response.ok) {
    await response.body?.cancel();
    throw new Error('List source returned HTTP ' + response.status);
  }
  const bytes = await readBoundedBytes(response, 1024 * 1024);
  return new TextDecoder('utf-8', { fatal: true }).decode(bytes).split(/\r?\n/);
}
