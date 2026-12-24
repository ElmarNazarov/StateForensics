"""Turns the raw README screenshots into small committed assets.

usage: python postprocess.py <raw-dir> <out-dir>

Static screenshots are reduced to a 256-colour palette (UI screenshots lose nothing visible);
the captioned frames become one animated GIF per language.
"""

import sys
from pathlib import Path

from PIL import Image

COMMON = ["04-rules", "06-findings", "07-finding", "08-investigate", "09-plan", "11-rehearsed", "12-audit"]
STATIC = {"en": [*COMMON, "10-approve-for-lab"], "ru": [*COMMON, "03-sources"]}
FRAMES = [
    "03-sources",
    "04-rules",
    "05-reconciliation",
    "06-findings",
    "07-finding",
    "08-investigate",
    "09-plan",
    "11-rehearsed",
]


def palette(img: Image.Image) -> Image.Image:
    return img.convert("RGB").quantize(colors=256, method=Image.Quantize.MEDIANCUT, dither=Image.Dither.NONE)


def main(raw: Path, out: Path) -> None:
    out.mkdir(parents=True, exist_ok=True)
    for lang in ("en", "ru"):
        for name in STATIC[lang]:
            palette(Image.open(raw / f"{lang}-{name}.png")).save(out / f"{lang}-{name}.png", optimize=True)
        frames = [palette(Image.open(raw / f"frame-{lang}-{name}.png")) for name in FRAMES]
        durations = [2600] * (len(frames) - 1) + [5000]
        frames[0].save(
            out / f"review-{lang}.gif",
            save_all=True,
            append_images=frames[1:],
            duration=durations,
            loop=0,
            optimize=True,
            disposal=1,
        )


if __name__ == "__main__":
    main(Path(sys.argv[1]), Path(sys.argv[2]))
