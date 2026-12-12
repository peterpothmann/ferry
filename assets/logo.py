"""Draw the ferry logo.

Two folders (local left, server right) are the two shores. A ferry carries
a file across the water between them. The name sits below, with the two r in
the colors of the two shores.

    python assets/logo.py

writes logo.svg and logo.png next to this script. The name needs the font
Rubik. The SVG stores the text as paths, so viewers do not need the font.
"""

from pathlib import Path

import matplotlib.pyplot as plt
import numpy as np
from matplotlib.patches import FancyBboxPatch, Polygon
from matplotlib.transforms import Affine2D

OUT = Path(__file__).parent

BG = "#18202c"
LOCAL = "#2bb3a3"
REMOTE = "#f2a541"
ROW = "#18202c"
WATER = "#4fa3e0"
HULL = "#eef2f7"
DOC = "#ffffff"
FOLD = "#c9d3df"
TEXT = "#eef2f7"
FONT = "Rubik"


def rounded(ax, x, y, w, h, r, color, z=1):
    ax.add_patch(FancyBboxPatch(
        (x + r, y + r), w - 2 * r, h - 2 * r,
        boxstyle=f"round,pad={r}", fc=color, ec="none", zorder=z))


def shade(hex_color, f):
    """Darken a hex color by factor f (0..1)."""
    rgb = [int(hex_color[i:i + 2], 16) for i in (1, 3, 5)]
    return "#" + "".join(f"{int(c * f):02x}" for c in rgb)


def points_per_unit(ax):
    """Size of one data unit in points, to give line widths in data units."""
    fig = ax.figure
    width_pt = ax.get_window_extent().width * 72 / fig.dpi
    x0, x1 = ax.get_xlim()
    return width_pt / (x1 - x0)


def folder(ax, x, color, rows, mirror=False):
    """A folder icon with a directory tree on its front.

    `mirror` puts the tab on the right, so both folders face the water.
    """
    w, y0, h = 25, 35, 29
    tab_w, tab_h, slope = 10, 4, 3.5
    back = shade(color, 0.72)

    # Back side and tab as one shape, so the tab sits flush on the outer
    # edge. The shape is shrunk by r and then drawn with an edge line of
    # width 2r in the same color, which rounds the corners.
    r = 1.2
    top = y0 + h
    shape = [(r, y0 + 4 + r), (r, top + tab_h - r),
             (tab_w - r / 2, top + tab_h - r), (tab_w + slope - r / 2, top - r),
             (w - r, top - r), (w - r, y0 + 4 + r)]
    if mirror:
        shape = [(w - dx, y) for dx, y in shape]
    ax.add_patch(Polygon([(x + dx, y) for dx, y in shape], closed=True,
                         fc=back, ec=back, lw=2 * r * points_per_unit(ax),
                         joinstyle="round", zorder=2))
    rounded(ax, x, y0, w, h - 7, 2.5, color, z=3)

    # Directory tree: a trunk with one branch per entry
    trunk = x + 5
    top = y0 + h - 13
    ys = [top - i * 6 for i in range(len(rows))]
    ax.plot([trunk, trunk], [top + 2.5, ys[-1]], color=ROW, lw=2.2,
            solid_capstyle="round", zorder=4)
    for y, length in zip(ys, rows):
        ax.plot([trunk, trunk + 3.5], [y, y], color=ROW, lw=2.2,
                solid_capstyle="round", zorder=4)
        rounded(ax, trunk + 5, y - 1.4, 12 * length, 2.8, 1.4, ROW, z=4)


def wave(ax, y, amp, phase, lw, z, x0=12, x1=88, periods=4,
         hide_below=None):
    x = np.linspace(x0, x1, 400)
    yw = y + amp * np.sin((x - x0) / (x1 - x0) * periods * 2 * np.pi
                          + phase)
    if hide_below:
        # Covers the part of the hull that lies under the water line. It
        # reaches only just below the hull bottom, so it does not cut into
        # the wave below.
        lo, hi = hide_below
        m = (x >= lo) & (x <= hi)
        ax.fill_between(x[m], yw[m], y - 2, color=BG, lw=0, zorder=z - 1)
    ax.plot(x, yw, color=WATER, lw=lw, solid_capstyle="round", zorder=z)


def draw_scene(ax):

    # The folders are the two shores. The ferry crosses the water between
    # them at the same height.
    folder(ax, 6, LOCAL, [1.0, 0.6, 0.85])
    folder(ax, 69, REMOTE, [0.75, 1.0, 0.55], mirror=True)

    # The front wave is drawn over the hull, so the ferry sits in the water.
    wave(ax, 40, 1.5, 0.0, 3.2, z=8, x0=34, x1=66, periods=2,
         hide_below=(37, 63))
    wave(ax, 32, 1.5, np.pi, 3.2, z=4, x0=34, x1=66, periods=2)

    # Hull
    ax.add_patch(Polygon([(37.5, 50), (62.5, 50), (58, 39), (42, 39)],
                         closed=True, fc=HULL, ec="none", zorder=5,
                         joinstyle="round"))

    # File as cargo, with a folded corner
    x0, y0, w, h, f = 44, 51.5, 12, 16, 4.5
    ax.add_patch(Polygon([(x0, y0), (x0 + w, y0), (x0 + w, y0 + h - f),
                          (x0 + w - f, y0 + h), (x0, y0 + h)],
                         closed=True, fc=DOC, ec="none", zorder=6))
    ax.add_patch(Polygon([(x0 + w - f, y0 + h), (x0 + w - f, y0 + h - f),
                          (x0 + w, y0 + h - f)],
                         closed=True, fc=FOLD, ec="none", zorder=7))
    for i in range(3):
        ax.plot([x0 + 2.5, x0 + w - 2.5 - (3 if i == 0 else 0)],
                [y0 + 9 - i * 3] * 2, color=FOLD, lw=2.2,
                solid_capstyle="round", zorder=7)


def draw_name(ax, y, size):
    """Write "ferry" centered at y, the two r in the colors of the shores.

    `size` is the font size in data units.
    """
    style = dict(fontsize=size * points_per_unit(ax), family=FONT,
                 fontweight="bold", va="center", ha="left")
    canvas = ax.figure.canvas
    inv = ax.transData.inverted()

    # Measure the whole word first, to center it
    probe = ax.text(0, y, "ferry", alpha=0, **style)
    canvas.draw()
    box = probe.get_window_extent().transformed(inv)
    probe.remove()

    x = 50 - box.width / 2
    for part, color in (("fe", TEXT), ("r", LOCAL), ("r", REMOTE),
                        ("y", TEXT)):
        t = ax.text(x, y, part, color=color, **style)
        canvas.draw()
        x = t.get_window_extent().transformed(inv).x1


def draw_icon(ax):
    rounded(ax, 0, 0, 100, 100, 18, BG, z=0)
    background = len(ax.patches)

    # Draw the scene at full size, then shrink it a little and move it up
    # to make room for the name below.
    draw_scene(ax)
    move = (Affine2D().translate(-50, -50).scale(0.88).translate(50, 56)
            + ax.transData)
    for artist in ax.patches[background:] + ax.lines + ax.collections:
        artist.set_transform(move)

    draw_name(ax, 23, 15)


def setup(fig, rect, xlim, ylim):
    ax = fig.add_axes(rect)
    ax.set_xlim(*xlim)
    ax.set_ylim(*ylim)
    ax.set_aspect("equal")
    ax.axis("off")
    return ax


def save(fig, name):
    for ext in ("svg", "png"):
        fig.savefig(OUT / f"{name}.{ext}", transparent=True, dpi=200)
    plt.close(fig)


def main():
    fig = plt.figure(figsize=(2.56, 2.56))
    draw_icon(setup(fig, [0, 0, 1, 1], (0, 100), (0, 100)))
    save(fig, "logo")


if __name__ == "__main__":
    main()
