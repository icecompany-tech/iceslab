import pageCatalog from './page-catalog.json' with { type: 'json' };
import glyphCatalog from './glyphs.json' with { type: 'json' };

// Typed adapter over the shared glyph geometry source for the public subscription page.
//
// Two different things live in one table, told apart by `ink`:
//   - 36 SERVICE glyphs, ours to change: 14 Tabler Icons (MIT) that came with
//     the library, plus 19 drawn for this page in the layout prototype;
//   - 27 brand MARKS of the apps we name, each with its own watermark
//     opacity, which is why `ink` is a per-key number and not one constant.
//
// Source of truth for the ARTWORK is `glyphs.json`, exported from docs/plan/subpage-icons/ (svg-library.json
// plus README.md: origin, licence and the opacity table taken from life on
// 2026-09-19) and, for the 19 marked below, docs/plan/subpage-proto/index.html.
// The neutral glyph source was transferred from those mechanically and must stay that
// way for the marks: geometry is never edited here, because they are other
// people's trademarks. The transfer drops `xmlns` (inline SVG in HTML needs
// none), drops width/height (the caller sizes it), collapses the whitespace
// between elements, and splits the root attributes off the body so one `<svg>`
// shell can serve every glyph. The fourteen keys the library and the prototype
// share were compared and are byte-identical, so there is one copy of each.
//
// ⚠ Weight. The page is opened where a foreign domain will not answer, so every
// glyph is inlined, and an inlined glyph is bytes on the wire for every reader.
// Nothing in here reaches the page by existing: a render collects what it draws
// through a GlyphSheet (see below), emits each body once and references it
// everywhere else. Keep it that way - a loop over this whole table would add
// tens of kilobytes of marks nobody is shown. Measured on the registry of
// 2026-09-21: 27 marks in the table, 12 of them reachable from an app row.
//
// Tabler Icons are MIT; the licence note belongs next to the page when it is
// published. The marks are their owners' trademarks, kept unedited, standing
// next to the app's own name the way any install guide shows them.

export interface Glyph {
  /** viewBox, kept as the artwork was drawn: marks are 0 0 50 50, Tabler is 24,
   *  AmneziaWG is 0 0 568 568 and stays that way. Rescaling someone else's mark
   *  onto our grid is redrawing it. */
  box: string;
  /** Root attributes the artwork needs (the Tabler stroke setup). */
  attrs?: string;
  /** Watermark opacity. Present on brand marks only, and it is what tells a
   *  mark from a service glyph. Happ is nearly solid fill and Shadowrocket is a
   *  thin outline: at one opacity the first shouts and the second disappears. */
  ink?: number;
  body: string;
}

export type GlyphKey = keyof typeof GLYPHS;

type GlyphCatalog = { [K in keyof typeof glyphCatalog]: Glyph };
export const GLYPHS = glyphCatalog as unknown as GlyphCatalog;

export const APP_MARK = pageCatalog.appMark as Record<string, GlyphKey>;

export function isMark(key: GlyphKey): boolean {
  return GLYPHS[key].ink !== undefined;
}

const SYM = 'g-';

export interface GlyphSheet {
  /** Draw one glyph, recording that this page needs its artwork.
   *
   *  ⚠ The caller sizes it. What comes back is an `<svg>` with no width or
   *  height of its own (the symbol carries the viewBox), and an unsized inline
   *  svg falls back to 300x150. Give every `cls` a size in the stylesheet. */
  draw(key: GlyphKey, opts?: { cls?: string; ink?: number }): string;
  /** The app's mark. '' if we have no artwork for that app, which is a
   *  decision rather than a gap, see APP_MARK.
   *
   *  `watermark: true` applies the opacity measured for THAT mark. Only for the
   *  oversized mark bleeding off a card: in a small slot next to the app's name
   *  the mark is the identification, and 0.14 would leave a smudge. */
  mark(appName: string, opts?: { cls?: string; watermark?: boolean }): string;
  /** Every recorded glyph, defined once. Emit this ONCE per document, before
   *  the first `draw` output in the markup. */
  sprite(): string;
  /** Keys recorded so far. For tests and for the weight report. */
  drawn(): GlyphKey[];
}

/**
 * A per-page sheet: each glyph is DEFINED once and REFERENCED where drawn.
 *
 * Both halves of that sentence pay for themselves.
 *
 * Defined once, because a document carries a panel per platform and the same
 * app stands on up to eight of them. Inlining the artwork at each occurrence
 * put 46 KB of duplicate paths on a 57 KB page, measured 2026-09-21: Streisand
 * alone is 4.4 KB and appears twice. With a sprite the second occurrence costs
 * a `<use>`, about forty bytes.
 *
 * Only what is drawn, because the table holds 44 glyphs and a reader is shown
 * maybe a dozen. This page is opened where a foreign domain will not answer, so
 * there is no CDN to push the rest to: unused artwork is simply bytes nobody
 * needs. Never loop over GLYPHS to build the sprite.
 *
 * Defining once also disposes of the id collision the icon README warns about:
 * OneXray carries an internal mask id, and the danger was two copies of it in
 * one document. There is now exactly one copy of any glyph's body, so there is
 * nothing to collide with.
 */
export function createGlyphSheet(): GlyphSheet {
  // Insertion-ordered, so the sprite is stable and diffable between renders.
  const used = new Set<GlyphKey>();
  return {
    draw(key, opts = {}) {
      used.add(key);
      // cls and ink are ours, never user input. The artwork is a trusted
      // constant; everything from an admin or a subscriber still goes via esc.
      const cls = opts.cls ? ` class="${opts.cls}"` : '';
      const style = opts.ink !== undefined ? ` style="opacity:${opts.ink}"` : '';
      return `<svg${cls}${style} aria-hidden="true"><use href="#${SYM}${key}"/></svg>`;
    },
    mark(appName, opts = {}) {
      const key = APP_MARK[appName];
      if (!key) return '';
      const g: Glyph = GLYPHS[key];
      return this.draw(key, { cls: opts.cls, ink: opts.watermark ? g.ink : undefined });
    },
    sprite() {
      if (used.size === 0) return '';
      const symbols = [...used]
        .map((key) => {
          const g: Glyph = GLYPHS[key];
          // The viewBox rides on the symbol, which is what lets one sheet hold
          // glyphs drawn on 24, on 50 and on 568 and have every `<use>` scale.
          return `<symbol id="${SYM}${key}" viewBox="${g.box}"${g.attrs ? ' ' + g.attrs : ''}>${g.body}</symbol>`;
        })
        .join('');
      // aria-hidden + display:none would kill the references in some engines,
      // so the sheet is sized to nothing instead, the usual way to hide a
      // sprite while keeping `<use>` resolvable.
      return `<svg class="sprite" width="0" height="0" aria-hidden="true" focusable="false">${symbols}</svg>`;
    },
    drawn() {
      return [...used];
    },
  };
}
