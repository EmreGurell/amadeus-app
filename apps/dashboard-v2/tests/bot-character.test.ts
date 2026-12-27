import { describe, expect, it } from "vitest";
import { BODY_SHAPES, EARS, EXTRAS, EYE_STYLES, MOUTHS, NOSES, parseCharacter, TOPS, type BotCharacter } from "@/lib/bot-character";
import { characterModel, FRAME, idlePose, MAX_SOLIDS, packSolids, STILL } from "@/lib/bot-character-model";
import { CHARACTER_PRESETS, randomCharacter, readableEyeColor } from "@/lib/bot-character-presets";

const old = {
  schema: "bible-strong/avatar-definition", schemaVersion: 1, name: "Eski",
  body: {
    primary: { type: "sphere", width: 240, height: 240, depth: 240, roundness: 1 },
    nodes: [{ surface: { type: "sphere", width: 72, height: 72, depth: 72, roundness: 1 }, position: [120, 60, -12], rotation: [0, 0, 15] }],
  },
  colors: { body: "#FFFFFF", eyes: "#606060" },
  expressions: { neutral: { eyes: {
    left: { width: 24, height: 48, x: 0, y: -12, angle: 0 }, right: { width: 24, height: 48, x: 0, y: -12, angle: 0 }, spacing: 48,
  } } },
};

describe("parseCharacter", () => {
  it("reads back what it wrote", () => {
    for (const preset of CHARACTER_PRESETS) expect(parseCharacter(JSON.parse(JSON.stringify(preset)))).toEqual(preset);
  });

  it("converts a character made in the old studio", () => {
    const character = parseCharacter(old)!;
    expect(character).toMatchObject({ schema: "amadeus/avatar", name: "Eski", body: { shape: "ball", width: 1, height: 1, depth: 1 }, colors: { body: "#ffffff", eyes: "#606060" } });
    expect(character.eyes).toMatchObject({ style: "bead", width: 0.1, height: 0.2, gap: 0.2, y: 0.1 });
    expect(character.parts).toMatchObject([{ shape: "ball", x: 1, y: -0.5, z: -0.1, width: 0.3, angle: 15 }]);
    expect(parseCharacter(character)).toEqual(character);
  });

  it("refuses what is not a character", () => {
    for (const value of [null, 1, "x", [], {}, { schema: "amadeus/avatar", schemaVersion: 2 }, { schema: "other", schemaVersion: 1 }]) expect(parseCharacter(value)).toBeNull();
  });

  it("keeps values in range and lets nothing foreign through", () => {
    const character = parseCharacter({
      schema: "amadeus/avatar", schemaVersion: 1, name: "x".repeat(500), body: { shape: "<b>", width: 1e9, height: Number.NaN },
      extras: ["feet", "<b>", "feet"], colors: { body: "\"/><script>", eyes: "red" }, parts: Array.from({ length: 500 }, () => ({})), eyes: { gap: "1" },
    })!;
    expect(character.name).toHaveLength(60);
    expect(character.body).toMatchObject({ shape: "ball", width: 1.4, height: 0.94 });
    expect(character.extras).toEqual(["feet"]);
    expect(JSON.stringify(character)).not.toMatch(/script|<b>|"red"/);
    expect(characterModel(character).solids.length).toBeLessThanOrEqual(MAX_SOLIDS);
  });
});

describe("characterModel", () => {
  const base = CHARACTER_PRESETS[1]!;
  const variants: BotCharacter[] = [
    ...BODY_SHAPES.map((shape) => ({ ...base, body: { ...base.body, shape } })), ...EARS.map((ears) => ({ ...base, ears })), ...TOPS.map((top) => ({ ...base, top })),
    ...NOSES.map((nose) => ({ ...base, nose })), ...EXTRAS.map((extra) => ({ ...base, extras: [extra] })),
    ...EYE_STYLES.map((style) => ({ ...base, eyes: { ...base.eyes, style } })), ...MOUTHS.map((style) => ({ ...base, mouth: { ...base.mouth, style } })),
  ];

  it("gives the shader sound numbers for every choice, with a body to put the face on", () => {
    for (const character of variants) {
      const model = characterModel(character);
      expect(model.base).toBeGreaterThan(0);
      expect(packSolids(model).every(Number.isFinite)).toBe(true);
      expect(Number.isFinite(model.scale + model.offsetX + model.offsetY)).toBe(true);
    }
  });

  it("never needs more solids than the shader takes, even with everything on", () => {
    for (const shape of BODY_SHAPES) for (const top of TOPS) {
      const all: BotCharacter = { ...base, body: { ...base.body, shape }, ears: "round", top, extras: [...EXTRAS] };
      expect(characterModel(all).solids.length).toBeLessThanOrEqual(MAX_SOLIDS);
    }
  });

  it("fits long ears into the picture", () => {
    const plain = characterModel({ ...base, ears: "none" });
    const { scale, offsetY, solids } = characterModel({ ...base, ears: "bunny" });
    expect(scale).toBeLessThan(plain.scale);
    const tip = Math.max(...solids.map(({ at, size }) => at[1] + size[1]));
    expect(tip * scale + offsetY).toBeLessThanOrEqual(FRAME);
  });
});

it("makes random characters that are all valid", () => {
  for (let index = 0; index < 100; index += 1) {
    const character = randomCharacter("Rastgele");
    expect(parseCharacter(character)).toEqual(character);
  }
});

it("picks eyes that show on the body", () => {
  expect(readableEyeColor("#1a1a1a")).toBe("#f6eef8");
  expect(readableEyeColor("#ffc531")).toBe("#2c1a24");
});

describe("idlePose", () => {
  it("starts from the still pose, blinks and looks around", () => {
    expect(idlePose(0)).toEqual(STILL);
    const poses = Array.from({ length: 900 }, (_, index) => idlePose(index * 33));
    expect(Math.min(...poses.map((pose) => pose.open))).toBeLessThan(0.2);
    expect(poses.filter((pose) => pose.open === 1).length).toBeGreaterThan(700);
    expect(Math.max(...poses.map((pose) => Math.abs(pose.lookX)))).toBeGreaterThan(0.6);
  });
});
