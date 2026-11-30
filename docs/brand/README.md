# Pentymento brand kit

<img src="logo/mark.svg" width="96" alt="The Pentymento mark: three even layers inside a counter-clockwise arrow">

Everything here comes from the [brand guidelines](../design/pentymento-brand.md). The SVG files are the masters; every PNG and ICO is exported from them by `make brand` and never edited by hand.

## Name

| Write | When | Never |
| --- | --- | --- |
| **Pentymento** | Prose, titles, docs, announcements. Pentymento™ on the first prominent use only | PentyMento, Pentimento, PM, Penty |
| **`pentym`** | Anything typed or seen in a terminal, always lowercase and in code formatting | Pentym |

Pronounced *pen-tih-MEN-toh* (Pentymento) and *PEN-tim* (`pentym`).

## Lines

| Line | Text |
| --- | --- |
| Tagline | **Undo the DROP.** |
| Subtitle | Point-in-time recovery and undo-DROP for self-hosted Postgres and MongoDB, in a single binary. |
| Metaphor line | Every earlier version, still underneath. |

<!-- docscheck:allow -->
Never "never lose data", "guaranteed" or "instant".

## Colour

| Role | Light | Dark | Used for |
| --- | --- | --- | --- |
| Brand | `#4F46E5` | `#A5B4FC` | The mark's arc, links, headings |
| Brand, deep | `#3730A3` | `#C7D2FE` | The mark's layers, text on light tints |
| Ink | `#1C1B22` | `#ECEBF2` | Body text, the single-colour mark |
| Muted | `#5B5A66` | `#A09FAB` | Secondary text |
| Surface | `#FAFAF7` | `#16151B` | Backgrounds |
| OK | `#1A8148` | `#4ADE80` | Success, only |
| Warning | `#966708` | `#FBBF24` | Warnings, only |
| Critical | `#CF3B3B` | `#F87171` | Errors, failures, gaps, only |

Every colour passes WCAG AA (4.5:1) against the surface of its mode, which a test checks. Status colours mean status and are never decorative, and a status always has a word or symbol too. Stay clear of the engines' colours (Postgres slate blue, MongoDB green).

## Type

[Inter](https://rsms.me/inter/) Semibold for the wordmark and headings, Inter Regular for text, [JetBrains Mono](https://www.jetbrains.com/lp/mono/) for code, commands and terminal recordings; `system-ui` and `ui-monospace` as fallbacks. Both are under the SIL Open Font License. The files here outline Inter's letters, so they need no font installed; no font files are shipped.

## The mark

D1: three even layers inside a counter-clockwise arc that is open on the right, its arrowhead pointing back into the opening.

| Do | Don't |
| --- | --- |
| Keep clear space of at least one layer's height on every side | Make it a clock face: no hands, no ticks |
| Use the full mark from 32 px up, the small mark below | Recolour outside the palette, stretch, rotate, outline, shadow or add gradients |
| Use the single-colour versions on photos or tints | Change the number of layers, or highlight one |
| Put it on the surface colours or plain backgrounds | Put brushes, palettes or easels near it |

## Files

| File | What |
| --- | --- |
| `logo/mark.svg`, `mark-dark.svg`, `mark-ink.svg`, `mark-white.svg` | The mark: colour on light, colour on dark, single-colour ink and white. PNG at 512, 256 and 128 px in `png/` |
| `logo/mark-small.svg`, `mark-small-dark.svg`, `mark-small-ink.svg` | The small mark for 32 px and below: heavier strokes, two layers. PNG at 64, 32 and 16 px |
| `logo/lockup.svg`, `lockup-dark.svg`, `lockup-ink.svg` | The mark and the wordmark. PNG at 128 px tall |
| `logo/wordmark.svg`, `wordmark-dark.svg` | The wordmark alone |
| `web/favicon.svg`, `web/favicon.ico` | The favicon: the SVG follows the browser's light or dark scheme; the ICO holds 16 and 32 px |
| `web/apple-touch-icon.svg` / `.png` | 180 px, on the light surface |
| `web/social-preview.svg` / `.png`, `-dark` | The GitHub social preview, 1280 × 640; the light one is the default |
| `web/banner.svg` / `.png`, `-dark` | The README banner, 1280 × 320, switched by `<picture>` |
| `terminal/pentymento-dark.json` | The screenshot and recording theme (Brand 9.2), in the Windows Terminal and VHS scheme format |
| `tools/masters.py` | Writes the SVG masters |

## Making the files

The masters are written by `tools/masters.py`: it draws the mark on a 64-unit grid and outlines the text from Inter, so every master holds only filled paths. To change the mark or the text, change the script, then:

```sh
pip install fonttools uharfbuzz
python docs/brand/tools/masters.py <directory holding Inter-SemiBold.ttf and Inter-Regular.ttf>
make brand
```

Inter's static fonts are in `extras/ttf/` of [its releases](https://github.com/rsms/inter/releases). `make brand` exports every PNG and ICO from the masters; `make lint` fails when a committed export no longer matches its master.

## Trademark

Pentymento is an unregistered trademark of the project. What you may do with the name and the mark is in [TRADEMARKS.md](../../TRADEMARKS.md).
