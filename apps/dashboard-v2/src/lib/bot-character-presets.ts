import { CHARACTER_SCHEMA, EARS, EXTRAS, parseCharacter, TOPS, type BodyShape, type BotCharacter, type Ears, type Extra, type EyeStyle, type Mouth, type Nose, type Top } from "@/lib/bot-character";
import { t } from "@amadeus/chat-core/i18n";

export const CHARACTER_COLORS = ["#f6eef8", "#ffd3a1", "#a3674a", "#ff5470", "#ff9460", "#ffc531", "#a9d84f", "#46c486", "#48c4bb", "#4fb0f5", "#6f7ff2", "#9a6cf0", "#ff8fc0", "#5a5f86"] as const;

export const SHAPE_LABELS: Record<BodyShape, string> = {
  ball: "Top", dome: t("Kubbe"), box: t("Kutu"), pill: t("Kapsül"), egg: t("Yumurta"), drop: t("Damla"), ghost: t("Hayalet"), cloud: t("Bulut"), star: t("Yıldız"), heart: t("Kalp"), diamond: t("Elmas"),
};
export const EAR_LABELS: Record<Ears, string> = { none: t("Yok"), round: t("Yuvarlak"), cat: t("Kedi"), bunny: t("Tavşan"), floppy: t("Sarkık") };
export const TOP_LABELS: Record<Top, string> = { none: t("Yok"), horns: t("Boynuz"), unicorn: t("Tek boynuz"), antenna: t("Anten"), sprout: t("Filiz"), tuft: t("Perçem") };
export const EYE_LABELS: Record<EyeStyle, string> = { bead: t("Boncuk"), big: t("Kocaman"), laugh: t("Gülen"), sleepy: t("Uykulu"), wink: t("Göz kırpan") };
export const NOSE_LABELS: Record<Nose, string> = { none: t("Yok"), button: t("Düğme"), big: t("Koca burun"), beak: t("Gaga") };
export const MOUTH_LABELS: Record<Mouth, string> = { none: t("Yok"), smile: t("Gülümseyen"), cat: t("Kedi"), laugh: t("Kahkaha"), flat: t("Düz"), sad: t("Üzgün"), open: t("Şaşkın") };
export const EXTRA_LABELS: Record<Extra, string> = {
  cheeks: t("Yanaklar"), muzzle: t("Ağız çevresi"), belly: t("Göbek"), arms: t("Kollar"), feet: t("Ayaklar"), glasses: t("Gözlük"), headphones: t("Kulaklık"), petals: t("Yapraklar"), visor: t("Robot ekranı"),
};

type Size = Omit<BotCharacter["body"], "shape">;
/** Sizes that suit a shape, and how high its eyes sit; picking a shape in the studio starts from these. */
export const SHAPE_SIZES: Record<BodyShape, Size & { eyesY: number }> = {
  ball: { width: 1, height: 0.95, depth: 0.86, roundness: 0.8, eyesY: 0.1 },
  dome: { width: 1.02, height: 0.9, depth: 0.84, roundness: 0.8, eyesY: 0.1 },
  box: { width: 0.98, height: 0.9, depth: 0.8, roundness: 0.75, eyesY: 0.1 },
  pill: { width: 0.8, height: 1.08, depth: 0.76, roundness: 0.8, eyesY: 0.26 },
  egg: { width: 0.9, height: 1.04, depth: 0.86, roundness: 0.8, eyesY: 0.08 },
  drop: { width: 1, height: 1, depth: 0.86, roundness: 0.8, eyesY: -0.12 },
  ghost: { width: 1, height: 1, depth: 0.86, roundness: 0.8, eyesY: 0.3 },
  cloud: { width: 1.15, height: 1.1, depth: 0.86, roundness: 0.8, eyesY: 0.06 },
  star: { width: 1.1, height: 1.1, depth: 0.8, roundness: 0.8, eyesY: 0.1 },
  heart: { width: 1.05, height: 1, depth: 0.86, roundness: 0.8, eyesY: 0.14 },
  diamond: { width: 1.1, height: 1.15, depth: 0.95, roundness: 0.8, eyesY: 0.08 },
};
export const EYE_SIZES: Record<EyeStyle, { width: number; height: number; gap: number }> = {
  bead: { width: 0.085, height: 0.15, gap: 0.3 }, big: { width: 0.2, height: 0.2, gap: 0.27 }, laugh: { width: 0.1, height: 0.16, gap: 0.3 }, sleepy: { width: 0.1, height: 0.15, gap: 0.3 }, wink: { width: 0.09, height: 0.15, gap: 0.3 },
};

const luminance = (hex: string) => [0.299, 0.587, 0.114].reduce((sum, share, index) => sum + share * parseInt(hex.slice(index * 2 + 1, index * 2 + 3), 16), 0);
/** Dark eyes on a light body, light ones on a dark body. */
export const readableEyeColor = (body: string) => luminance(body) < 70 ? "#f6eef8" : "#2c1a24";

interface Look {
  ears?: Ears; top?: Top; eyes?: Partial<BotCharacter["eyes"]>; nose?: Nose; mouth?: Mouth; mouthSize?: number; mouthY?: number; extras?: Extra[];
  second?: string; accent?: string; noseColor?: string;
}

function make(name: string, shape: BodyShape, body: string, look: Look = {}): BotCharacter {
  const { eyesY, ...size } = SHAPE_SIZES[shape];
  const style = look.eyes?.style ?? "bead";
  return parseCharacter({
    schema: CHARACTER_SCHEMA, schemaVersion: 1, name, body: { shape, ...size }, ears: look.ears, top: look.top, nose: look.nose,
    eyes: { y: eyesY, ...EYE_SIZES[style], ...look.eyes }, mouth: { style: look.mouth ?? "smile", size: look.mouthSize, y: look.mouthY }, extras: look.extras,
    colors: { body, second: look.second, accent: look.accent, nose: look.noseColor, eyes: readableEyeColor(body) },
  })!;
}

export const CHARACTER_PRESETS: readonly BotCharacter[] = [
  make(t("Yıldız"), "star", "#ffc531", { eyes: { gap: 0.23, height: 0.13, width: 0.075 }, mouthSize: 0.13, extras: ["cheeks"] }),
  make(t("Fındık"), "dome", "#a3674a", { ears: "round", nose: "button", mouth: "cat", mouthSize: 0.13, extras: ["muzzle"], second: "#ffc58f" }),
  make(t("Mırnav"), "dome", "#ffb330", { ears: "cat", nose: "button", mouth: "cat", extras: ["cheeks"], second: "#ff8a7a", noseColor: "#ff5c8a" }),
  make("Robi", "box", "#48c4bb", { top: "antenna", mouth: "smile", eyes: { y: 0.12 }, extras: ["feet", "visor"], accent: "#ffbe3d" }),
  make("Boo", "ghost", "#f6eef8", { eyes: { style: "wink" }, mouth: "laugh", mouthSize: 0.22, extras: ["arms"] }),
  make(t("Pamuk"), "ball", "#f6eef8", { ears: "bunny", nose: "button", mouth: "cat", mouthSize: 0.12, extras: ["cheeks"], second: "#ff9fb6", noseColor: "#ff6f96" }),
  make(t("Vırak"), "dome", "#46c486", { eyes: { style: "big", gap: 0.4, y: 0.42, height: 0.24 }, mouthSize: 0.3, mouthY: -0.1, extras: ["belly"], second: "#fbe58a" }),
  make(t("Damla"), "drop", "#4fb0f5", { mouth: "laugh", extras: ["cheeks", "feet"] }),
  make(t("Papatya"), "ball", "#ffc531", { eyes: { style: "laugh" }, mouth: "laugh", mouthSize: 0.2, extras: ["cheeks", "petals"], accent: "#fff4ea" }),
  make(t("Zıpır"), "box", "#9a6cf0", { top: "horns", eyes: { style: "big", y: 0.2 }, mouth: "laugh", mouthSize: 0.24, extras: ["arms", "feet"], accent: "#ffe2b0" }),
  make(t("Karamel"), "dome", "#ffd3a1", { ears: "floppy", nose: "button", mouth: "laugh", mouthY: -0.04, extras: ["muzzle"], second: "#fff4e8", accent: "#9a5b3e" }),
  make("Tempo", "ball", "#ff9460", { top: "tuft", eyes: { height: 0.11, width: 0.07 }, extras: ["glasses", "headphones"], accent: "#5b6cf0" }),
  make(t("Penguş"), "egg", "#5a5f86", { eyes: { style: "big", y: 0.22, height: 0.18 }, nose: "beak", mouth: "none", extras: ["belly", "arms"], second: "#f8f2f8", accent: "#ffa53a" }),
  make(t("Filiz"), "ball", "#a9d84f", { top: "sprout", extras: ["cheeks", "feet"], accent: "#3f9f56" }),
  make(t("Bulut"), "cloud", "#a9c8ff", { eyes: { style: "sleepy" }, mouthSize: 0.12, extras: ["cheeks"] }),
  make(t("Kalp"), "heart", "#ff5470", { eyes: { gap: 0.26 }, extras: ["cheeks"] }),
];

/** A plain character that shows what one choice does. */
export function sample(change: Partial<Pick<BotCharacter, "ears" | "top" | "nose" | "extras">> & { shape?: BodyShape; eyes?: EyeStyle; mouth?: Mouth }): BotCharacter {
  const { shape = "ball", eyes = "bead", mouth = "none", ...rest } = change;
  return { ...make("", shape, "#b9b3c6", { eyes: { style: eyes }, mouth, accent: "#9a6cf0" }), ...rest };
}

export function randomCharacter(name: string, random: () => number = Math.random): BotCharacter {
  const pick = <T>(items: readonly T[]) => items[Math.floor(random() * items.length)]!;
  const maybe = (chance: number, extra: Extra): Extra[] => random() < chance ? [extra] : [];
  const shape = pick(Object.keys(SHAPE_SIZES) as BodyShape[]);
  const body = pick(CHARACTER_COLORS);
  const other = () => pick(CHARACTER_COLORS.filter((color) => color !== body));
  const ears = random() < 0.5 ? pick(EARS) : "none";
  const top = ears === "none" ? pick(TOPS) : "none";
  const nose: Nose = random() < 0.35 ? pick(["button", "button", "big", "beak"]) : "none";
  const extras = [...maybe(0.5, "cheeks"), ...(nose === "button" ? maybe(0.6, "muzzle") : []), ...maybe(0.2, "belly"), ...maybe(0.4, "feet"), ...maybe(0.3, "arms"), ...maybe(0.1, "glasses"), ...maybe(0.1, "headphones")];
  return make(name, shape, body, {
    ears, top, nose, extras: EXTRAS.filter((extra) => extras.includes(extra)), mouth: nose === "beak" ? "none" : pick(["smile", "smile", "cat", "laugh", "open", "flat"]),
    eyes: { style: random() < 0.5 ? "bead" : pick(["big", "laugh", "sleepy", "wink"]) }, second: random() < 0.6 ? "#ffe3cf" : other(), accent: other(),
  });
}
