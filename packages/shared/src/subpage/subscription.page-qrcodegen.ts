/**
 * The QR encoder the subscription page carries, inline.
 *
 * WHY INLINE. The page is opened over a censored link, so it fetches nothing:
 * every asset it needs travels with it. Until now the codes were drawn on the
 * SERVER as SVG and embedded, which is three codes on a page with one
 * AmneziaWG node and about 5 KB gzip each. One encoder shipped once is
 * cheaper from the second code onward, and it is the same code on the wire
 * either way.
 *
 * WHICH ENCODER, and what it cost. Both candidates were minified with the same
 * esbuild (0.28.2, --minify --target=es2017) and gzipped at level 9:
 *   nayuki QR-Code-generator   11 998 B raw / 4 259 B gzip
 *   qrcode-svg (its own dist)  18 683 B raw / 6 455 B gzip
 * The smaller one, at the same ecl=M, is this one.
 *
 * VENDORED, not a dependency: it is served as text inside the page, so it has
 * to be bytes we hold, not a module the bundler resolves. To refresh it:
 *   curl -fsSL https://raw.githubusercontent.com/nayuki/QR-Code-generator/master/typescript-javascript/qrcodegen.ts -o qrcodegen.ts
 *   esbuild qrcodegen.ts --minify --target=es2017 --outfile=qrcodegen.min.js
 * and paste the result below, keeping the licence note. The test beside this
 * file then re-checks the encoder against qrcode-svg on real payloads, so a
 * bad paste fails rather than ships a code nobody can scan.
 *
 * Copyright (c) Project Nayuki. (MIT License)
 * https://www.nayuki.io/page/qr-code-generator-library
 *
 * Permission is hereby granted, free of charge, to any person obtaining a copy
 * of this software and associated documentation files (the "Software"), to deal
 * in the Software without restriction, including without limitation the rights
 * to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
 * copies of the Software, and to permit persons to whom the Software is
 * furnished to do so, subject to the following conditions:
 * - The above copyright notice and this permission notice shall be included in
 *   all copies or substantial portions of the Software.
 * - The Software is provided "as is", without warranty of any kind, express or
 *   implied, including but not limited to the warranties of merchantability,
 *   fitness for a particular purpose and noninfringement. In no event shall the
 *   authors or copyright holders be liable for any claim, damages or other
 *   liability, whether in an action of contract, tort or otherwise, arising
 *   from, out of or in connection with the Software or the use or other
 *   dealings in the Software.
 */
import qrcodegenMinLines from './qrcodegen-min.json' with { type: 'json' };

export const QRCODEGEN_MIN = qrcodegenMinLines.join('\n');
