// Turns a character into the solids the shader draws, finds how to fit it into the picture, and moves it over time.
import type { BotCharacter, BodyShape } from "@/lib/bot-character";

export const MAX_SOLIDS = 40;
export const NUMBERS_PER_SOLID = 16;

export const COLOR = { body: 0, second: 1, accent: 2, nose: 3, eyes: 4, cheek: 5, stem: 6 } as const;
type Triple = readonly [number, number, number];

/** blob: a ball that `n` squares off (2 is round, 6 almost a box, below 2 pointed); size is its half extents.
 *  cone: upright with round ends; size is radius below, radius above, height; `n` flattens it from front to back.
 *  arc: a ring facing the viewer; size is its radius, its thickness, and 1 for only the upper half. */
interface Solid {
  kind: "blob" | "cone" | "arc";
  at: Triple; size: Triple; n: number; rotate: Triple;
  /** How softly it melts into what came before. */
  melt: number;
  color: number; mirror: boolean; taper: number; gloss: number;
}

export interface CharacterModel {
  solids: Solid[];
  /** The first so many solids carry the face. */
  base: number;
  mouthY: number;
  scale: number; offsetX: number; offsetY: number;
}

// Where things sit on each shape, as shares of its half width and height.
interface Anchors { ear: readonly [number, number]; top: number; side: number; foot: number }
const PLAIN: Anchors = { ear: [0.68, 0.7], top: 0.92, side: 1, foot: 0.93 };
const ANCHORS: Partial<Record<BodyShape, Anchors>> = {
  dome: { ...PLAIN, ear: [0.72, 0.74] }, box: { ...PLAIN, ear: [0.74, 0.8], top: 0.95 }, pill: { ...PLAIN, ear: [0.62, 0.78] }, egg: { ...PLAIN, ear: [0.5, 0.74] },
  drop: { ear: [0.42, 0.45], top: 1.02, side: 0.88, foot: 0.96 }, ghost: { ear: [0.5, 0.82], top: 0.98, side: 0.84, foot: 1.04 }, cloud: { ear: [0.42, 0.66], top: 0.6, side: 0.95, foot: 0.62 },
  star: { ear: [0.3, 0.42], top: 0.92, side: 0.6, foot: 0.72 }, heart: { ear: [0.6, 0.66], top: 0.4, side: 0.86, foot: 0.62 }, diamond: { ear: [0.36, 0.5], top: 0.9, side: 0.78, foot: 0.74 },
};

/** Where a round body's surface lies towards the viewer, for things put on it. */
function front({ body }: BotCharacter, x: number, y: number): number {
  const { shape, width, height, depth } = body;
  if (shape === "star") return depth * 0.5;
  if (shape === "heart") return depth * 0.62;
  const reach = shape === "cloud" ? 0.66 : 1;
  const share = (x / width / reach) ** 2 + (y / height / reach) ** 2;
  return depth * (shape === "cloud" ? 0.86 : shape === "diamond" ? 0.9 : 1) * Math.sqrt(Math.max(0.12, 1 - share));
}

const radians = (degrees: number) => degrees * Math.PI / 180;

function squareness(shape: BodyShape, roundness: number): number {
  if (shape === "box") return 2.3 + (1 - roundness) * 5.5;
  if (shape === "diamond") return 1.15 + roundness * 0.45;
  return shape === "dome" || shape === "pill" ? 2.6 : 2.1;
}

export function characterModel(character: BotCharacter): CharacterModel {
  const { body, ears, top, nose, extras, parts, eyes } = character;
  const { shape, width: w, height: h, depth: d } = body;
  const solids: Solid[] = [];
  const add = (kind: Solid["kind"], at: Triple, size: Triple, more: Partial<Omit<Solid, "kind" | "at" | "size">> = {}) =>
    solids.push({ kind, at, size, n: kind === "cone" ? 1 : 2.2, rotate: [0, 0, 0], melt: 0, color: COLOR.body, mirror: false, taper: 0, gloss: 0, ...more });
  const has = (extra: BotCharacter["extras"][number]) => extras.includes(extra);
  const anchor = ANCHORS[shape] ?? PLAIN;

  if (shape === "star") {
    add("blob", [0, 0, 0], [w * 0.52, h * 0.52, d * 0.52]);
    for (let i = 0; i < 5; i += 1) add("cone", [0, 0, 0], [0.4 * w, 0.17 * w, 0.8 * (w + h) / 2], { n: 0.8 * d, rotate: [0, 0, i * Math.PI * 0.4], melt: 0.1 });
  } else if (shape === "heart") {
    const [x, y] = [0.44 * w, 0.95 * h];
    // The middle one keeps the two halves from meeting in a groove.
    add("blob", [0, -0.06 * h, 0], [0.62 * w, 0.5 * h, 0.6 * d]);
    add("cone", [0, -0.72 * h, 0], [0.2 * w, 0.54 * w, Math.hypot(x, y)], { n: 0.95 * d, rotate: [0, 0, Math.atan2(x, y)], melt: 0.16, mirror: true });
  } else if (shape === "cloud") {
    add("blob", [0, -0.12 * h, 0], [w * 0.62, h * 0.6, d * 0.84]);
    add("blob", [0.62 * w, -0.2 * h, 0], [0.42 * w, 0.42 * h, 0.55 * d], { melt: 0.1, mirror: true, n: 2 });
    add("blob", [0.31 * w, 0.3 * h, 0], [0.44 * w, 0.44 * h, 0.62 * d], { melt: 0.1, mirror: true, n: 2 });
  } else if (shape === "ghost") {
    add("blob", [0, 0.05 * h, 0], [w * 0.82, h, d], { n: 2.7, taper: 0.12 });
    for (const x of [-0.52, 0, 0.52]) add("blob", [x * w, -0.86 * h, 0], [0.3 * w, 0.26 * h, 0.5 * d], { melt: 0.16 });
  } else if (shape === "drop") {
    add("blob", [0, -0.22 * h, 0], [w * 0.9, h * 0.8, d], { n: 2.05 });
    add("cone", [0, 0.1 * h, 0], [0.6 * w, 0.09, 0.96 * h], { n: 0.95 * d / w, melt: 0.32 });
  } else {
    add("blob", [0, 0, 0], [w, h, d], { n: squareness(shape, body.roundness), taper: shape === "dome" ? 0.12 : shape === "egg" ? 0.2 : 0 });
  }

  for (const part of parts) {
    const rotate: Triple = [0, 0, radians(part.angle)];
    if (part.shape === "drop") add("cone", [part.x, part.y - part.height * 0.5, part.z], [part.width * 0.8, part.width * 0.15, part.height * 1.1], { rotate });
    else add("blob", [part.x, part.y, part.z], [part.width, part.height, part.depth], { rotate, n: part.shape === "diamond" ? 1.25 : part.shape === "box" ? 3 : 2 });
  }

  const middle = eyes.y - 0.27;
  if (has("visor")) add("blob", [0, eyes.y - 0.06, front(character, 0, eyes.y) - 0.12], [w * 0.76, 0.4, 0.2], { n: 3.4, melt: 0.02, color: COLOR.nose, gloss: 0.35 });
  if (has("muzzle")) add("blob", [0, middle - 0.1, front(character, 0, middle) - 0.1], [0.42, 0.3, 0.27], { n: 2.3, melt: 0.05, color: COLOR.second });
  const base = solids.length;

  const [earX, earY] = [w * anchor.ear[0], h * anchor.ear[1]];
  const pair = { mirror: true };
  if (ears === "round") {
    add("blob", [earX + 0.05, earY + 0.03, -0.05], [0.34, 0.34, 0.2], { ...pair, melt: 0.06 });
    add("blob", [earX + 0.06, earY + 0.03, 0.1], [0.2, 0.2, 0.1], { ...pair, melt: 0.02, color: COLOR.second });
  } else if (ears === "cat") {
    add("cone", [earX - 0.08, earY - 0.06, -0.05], [0.36, 0.07, 0.56], { ...pair, n: 0.55, rotate: [0, 0, 0.42], melt: 0.08 });
    add("cone", [earX - 0.08, earY - 0.02, 0.1], [0.2, 0.045, 0.42], { ...pair, n: 0.5, rotate: [0, 0, 0.42], melt: 0.02, color: COLOR.second });
  } else if (ears === "bunny") {
    add("blob", [earX * 0.58, earY + 0.6, -0.1], [0.21, 0.66, 0.16], { ...pair, n: 2.3, rotate: [0, 0, 0.16], melt: 0.07 });
    add("blob", [earX * 0.58, earY + 0.61, 0.02], [0.11, 0.48, 0.08], { ...pair, n: 2.3, rotate: [0, 0, 0.16], melt: 0.02, color: COLOR.second });
  } else if (ears === "floppy") {
    add("blob", [w * anchor.side * 0.98, h * 0.3, 0.05], [0.24, 0.52, 0.3], { ...pair, n: 2.4, rotate: [0, 0, -0.22], melt: 0.03, color: COLOR.accent, taper: 0.25 });
  }

  const topY = h * anchor.top;
  const accent = { color: COLOR.accent };
  if (top === "horns") add("cone", [earX * 0.72, earY + 0.06, 0], [0.17, 0.04, 0.46], { ...pair, ...accent, rotate: [0, 0, 0.35], melt: 0.03 });
  else if (top === "unicorn") add("cone", [0, topY - 0.08, 0.28], [0.17, 0.03, 0.72], { ...accent, rotate: [-0.25, 0, 0], melt: 0.03, gloss: 0.3 });
  else if (top === "antenna") {
    add("cone", [0, topY, 0], [0.055, 0.05, 0.36], { melt: 0.04, color: COLOR.stem });
    add("blob", [0, topY + 0.46, 0], [0.17, 0.17, 0.17], { ...accent, n: 2, gloss: 0.6 });
  } else if (top === "sprout") {
    add("cone", [0, topY, 0], [0.05, 0.045, 0.3], { ...accent, melt: 0.05 });
    add("blob", [0.2, topY + 0.42, 0], [0.25, 0.12, 0.09], { ...accent, ...pair, n: 1.9, rotate: [0, 0, -0.45], melt: 0.04 });
  } else if (top === "tuft") {
    add("blob", [0, topY + 0.1, 0.05], [0.13, 0.26, 0.13], { melt: 0.08 });
    add("blob", [0.17, topY + 0.06, 0.05], [0.1, 0.2, 0.1], { ...pair, rotate: [0, 0, 0.5], melt: 0.08 });
  }

  if (has("petals")) for (let i = 0; i < 10; i += 1) {
    const angle = i / 10 * Math.PI * 2;
    add("blob", [Math.cos(angle) * w * 1.06 * anchor.side, Math.sin(angle) * h * 1.06 * anchor.side, -0.2], [0.36, 0.36, 0.2], { ...accent, melt: i === 0 ? 0 : 0.02 });
  }
  const noseZ = front(character, 0, middle) + (has("muzzle") ? 0.1 : -0.02);
  if (nose === "button") add("blob", [0, middle + 0.02, noseZ], [0.13, 0.095, 0.1], { n: 2.3, color: COLOR.nose, gloss: 0.8 });
  else if (nose === "big") add("blob", [0, middle, noseZ + 0.03], [0.2, 0.29, 0.17], { n: 2.4, color: COLOR.nose, gloss: 0.5 });
  else if (nose === "beak") add("blob", [0, middle, noseZ + 0.03], [0.24, 0.15, 0.26], { ...accent, n: 1.7, melt: 0.01 });
  if (has("feet")) add("blob", [w * 0.42, -h * anchor.foot, 0.12], [0.3, 0.2, 0.34], { ...pair, n: 2.4, melt: 0.04 });
  if (has("arms")) add("blob", [w * anchor.side * 1.02, -0.26, 0.1], [0.17, 0.34, 0.2], { ...pair, rotate: [0, 0, -0.55], melt: 0.06 });
  if (has("headphones")) {
    add("arc", [0, 0.08, 0], [Math.max(w * anchor.side, h * anchor.top) * 1.05, 0.08, 1], { ...accent, gloss: 0.4 });
    add("blob", [Math.max(w * anchor.side, h * anchor.top) * 1.04, 0, 0], [0.17, 0.36, 0.32], { ...accent, ...pair, n: 2.8, gloss: 0.4 });
  }
  if (has("glasses")) {
    const z = front(character, eyes.gap, eyes.y) + 0.1;
    const radius = Math.max(0.2, Math.min(eyes.gap - 0.05, 0.27));
    add("arc", [eyes.gap, eyes.y, z], [radius, 0.035, 0], { ...pair, color: COLOR.nose, gloss: 0.8 });
    const bridge = Math.max(0.02, eyes.gap - radius);
    add("cone", [-bridge, eyes.y + 0.05, z + 0.02], [0.032, 0.032, bridge * 2], { rotate: [0, 0, Math.PI / 2], color: COLOR.nose, gloss: 0.8 });
  }
  const mouthY = (nose !== "none" || has("muzzle") ? middle - 0.17 : eyes.y - 0.3) + character.mouth.y;
  return { solids, base, mouthY, ...fit(solids) };
}

/** Half the width of the picture. */
export const FRAME = 1.7;

function fit(solids: readonly Solid[]): Pick<CharacterModel, "scale" | "offsetX" | "offsetY"> {
  let [left, bottom, right, top] = [Infinity, Infinity, -Infinity, -Infinity];
  const cover = (x: number, y: number, rx: number, ry: number) => {
    left = Math.min(left, x - rx); right = Math.max(right, x + rx); bottom = Math.min(bottom, y - ry); top = Math.max(top, y + ry);
  };
  for (const { kind, at: [x, y], size: [a, b, c], rotate, mirror, taper } of solids) for (const side of mirror ? [1, -1] : [1]) {
    const [sin, cos] = [Math.sin(rotate[2]), Math.cos(rotate[2])];
    if (kind === "cone") { cover(x * side, y, a, a); cover((x + sin * c) * side, y + cos * c, b, b); }
    else if (kind === "arc") cover(x * side, c > 0 ? y + (a + b) / 2 : y, a + b, c > 0 ? (a + b) / 2 : a + b);
    else cover(x * side, y, Math.hypot(a * cos, b * sin) * (1 + taper * 0.4), Math.hypot(a * sin, b * cos));
  }
  const room = FRAME * 2 * 0.93;
  const scale = Math.min(1.5, room / (right - left), room / (top - bottom));
  return { scale, offsetX: 0 - (left + right) / 2 * scale, offsetY: 0 - (bottom + top) / 2 * scale };
}

const KINDS = { blob: 0, cone: 1, arc: 2 } as const;

export function packSolids({ solids }: CharacterModel): Float32Array {
  const packed = new Float32Array(MAX_SOLIDS * NUMBERS_PER_SOLID);
  solids.slice(0, MAX_SOLIDS).forEach((solid, index) => packed.set([
    KINDS[solid.kind], ...solid.at, ...solid.size, solid.n, ...solid.rotate, solid.melt, solid.color, solid.mirror ? 1 : 0, solid.taper, solid.gloss,
  ], index * NUMBERS_PER_SOLID));
  return packed;
}

/** What moves: angles in radians on top of the character's own, where it looks (-1 to 1), how open its eyes are. */
export interface CharacterPose { turn: number; tilt: number; lift: number; stretch: number; lookX: number; lookY: number; open: number }
export const STILL: CharacterPose = { turn: 0, tilt: 0, lift: 0, stretch: 1, lookX: 0, lookY: 0, open: 1 };

const BLINK_MS = 210;
const BLINK_EVERY_MS = 3600;
const GLANCE_EVERY_MS = 2800;
const GLANCE_MS = 420;

// A fixed "random" number for a slot of time, so the pose depends on nothing but the clock.
const chance = (slot: number, salt: number) => {
  const value = Math.sin(slot * 127.1 + salt * 311.7) * 43758.5453;
  return value - Math.floor(value);
};
const glance = (slot: number): readonly [number, number] => slot < 1 || chance(slot, 1) < 0.35 ? [0, 0] : [chance(slot, 2) * 2 - 1, chance(slot, 3) * 1.2 - 0.5];

/** The idle pose `ms` after the character started moving; at 0 it stands still. */
export function idlePose(ms: number): CharacterPose {
  const slot = Math.floor(ms / GLANCE_EVERY_MS);
  const progress = Math.min(1, (ms - slot * GLANCE_EVERY_MS) / GLANCE_MS);
  const eased = progress * progress * (3 - 2 * progress);
  const [from, to] = [glance(slot - 1), glance(slot)];
  const [lookX, lookY] = [from[0] + (to[0] - from[0]) * eased, from[1] + (to[1] - from[1]) * eased];
  const blinkSlot = Math.floor(ms / BLINK_EVERY_MS);
  const sinceBlink = ms - blinkSlot * BLINK_EVERY_MS - 900 - chance(blinkSlot, 4) * 2200;
  const closing = sinceBlink > 0 && sinceBlink < BLINK_MS ? Math.sin(sinceBlink / BLINK_MS * Math.PI) : 0;
  const breath = Math.sin(ms / 1000 * 1.9);
  // The head follows the eyes.
  return { turn: lookX * 0.24 + Math.sin(ms / 1000 * 0.8) * 0.05, tilt: lookY * 0.1, lift: breath * 0.012, stretch: 1 + breath * 0.012, lookX, lookY, open: 1 - closing };
}
