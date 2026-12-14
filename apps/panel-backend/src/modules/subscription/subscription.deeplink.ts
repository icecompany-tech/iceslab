import type { AppAction } from '@iceslab/shared/subpage/subscription.page-apps';

export function deeplinkHref(
  scheme: Extract<AppAction, { kind: 'deeplink' }>['scheme'],
  subUrl: string,
): string {
  const enc = encodeURIComponent(subUrl);
  switch (scheme) {
    case 'hiddify':
      return `hiddify://import/${subUrl}`;
    case 'streisand':
      return `streisand://import/${subUrl}`;
    case 'v2rayng':
      return `v2rayng://install-sub?url=${enc}`;
    case 'clash':
      return `clash://install-config?url=${enc}`;
    case 'singbox':
      return `sing-box://import-remote-profile?url=${enc}`;
    case 'shadowrocket':
      return `sub://${Buffer.from(subUrl, 'utf8').toString('base64')}`;
    // The wrapper form both apps document: the subscription URL is appended
    // whole, the way hiddify:// and streisand:// take it, not as a query
    // parameter. Verified 2026-09-11 against docs.v2raytun.com/deep-link for
    // v2raytun://import/ and against the Happ-family INCY deep-link docs plus a
    // third-party resolver that handles happ://add/ for the other. Both apps
    // also have an encrypted variant (happ://crypt*, v2raytun://crypt) which
    // needs their key material, so the plain wrapper is what we emit.
    case 'happ':
      return `happ://add/${subUrl}`;
    case 'v2raytun':
      return `v2raytun://import/${subUrl}`;
  }
}
