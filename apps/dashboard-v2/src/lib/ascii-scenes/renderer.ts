import type { ChatBackgroundScene } from "@/lib/chat-background";
import { AsciiGrid, CELL_HEIGHT, clamp, mix, smooth, type SceneFactory } from "./grid";
import { aurora, mistyMountains, nightSea, silk } from "./nature";
import { celestialSphere, skyFace, starWheel, uranus } from "./sky";
import { blackHole, ringedPlanet } from "./space";
import { wig } from "./wig";
import { t } from "@amadeus/chat-core/i18n";

const INK = "222,222,226";
const SCENES: Record<ChatBackgroundScene, { create: SceneFactory; tint?: string }> = {
  wig: { create: wig },
  "sky-face": { create: skyFace, tint: "178,226,240" },
  uranus: { create: uranus, tint: "158,218,228" },
  "star-wheel": { create: starWheel },
  "celestial-sphere": { create: celestialSphere, tint: "226,196,140" },
  "black-hole": { create: blackHole, tint: "255,190,125" },
  "ringed-planet": { create: ringedPlanet },
  "night-sea": { create: nightSea },
  "misty-mountains": { create: mistyMountains },
  aurora: { create: aurora, tint: "127,217,196" },
  silk: { create: silk },
};

// A canvas font list must name a real monospace face: WebKit and Chrome do not resolve ui-monospace there, and a
// proportional fallback breaks the columns.
const FONT = '12px Menlo, Consolas, "DejaVu Sans Mono", monospace';
const LEVELS = 12;
// How much of the light is left behind the transcript.
const BEHIND_TEXT = .38;
// Scenes start past their first seconds, where stars and flakes are already spread out.
const START_TIME = 12;

export interface TextColumn { left: number; width: number }

export class AsciiRenderer {
  private readonly context: CanvasRenderingContext2D;
  private grid: AsciiGrid | null = null;
  private drawScene: () => void = () => {};
  private levels = new Uint8Array(0);
  private dimming = new Float32Array(0);
  private inks: string[][] = [];
  private brightness = .6;
  private column: TextColumn | null = null;
  // 0 = full light, 1 = dimmed behind the text; eases between the start screen and a conversation.
  private dimmed = 0;
  private energy = 0;
  private time = START_TIME;

  constructor(private readonly canvas: HTMLCanvasElement, private readonly scene: ChatBackgroundScene) {
    const context = canvas.getContext("2d");
    if (!context) throw new Error(t("Canvas çizimi kullanılamıyor."));
    this.context = context;
    this.setBrightness(this.brightness);
  }

  // `zoom` below 1 draws the same scene smaller, for the previews in settings.
  resize(width: number, height: number, zoom = 1): void {
    const ratio = Math.min(2, window.devicePixelRatio || 1);
    this.canvas.width = Math.round(width * ratio);
    this.canvas.height = Math.round(height * ratio);
    this.context.setTransform(ratio * zoom, 0, 0, ratio * zoom, 0, 0);
    this.context.font = FONT;
    this.context.textBaseline = "middle";
    const cellWidth = this.context.measureText("0".repeat(100)).width / 100;
    this.grid = new AsciiGrid(width / zoom, height / zoom, cellWidth);
    this.levels = new Uint8Array(this.grid.columns * this.grid.rows);
    this.drawScene = SCENES[this.scene].create(this.grid);
    this.updateDimming();
  }

  setBrightness(brightness: number): void {
    this.brightness = brightness;
    const shades = (rgb: string, gain: number) => Array.from({ length: LEVELS + 1 },
      (_, level) => `rgba(${rgb},${Math.min(1, level / LEVELS * brightness * gain).toFixed(3)})`);
    this.inks = [shades(INK, 1), shades(SCENES[this.scene].tint ?? INK, 1.25)];
  }

  setTextColumn(column: TextColumn | null): void {
    this.column = column;
    this.updateDimming();
  }

  settle(dimmed: boolean): void {
    this.dimmed = dimmed ? 1 : 0;
    this.updateDimming();
  }

  // Moves the scene on by `seconds` and paints it.
  render(seconds: number, state: { working: boolean; dimmed: boolean }): void {
    this.energy += (Number(state.working) - this.energy) * .06;
    this.time += seconds * (1 + this.energy * 1.5);
    const target = Number(state.dimmed);
    if (this.dimmed !== target) {
      this.dimmed = Math.abs(target - this.dimmed) < .005 ? target : mix(this.dimmed, target, .1);
      this.updateDimming();
    }
    const { grid } = this;
    if (!grid) return;
    grid.time = this.time;
    grid.clear();
    this.drawScene();
    this.paint(grid);
  }

  private updateDimming(): void {
    const { grid, column } = this;
    if (!grid) return;
    this.dimming = new Float32Array(grid.columns).fill(1);
    if (!column) return;
    const middle = column.left + column.width / 2, half = column.width / 2;
    for (let i = 0; i < grid.columns; i++) {
      const behind = mix(BEHIND_TEXT, 1, smooth(half - 20, half + 50, Math.abs(grid.centerX(i) - middle)));
      this.dimming[i] = mix(1, behind, this.dimmed);
    }
  }

  // Each row is painted once per light level, as one string: far fewer canvas calls than a call per character.
  private paint(grid: AsciiGrid): void {
    const { context, levels } = this, { columns, rows } = grid;
    context.clearRect(0, 0, grid.width, grid.height);
    for (let row = 0; row < rows; row++) {
      const start = row * columns, used = [0, 0];
      for (let column = 0; column < columns; column++) {
        const i = start + column;
        const level = grid.chars[i] === " " ? 0 : Math.round(clamp(grid.light[i] * this.dimming[column]) * LEVELS);
        levels[i] = level;
        if (level) used[grid.tinted[i]] |= 1 << level;
      }
      for (let tint = 0; tint < 2; tint++) for (let level = 1; level <= LEVELS; level++) {
        if (!(used[tint] >> level & 1)) continue;
        let line = "", first = -1;
        for (let column = 0; column < columns; column++) {
          const i = start + column, visible = levels[i] === level && grid.tinted[i] === tint;
          if (visible && first < 0) first = column;
          if (first >= 0) line += visible ? grid.chars[i] : " ";
        }
        context.fillStyle = this.inks[tint][level];
        context.fillText(line.trimEnd(), first * grid.cellWidth, (row + .5) * CELL_HEIGHT);
      }
    }
    for (const { x, y, char, light } of grid.glyphs) {
      const column = clamp(Math.floor(x / grid.cellWidth), 0, columns - 1), row = clamp(Math.floor(y / CELL_HEIGHT), 0, rows - 1);
      if (grid.light[row * columns + column] > .05) continue;
      context.fillStyle = `rgba(${INK},${(light * this.brightness * this.dimming[column]).toFixed(3)})`;
      context.fillText(char, x, y);
    }
  }
}
