export const TAU = Math.PI * 2;
export const CELL_HEIGHT = 14;

export const clamp = (value: number, min = 0, max = 1) => value < min ? min : value > max ? max : value;
export const mix = (a: number, b: number, t: number) => a + (b - a) * t;
export const smooth = (from: number, to: number, value: number) => {
  const t = clamp((value - from) / (to - from));
  return t * t * (3 - 2 * t);
};
export const bump = (a: number, b: number) => Math.exp(-a * a - b * b);

// A fixed pseudo-random number in 0..1 for a pair of integers: the scenes need the same stars in every frame.
export function hash(x: number, y = 0): number {
  let n = Math.imul(x | 0, 374761393) + Math.imul(y | 0, 668265263) | 0;
  n = Math.imul(n ^ (n >>> 13), 1274126177);
  return ((n ^ (n >>> 16)) >>> 0) / 4294967296;
}

export function noise(x: number, y: number): number {
  const i = Math.floor(x), j = Math.floor(y);
  const u = smooth(0, 1, x - i), v = smooth(0, 1, y - j);
  return mix(mix(hash(i, j), hash(i + 1, j), u), mix(hash(i, j + 1), hash(i + 1, j + 1), u), v);
}

export const layeredNoise = (x: number, y: number) =>
  noise(x, y) * .55 + noise(x * 2.1 + 9, y * 2.1 + 4) * .29 + noise(x * 4.3 + 3, y * 4.3 + 8) * .16;

const RAMP = " .,:-~=+*#%@";
export const shadeChar = (light: number) => RAMP[Math.round(clamp(light) * (RAMP.length - 1))];

export function strokeChar(dx: number, dy: number): string {
  const slope = Math.abs(dy) / (Math.abs(dx) + .001);
  if (slope > 2.4) return "|";
  if (slope > .75) return dx * dy > 0 ? "\\" : "/";
  return slope > .25 ? "~" : "-";
}

export interface Glyph { x: number; y: number; char: string; light: number }

// One frame of characters. Scenes write a character and its light (0..1) per cell; the renderer paints them.
export class AsciiGrid {
  readonly columns: number;
  readonly rows: number;
  readonly chars: string[];
  readonly light: Float32Array;
  // 1 where the cell uses the scene's tint instead of the neutral ink.
  readonly tinted: Uint8Array;
  // Characters placed freely, outside the cells.
  readonly glyphs: Glyph[] = [];
  // Seconds of scene time; runs faster while the agent works.
  time = 0;

  constructor(readonly width: number, readonly height: number, readonly cellWidth: number) {
    this.columns = Math.ceil(width / cellWidth);
    this.rows = Math.ceil(height / CELL_HEIGHT);
    const size = this.columns * this.rows;
    this.chars = new Array<string>(size).fill(" ");
    this.light = new Float32Array(size);
    this.tinted = new Uint8Array(size);
  }

  clear(): void {
    this.chars.fill(" ");
    this.light.fill(0);
    this.tinted.fill(0);
    this.glyphs.length = 0;
  }

  centerX(column: number): number { return (column + .5) * this.cellWidth; }
  centerY(row: number): number { return (row + .5) * CELL_HEIGHT; }

  private index(column: number, row: number): number {
    const x = Math.floor(column), y = Math.floor(row);
    return x < 0 || y < 0 || x >= this.columns || y >= this.rows ? -1 : y * this.columns + x;
  }

  // The brighter character wins a contested cell.
  put(column: number, row: number, char: string, light: number, tint = false): void {
    const i = this.index(column, row);
    if (i < 0 || char === " " || light < this.light[i]) return;
    this.set(i, char, light, tint);
  }

  replace(column: number, row: number, char: string, light: number, tint = false): void {
    const i = this.index(column, row);
    if (i >= 0) this.set(i, char, light, tint);
  }

  wipe(column: number, row: number): void { this.replace(column, row, " ", 0); }

  set(index: number, char: string, light: number, tint: boolean): void {
    this.chars[index] = char;
    this.light[index] = light;
    this.tinted[index] = tint ? 1 : 0;
  }

  // Shades every cell from its centre point. `opaque` hides what was drawn there before.
  shade(lightAt: (x: number, y: number, column: number, row: number) => number, tint = false): void {
    for (let row = 0; row < this.rows; row++) for (let column = 0; column < this.columns; column++) {
      const light = lightAt(this.centerX(column), this.centerY(row), column, row);
      if (light > .045) this.put(column, row, shadeChar(light), light, tint);
    }
  }

  // Visits the cells of a disc; u and v run from -1 to 1 across it.
  disc(cx: number, cy: number, radius: number, visit: (u: number, v: number, column: number, row: number) => void): void {
    const lastRow = Math.min(this.rows - 1, Math.floor((cy + radius) / CELL_HEIGHT));
    const lastColumn = Math.min(this.columns - 1, Math.floor((cx + radius) / this.cellWidth));
    for (let row = Math.max(0, Math.floor((cy - radius) / CELL_HEIGHT)); row <= lastRow; row++) {
      for (let column = Math.max(0, Math.floor((cx - radius) / this.cellWidth)); column <= lastColumn; column++) {
        const u = (this.centerX(column) - cx) / radius, v = (this.centerY(row) - cy) / radius;
        if (u * u + v * v <= 1) visit(u, v, column, row);
      }
    }
  }

  // One star per `cellsPerStar` cells, down to `lastRow`, each twinkling at its own pace.
  stars(cellsPerStar: number, lastRow = this.rows, strength = .5): void {
    const count = Math.round(this.columns * this.rows / cellsPerStar);
    for (let i = 0; i < count; i++) {
      const twinkle = .5 + .5 * Math.sin(this.time * (.5 + hash(i, 3) * 1.4) + i);
      const light = (.2 + .8 * hash(i, 4) * twinkle) * strength;
      this.put(hash(i, 1) * this.columns, hash(i, 2) * lastRow, light > .36 ? "+" : ".", light);
    }
  }
}

// Prepares a scene for a grid (again after every resize) and returns the function that draws one frame.
export type SceneFactory = (grid: AsciiGrid) => () => void;
