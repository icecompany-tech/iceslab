/**
 * `url` with its `protocols` parameter set to `list`, or taken away for an
 * empty one. Every other parameter stays, in its order; `protocols` goes
 * first, so one selection always spells the same URL.
 *
 * ⚠ Plain JavaScript with no outside references: the page's switcher runs THIS
 * function's source in the browser (subscription.page-script.ts), so the link
 * the server prints and the link the switcher writes are one rule.
 */
export function withProtocols(url: string, list: readonly string[]): string {
  var hash = url.indexOf('#');
  var frag = hash < 0 ? '' : url.slice(hash);
  var rest = hash < 0 ? url : url.slice(0, hash);
  var q = rest.indexOf('?');
  var base = q < 0 ? rest : rest.slice(0, q);
  var params = (q < 0 ? '' : rest.slice(q + 1)).split('&').filter(function (p) {
    return p !== '' && p.indexOf('protocols=') !== 0;
  });
  if (list.length > 0) params.unshift('protocols=' + list.join(','));
  return base + (params.length > 0 ? '?' + params.join('&') : '') + frag;
}
