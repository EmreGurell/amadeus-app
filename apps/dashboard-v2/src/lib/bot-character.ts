// A bot's character: a soft 3D figure put together from a body, a face and extras. This file owns the stored format;
// bot-character-model.ts turns it into solids and bot-character-gl.ts draws them. A body is about 1 in every direction
// from its middle; x goes right, y up, z towards the viewer.

export const CHARACTER_SCHEMA = "amadeus/avatar";
const LEGACY_SCHEMA = "bible-strong/avatar-definition";

export const BODY_SHAPES = ["ball", "dome", "box", "pill", "egg", "drop", "ghost", "cloud", "star", "heart", "diamond"] as const;
export const EARS = ["none", "round", "cat", "bunny", "floppy"] as const;
export const TOPS = ["none", "horns", "unicorn", "antenna", "sprout", "tuft"] as const;
export const EYE_STYLES = ["bead", "big", "laugh", "sleepy", "wink"] as const;
export const NOSES = ["none", "button", "big", "beak"] as const;
export const MOUTHS = ["none", "smile", "cat", "laugh", "flat", "sad", "open"] as const;
export const EXTRAS = ["cheeks", "muzzle", "belly", "arms", "feet", "glasses", "headphones", "petals", "visor"] as const;

export type BodyShape = typeof BODY_SHAPES[number];
export type Ears = typeof EARS[number];
export type Top = typeof TOPS[number];
export type EyeStyle = typeof EYE_STYLES[number];
export type Nose = typeof NOSES[number];
export type Mouth = typeof MOUTHS[number];
export type Extra = typeof EXTRAS[number];

/** A loose piece of a character made in the old studio; sizes are half extents, angles in degrees. */
export interface CharacterPart { shape: "ball" | "box" | "drop" | "diamond"; x: number; y: number; z: number; width: number; height: number; depth: number; angle: number }

export interface BotCharacter {
  schema: typeof CHARACTER_SCHEMA;
  schemaVersion: 1;
  name: string;
  body: { shape: BodyShape; width: number; height: number; depth: number; roundness: number };
  ears: Ears;
  top: Top;
  eyes: { style: EyeStyle; width: number; height: number; gap: number; y: number; tilt: number };
  nose: Nose;
  /** `y` moves the mouth from the place it has below the eyes. */
  mouth: { style: Mouth; size: number; y: number };
  extras: Extra[];
  parts: CharacterPart[];
  colors: { body: string; second: string; accent: string; nose: string; eyes: string };
  /** Which way it faces, in degrees: to the right and up. */
  view: { turn: number; tilt: number };
}

export const LIMITS = {
  width: [0.5, 1.4], height: [0.5, 1.4], depth: [0.35, 1.2], eyeWidth: [0.04, 0.24], eyeHeight: [0.05, 0.34], gap: [0.1, 0.6], eyeY: [-0.5, 0.6], tilt: [-35, 35],
  mouthSize: [0.08, 0.36], mouthY: [-0.35, 0.3], turn: [-60, 60], viewTilt: [-30, 30], part: [0.02, 1.4], place: [-1.6, 1.6],
} as const;
const MAX_PARTS = 12;
const MAX_NAME = 60;

type Range = readonly [number, number];
type Fields = Record<string, unknown>;

export function clamp(value: number, [low, high]: Range): number {
  return Math.min(high, Math.max(low, value));
}

function fields(value: unknown): Fields {
  return typeof value === "object" && value !== null && !Array.isArray(value) ? value as Fields : {};
}

function number(value: unknown, range: Range, fallback: number): number {
  return typeof value === "number" && Number.isFinite(value) ? clamp(value, range) : fallback;
}

function oneOf<T extends string>(value: unknown, options: readonly T[], fallback: T): T {
  return options.includes(value as T) ? value as T : fallback;
}

function color(value: unknown, fallback: string): string {
  return typeof value === "string" && /^#[0-9a-f]{6}$/i.test(value) ? value.toLowerCase() : fallback;
}

function readPart(value: unknown): CharacterPart {
  const part = fields(value);
  return {
    shape: oneOf(part.shape, ["ball", "box", "drop", "diamond"], "ball"), x: number(part.x, LIMITS.place, 0), y: number(part.y, LIMITS.place, 0), z: number(part.z, LIMITS.place, 0),
    width: number(part.width, LIMITS.part, 0.25), height: number(part.height, LIMITS.part, 0.25), depth: number(part.depth, LIMITS.part, 0.25), angle: number(part.angle, [-180, 180], 0),
  };
}

function readCharacter(source: Fields): BotCharacter {
  const [body, eyes, mouth, colors, view] = [source.body, source.eyes, source.mouth, source.colors, source.view].map(fields) as [Fields, Fields, Fields, Fields, Fields];
  return {
    schema: CHARACTER_SCHEMA,
    schemaVersion: 1,
    name: typeof source.name === "string" ? source.name.trim().slice(0, MAX_NAME) : "",
    body: {
      shape: oneOf(body.shape, BODY_SHAPES, "ball"), width: number(body.width, LIMITS.width, 1), height: number(body.height, LIMITS.height, 0.94),
      depth: number(body.depth, LIMITS.depth, 0.84), roundness: number(body.roundness, [0, 1], 0.8),
    },
    ears: oneOf(source.ears, EARS, "none"),
    top: oneOf(source.top, TOPS, "none"),
    eyes: {
      style: oneOf(eyes.style, EYE_STYLES, "bead"), width: number(eyes.width, LIMITS.eyeWidth, 0.085), height: number(eyes.height, LIMITS.eyeHeight, 0.15),
      gap: number(eyes.gap, LIMITS.gap, 0.3), y: number(eyes.y, LIMITS.eyeY, 0.1), tilt: number(eyes.tilt, LIMITS.tilt, 0),
    },
    nose: oneOf(source.nose, NOSES, "none"),
    mouth: { style: oneOf(mouth.style, MOUTHS, "none"), size: number(mouth.size, LIMITS.mouthSize, 0.15), y: number(mouth.y, LIMITS.mouthY, 0) },
    extras: EXTRAS.filter((extra) => Array.isArray(source.extras) && source.extras.includes(extra)),
    parts: Array.isArray(source.parts) ? source.parts.slice(0, MAX_PARTS).map(readPart) : [],
    colors: {
      body: color(colors.body, "#6f93e6"), second: color(colors.second, "#ffe3cf"), accent: color(colors.accent, "#ffb52e"),
      nose: color(colors.nose, "#3a2530"), eyes: color(colors.eyes, "#2c1a24"),
    },
    view: { turn: number(view.turn, LIMITS.turn, 9), tilt: number(view.tilt, LIMITS.viewTilt, 6) },
  };
}

// The old studio described solids too, in units of which a body is 240 wide.
const LEGACY_UNIT = 120;
const LEGACY_SHAPES: Record<string, CharacterPart["shape"]> = { sphere: "ball", capsule: "box", cube: "box", cone: "drop", diamond: "diamond" };

function legacySurface(value: unknown) {
  const surface = fields(value);
  const size = (raw: unknown) => number(raw, [4, 400], 240) / 2 / LEGACY_UNIT;
  return {
    shape: LEGACY_SHAPES[String(surface.type)] ?? "box", width: size(surface.width), height: size(surface.height), depth: size(surface.depth),
    roundness: surface.type === "capsule" ? 1 : number(surface.roundness, [0, 1], 0.5),
  };
}

function readLegacy(source: Fields): BotCharacter {
  const body = fields(source.body);
  const eyes = fields(fields(fields(source.expressions).neutral).eyes);
  const [left, right] = [fields(eyes.left), fields(eyes.right)];
  // Its two eyes could differ; here they are a pair, so each gets the mean.
  const mean = (field: string, fallback: number) => (number(left[field], [-200, 200], fallback) + number(right[field], [-200, 200], fallback)) / 2 / LEGACY_UNIT;
  const spread = number(eyes.spacing, [0, 200], 35) + number(right.x, [-200, 200], 0) - number(left.x, [-200, 200], 0);
  const parts = (Array.isArray(body.nodes) ? body.nodes : []).map((value) => {
    const node = fields(value);
    const [x, y, z] = (Array.isArray(node.position) ? node.position : []).map((at) => number(at, [-400, 400], 0) / LEGACY_UNIT);
    // Its y went down.
    return { ...legacySurface(node.surface), x, y: y === undefined ? undefined : 0 - y, z, angle: Array.isArray(node.rotation) ? node.rotation[2] : 0 };
  });
  const colors = fields(source.colors);
  return readCharacter({
    name: source.name, body: legacySurface(body.primary), parts, view: { turn: 0, tilt: 0 },
    eyes: { width: mean("width", 20) / 2, height: mean("height", 50) / 2, gap: spread / 2 / LEGACY_UNIT, y: 0 - mean("y", -7) },
    colors: { body: colors.body, second: colors.body, accent: colors.body, eyes: colors.eyes },
  });
}

/** Reads a stored or imported definition; null when it is not one. A character made in the old studio is converted. */
export function parseCharacter(value: unknown): BotCharacter | null {
  const source = fields(value);
  if (source.schemaVersion !== 1) return null;
  if (source.schema === CHARACTER_SCHEMA) return readCharacter(source);
  if (source.schema === LEGACY_SCHEMA && typeof source.body === "object" && source.body !== null) return readLegacy(source);
  return null;
}
