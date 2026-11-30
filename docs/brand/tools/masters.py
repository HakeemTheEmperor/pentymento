# SPDX-License-Identifier: Apache-2.0
# Copyright 2026 Toluwalase Akinyemi

"""Writes Pentymento's SVG masters (Brand 6, 9.4, 14).

Every master holds only filled paths: the D1 mark is drawn here on a
64-unit grid, and text is outlined from Inter, so the files render the
same everywhere and need no fonts. PNG and ICO exports are made from the
masters by `make brand` (internal/devtools/brandexport), never by hand.

Run it from the repository root with Inter's static fonts (SIL OFL,
https://github.com/rsms/inter/releases, extras/ttf/) in a directory:

    pip install fonttools uharfbuzz
    python docs/brand/tools/masters.py <directory holding Inter-SemiBold.ttf and Inter-Regular.ttf>
    make brand
"""

import math
import os
import sys

import uharfbuzz as hb
from fontTools.pens.svgPathPen import SVGPathPen
from fontTools.pens.transformPen import TransformPen
from fontTools.ttLib import TTFont

OUT = os.path.join("docs", "brand")

# Palette (Brand 7): light and dark.
PALETTE = {
    "light": {"brand": "#4F46E5", "deep": "#3730A3", "ink": "#1C1B22", "muted": "#5B5A66", "surface": "#FAFAF7"},
    "dark": {"brand": "#A5B4FC", "deep": "#C7D2FE", "ink": "#ECEBF2", "muted": "#A09FAB", "surface": "#16151B"},
}

TAGLINE = "Undo the DROP."
SUBTITLE = ["Point-in-time recovery and undo-DROP for self-hosted", "Postgres and MongoDB, in a single binary."]


def f(x):
    """A coordinate, rounded so the files stay stable and small."""
    s = "%.2f" % x
    s = s.rstrip("0").rstrip(".")
    return "0" if s == "-0" else s


def polar(cx, cy, r, deg):
    """A point at an angle in degrees, counter-clockwise from the right, on screen (y down)."""
    a = math.radians(deg)
    return cx + r * math.cos(a), cy - r * math.sin(a)


def pill(x, y, w, h):
    """A rectangle with fully rounded ends, as a path."""
    r = h / 2
    return "M%s %sH%sA%s %s 0 0 1 %s %sH%sA%s %s 0 0 1 %s %sZ" % (
        f(x + r), f(y), f(x + w - r), f(r), f(r), f(x + w - r), f(y + h), f(x + r), f(r), f(r), f(x + r), f(y))


def ring_arc(cx, cy, r, w, start, end):
    """A thick arc from start to end degrees, counter-clockwise, as a filled outline with a round
    cap at the start and a square end (where the arrowhead sits)."""
    ro, ri = r + w / 2, r - w / 2
    large = 1 if (end - start) % 360 > 180 else 0
    so, eo = polar(cx, cy, ro, start), polar(cx, cy, ro, end)
    si, ei = polar(cx, cy, ri, start), polar(cx, cy, ri, end)
    return ("M%s %sA%s %s 0 %d 0 %s %sL%s %sA%s %s 0 %d 1 %s %sA%s %s 0 0 0 %s %sZ" % (
        f(so[0]), f(so[1]), f(ro), f(ro), large, f(eo[0]), f(eo[1]),
        f(ei[0]), f(ei[1]), f(ri), f(ri), large, f(si[0]), f(si[1]),
        f(w / 2), f(w / 2), f(so[0]), f(so[1])))


def arrowhead(cx, cy, r, end, half, length):
    """A triangle whose base spans the ring at angle end and whose tip lies further along the
    circle, counter-clockwise."""
    b1, b2 = polar(cx, cy, r + half, end), polar(cx, cy, r - half, end)
    tip = polar(cx, cy, r, end + math.degrees(length / r))
    return "M%s %sL%s %sL%s %sZ" % (f(b1[0]), f(b1[1]), f(tip[0]), f(tip[1]), f(b2[0]), f(b2[1]))


# D1 (Brand 6.1): three even layers inside a counter-clockwise arc that is
# open on the right, with the arrowhead at its lower end pointing back up
# into the opening. No hands and no ticks: it is never a clock face.
FULL = dict(r=24.0, w=5.5, start=36.0, end=300.0, half=7.0, length=9.5,
            layers=3, layer_w=22.0, layer_h=4.5, gap=3.5)
# The small version (Brand 6.1, below 32 px): heavier strokes, two layers.
SMALL = dict(r=23.0, w=8.0, start=40.0, end=298.0, half=9.5, length=11.0,
             layers=2, layer_w=22.0, layer_h=7.5, gap=5.5)


def mark_paths(g, ox=0.0, oy=0.0, scale=1.0):
    """The mark's arc (with its arrowhead) and its layers as path data, on the 64-unit grid
    moved to (ox, oy) and scaled."""
    cx, cy = 32.0, 32.0
    arc = ring_arc(cx, cy, g["r"], g["w"], g["start"], g["end"]) + arrowhead(cx, cy, g["r"], g["end"], g["half"], g["length"])
    total = g["layers"] * g["layer_h"] + (g["layers"] - 1) * g["gap"]
    y0 = cy - total / 2
    layers = "".join(pill(cx - g["layer_w"] / 2, y0 + i * (g["layer_h"] + g["gap"]), g["layer_w"], g["layer_h"])
                     for i in range(g["layers"]))
    return transform(arc, ox, oy, scale), transform(layers, ox, oy, scale)


def transform(d, ox, oy, s):
    """Moves and scales path data written with M, L, H, V, A and Z commands (absolute)."""
    if (ox, oy, s) == (0, 0, 1):
        return d
    out, i = [], 0
    import re
    tokens = re.findall(r"[MLHVAZ]|-?\d+(?:\.\d+)?", d)
    cmd = None
    args = []

    def flush():
        if cmd is None:
            return
        if cmd in "ML":
            out.append(cmd + "%s %s" % (f(args[0] * s + ox), f(args[1] * s + oy)))
        elif cmd == "H":
            out.append("H" + f(args[0] * s + ox))
        elif cmd == "V":
            out.append("V" + f(args[0] * s + oy))
        elif cmd == "A":
            rx, ry, rot, la, sw, x, y = args
            out.append("A%s %s %s %d %d %s %s" % (f(rx * s), f(ry * s), f(rot), int(la), int(sw), f(x * s + ox), f(y * s + oy)))
        elif cmd == "Z":
            out.append("Z")

    for t in tokens:
        if t in "MLHVAZ":
            flush()
            cmd, args = t, []
            if t == "Z":
                flush()
                cmd = None
        else:
            args.append(float(t))
    flush()
    return "".join(out)


class Font:
    """An Inter face, for outlining shaped text."""

    def __init__(self, path):
        self.tt = TTFont(path)
        self.glyphs = self.tt.getGlyphSet()
        self.upem = self.tt["head"].unitsPerEm
        blob = hb.Blob.from_file_path(path)
        self.hbfont = hb.Font(hb.Face(blob))
        self.order = self.tt.getGlyphOrder()

    def outline(self, text, size, x, baseline, tracking=0.0):
        """Path data for text set at size with its baseline at (x, baseline); tracking is extra
        space per letter as a fraction of the size. Returns the path and the advance width."""
        buf = hb.Buffer()
        buf.add_str(text)
        buf.guess_segment_properties()
        hb.shape(self.hbfont, buf, {"kern": True, "liga": True})
        k = size / self.upem
        pen_x = 0.0
        parts = []
        for info, pos in zip(buf.glyph_infos, buf.glyph_positions):
            name = self.order[info.codepoint]
            pen = SVGPathPen(self.glyphs, ntos=f)
            tp = TransformPen(pen, (k, 0, 0, -k, x + (pen_x + pos.x_offset) * k, baseline - pos.y_offset * k))
            self.glyphs[name].draw(tp)
            parts.append(pen.getCommands())
            pen_x += pos.x_advance + tracking * self.upem
        width = (pen_x - tracking * self.upem) * k
        return "".join(parts), width

    def cap_height(self, size):
        return self.tt["OS/2"].sCapHeight * size / self.upem


def svg(w, h, body, title, bg=None):
    rect = '<rect width="%s" height="%s" fill="%s"/>' % (f(w), f(h), bg) if bg else ""
    return ('<svg xmlns="http://www.w3.org/2000/svg" width="%s" height="%s" viewBox="0 0 %s %s" role="img" aria-label="%s">'
            '<title>%s</title>%s%s</svg>\n' % (f(w), f(h), f(w), f(h), title, title, rect, body))


def path(d, fill):
    return '<path fill="%s" d="%s"/>' % (fill, d)


def write(name, text):
    p = os.path.join(OUT, name)
    os.makedirs(os.path.dirname(p), exist_ok=True)
    with open(p, "w", encoding="utf-8", newline="\n") as fh:
        fh.write(text)
    print(p)


def mark_body(g, arc_fill, layer_fill, ox=0.0, oy=0.0, scale=1.0):
    arc, layers = mark_paths(g, ox, oy, scale)
    return path(arc, arc_fill) + path(layers, layer_fill)


# The wordmark: Inter Semibold with slightly tightened letter spacing.
WORD_TRACKING = -0.012


def lockup_body(semi, colours, x, y, height):
    """The horizontal lockup: the mark at (x, y), height tall, then the wordmark, one layer's
    height of clear space apart, its cap height centred on the mark. Returns the body and width."""
    s = height / 64
    body = mark_body(FULL, colours["brand"], colours["deep"], x, y, s)
    size = height * 0.62
    cap = semi.cap_height(size)
    gap = 14 * s
    baseline = y + height / 2 + cap / 2
    d, w = semi.outline("Pentymento", size, x + height + gap, baseline, WORD_TRACKING)
    return body + path(d, colours["ink"]), height + gap + w


def main():
    if len(sys.argv) != 2:
        sys.exit(__doc__)
    semi = Font(os.path.join(sys.argv[1], "Inter-SemiBold.ttf"))
    regular = Font(os.path.join(sys.argv[1], "Inter-Regular.ttf"))
    light, dark = PALETTE["light"], PALETTE["dark"]
    ink, white = light["ink"], "#FFFFFF"

    # The mark, on a transparent background.
    for name, arc, layers in [("mark", light["brand"], light["deep"]), ("mark-dark", dark["brand"], dark["deep"]),
                              ("mark-ink", ink, ink), ("mark-white", white, white)]:
        write("logo/%s.svg" % name, svg(64, 64, mark_body(FULL, arc, layers), "Pentymento"))
    for name, arc, layers in [("mark-small", light["brand"], light["deep"]), ("mark-small-dark", dark["brand"], dark["deep"]),
                              ("mark-small-ink", ink, ink)]:
        write("logo/%s.svg" % name, svg(64, 64, mark_body(SMALL, arc, layers), "Pentymento"))

    # Lockups and the wordmark alone.
    h = 64
    for name, colours in [("lockup", light), ("lockup-dark", dark), ("lockup-ink", dict(brand=ink, deep=ink, ink=ink))]:
        body, w = lockup_body(semi, colours, 0, 0, h)
        write("logo/%s.svg" % name, svg(math.ceil(w), h, body, "Pentymento"))
    for name, colours in [("wordmark", light), ("wordmark-dark", dark)]:
        size = 40
        d, w = semi.outline("Pentymento", size, 0, semi.cap_height(size), WORD_TRACKING)
        write("logo/%s.svg" % name, svg(math.ceil(w), math.ceil(semi.cap_height(size) + size * 0.25), path(d, colours["ink"]), "Pentymento"))

    # Favicon: the small mark; its colours follow the browser's scheme.
    arc, layers = mark_paths(SMALL)
    fav = ('<svg xmlns="http://www.w3.org/2000/svg" width="64" height="64" viewBox="0 0 64 64">'
           '<style>.a{fill:%s}.l{fill:%s}@media (prefers-color-scheme:dark){.a{fill:%s}.l{fill:%s}}</style>'
           '<path class="a" d="%s"/><path class="l" d="%s"/></svg>\n' % (light["brand"], light["deep"], dark["brand"], dark["deep"], arc, layers))
    write("web/favicon.svg", fav)
    # The Apple touch icon: the full mark on the surface colour, with room around it.
    write("web/apple-touch-icon.svg", svg(180, 180, mark_body(FULL, light["brand"], light["deep"], 30, 30, 120 / 64), "Pentymento", light["surface"]))

    # Social preview, 1280 x 640 (Brand 9.4): the lockup, the tagline and the subtitle.
    for name, c in [("social-preview", light), ("social-preview-dark", dark)]:
        lh = 112
        body, lw = lockup_body(semi, c, 0, 0, lh)
        x0 = (1280 - lw) / 2
        body, _ = lockup_body(semi, c, x0, 150, lh)
        tag, tw = semi.outline(TAGLINE, 72, 0, 0)
        tag, _ = semi.outline(TAGLINE, 72, (1280 - tw) / 2, 380)
        subs = ""
        for i, line in enumerate(SUBTITLE):
            _, sw = regular.outline(line, 30, 0, 0)
            d, _ = regular.outline(line, 30, (1280 - sw) / 2, 452 + i * 42)
            subs += d
        write("web/%s.svg" % name, svg(1280, 640, body + path(tag, c["brand"]) + path(subs, c["muted"]), "Pentymento: " + TAGLINE, c["surface"]))

    # README banner: the same composition, wider and shorter.
    for name, c in [("banner", light), ("banner-dark", dark)]:
        W, H = 1280, 320
        lh = 88
        _, lw = lockup_body(semi, c, 0, 0, lh)
        body, _ = lockup_body(semi, c, (W - lw) / 2, 56, lh)
        _, tw = semi.outline(TAGLINE, 54, 0, 0)
        tag, _ = semi.outline(TAGLINE, 54, (W - tw) / 2, 232)
        write("web/%s.svg" % name, svg(W, H, body + path(tag, c["brand"]), "Pentymento: " + TAGLINE, c["surface"]))


if __name__ == "__main__":
    main()
