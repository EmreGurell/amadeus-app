import { clamp, hash, noise, shadeChar, smooth, type SceneFactory } from "./grid";

// The facets of assets/brand/amadeus-mozart-hair.svg (brightness, corner points); later ones lie on top.
const FACETS = ([
  [.87, "627 266 419 370 537 545 627 585"], [.96, "627 266 835 370 717 545 627 585"],
  [.67, "419 370 314 454 537 545"], [.83, "835 370 940 454 717 545"],
  [.47, "314 454 295 619 401 718 457 568 537 545"], [.65, "940 454 959 619 853 718 797 568 717 545"],
  [.74, "314 454 295 619 401 718 350 566"], [.73, "940 454 959 619 853 718 904 566"],
  [.95, "295 619 219 685 305 724 371 725 450 787 401 718"], [.96, "959 619 1035 685 949 724 883 725 804 787 853 718"],
  [.83, "219 685 207 816 323 808 305 724"], [.84, "1035 685 1047 816 931 808 949 724"],
  [.66, "207 816 295 897 401 874 350 765 323 808"], [.67, "1047 816 959 897 853 874 904 765 931 808"],
  [.85, "401 718 450 787 401 874 350 765"], [.85, "853 718 804 787 853 874 904 765"],
  [.19, "305 724 371 725 401 761 350 765 323 808"], [.19, "949 724 883 725 853 761 904 765 931 808"],
] as [number, string][]).map(([brightness, path]) => {
  const numbers = path.split(" ").map(Number);
  const points = numbers.flatMap((x, i) => i % 2 ? [] : [[x, numbers[i + 1]] as const]);
  const centerX = points.reduce((sum, [x]) => sum + x, 0) / points.length;
  const centerY = points.reduce((sum, [, y]) => sum + y, 0) / points.length;
  return { brightness, points, angle: Math.atan2(centerY - 600, centerX - 627) };
});
const TOP_FIRST = [...FACETS].reverse();
const DRAWING_WIDTH = 840, DRAWING_HEIGHT = 631;

function contains(points: (readonly [number, number])[], x: number, y: number): boolean {
  let inside = false;
  for (let i = 0, j = points.length - 1; i < points.length; j = i++) {
    const [ax, ay] = points[i], [bx, by] = points[j];
    if ((ay > y) !== (by > y) && x < (bx - ax) * (y - ay) / (by - ay) + ax) inside = !inside;
  }
  return inside;
}

const NOTES = "♪♫♩♬";

export const wig: SceneFactory = (grid) => {
  const { width, height, columns, rows } = grid;
  const scale = Math.min(width * .96 / DRAWING_WIDTH, height * .86 / DRAWING_HEIGHT) * .47;
  const left = width / 2 - 627 * scale, top = height * .44 - 582 * scale;
  const hair: { column: number; row: number; facet: (typeof FACETS)[number]; u: number; v: number }[] = [];
  for (let row = 0; row < rows; row++) for (let column = 0; column < columns; column++) {
    const u = (grid.centerX(column) - left) / scale, v = (grid.centerY(row) - top) / scale;
    const facet = TOP_FIRST.find(({ points }) => contains(points, u, v));
    if (facet) hair.push({ column, row, facet, u, v });
  }
  const flakes = Math.round(columns * rows / 75);
  const noteColumns = Math.max(3, Math.round(width / 150)), noteRows = Math.max(3, Math.round(height / 145));

  // One tiny note at most per tile, so they stay sparse and evenly spread; each fades in, rises and fades out.
  const drawNotes = () => {
    for (let id = 0; id < noteColumns * noteRows; id++) {
      const age = grid.time / (13 + hash(id, 1) * 11) + hash(id, 2), life = Math.floor(age), t = age - life;
      if (hash(id, life + 20) > .62) continue;
      grid.glyphs.push({
        x: (id % noteColumns + .15 + .7 * hash(id, life + 40)) * width / noteColumns + Math.sin(grid.time * .4 + id) * 5,
        y: (Math.floor(id / noteColumns) + .2 + .7 * hash(id, life + 60)) * height / noteRows - t * 26,
        char: NOTES[Math.floor(hash(id, life + 80) * NOTES.length)],
        light: Math.sin(t * Math.PI) * (.34 + .26 * hash(id, life + 90)),
      });
    }
  };

  const drawPowder = () => {
    for (let i = 0; i < flakes; i++) {
      const age = (grid.time * (.7 + hash(i, 2) * .6) + hash(i, 5) * 40) / 9, life = Math.floor(age), t = age - life;
      const start = hair[Math.floor(hash(i, life + 9) * hair.length)];
      grid.put(start.column + Math.sin(t * 7 + i) * 3 + (start.column - columns / 2) * t * .35,
        start.row + t * t * rows * .6 + t * 4,
        t < .3 ? "*" : t < .6 ? "+" : t < .8 ? ":" : ".", .8 * (1 - t) * smooth(0, .08, t));
    }
  };

  return () => {
    drawNotes();
    if (hair.length === 0) return;
    for (const { column, row, facet, u, v } of hair) {
      const lit = .5 + .5 * Math.cos(facet.angle - grid.time * .35);
      const strand = noise(u * .012 + Math.sin(v * .012) * 1.5, v * .035 - grid.time * .25);
      const light = facet.brightness * (.28 + .5 * lit + .34 * strand);
      grid.put(column, row, shadeChar(light), clamp(light * .95));
    }
    drawPowder();
  };
};
