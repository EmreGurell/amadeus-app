import { useRef, useState, type KeyboardEvent, type PointerEvent, type ReactNode } from "react";
import { Shuffle } from "@/components/icons";
import { BotCharacterView } from "@/components/app/bot-character-view";
import { BODY_SHAPES, clamp, EARS, EXTRAS, EYE_STYLES, LIMITS, MOUTHS, NOSES, TOPS, type BodyShape, type BotCharacter, type EyeStyle, type Extra } from "@/lib/bot-character";
import {
  CHARACTER_COLORS, CHARACTER_PRESETS, EAR_LABELS, EXTRA_LABELS, EYE_LABELS, EYE_SIZES, MOUTH_LABELS, NOSE_LABELS, randomCharacter, readableEyeColor, sample, SHAPE_LABELS, SHAPE_SIZES, TOP_LABELS,
} from "@/lib/bot-character-presets";
import { t } from "@amadeus/chat-core/i18n";

const BUTTON = "inline-flex h-8 items-center gap-1.5 rounded-lg border border-[var(--customize-border)] px-3.5 text-[13px] font-semibold text-foreground hover:bg-[var(--settings-selected)] disabled:opacity-40";
const TILE = "flex items-center justify-center rounded-xl border border-[var(--customize-divider)] bg-[var(--customize-input)] outline-none hover:bg-[var(--settings-selected)] focus-visible:ring-1 focus-visible:ring-ring aria-checked:border-[var(--customize-accent)] aria-checked:bg-[var(--settings-selected)] aria-pressed:border-[var(--customize-accent)] aria-pressed:bg-[var(--settings-selected)]";

const TABS = [["body", t("Gövde")], ["face", t("Yüz")], ["parts", t("Parçalar")], ["colors", t("Renkler")]] as const;
type Tab = typeof TABS[number][0];

// Made once: a tile shows what its choice does on a plain character.
const samples = <T extends string>(options: readonly T[], show: (option: T) => BotCharacter) => Object.fromEntries(options.map((option) => [option, show(option)])) as Record<T, BotCharacter>;
const SAMPLES = {
  shape: samples(BODY_SHAPES, (shape) => sample({ shape })), ears: samples(EARS, (ears) => sample({ ears })), top: samples(TOPS, (top) => sample({ top })),
  eyes: samples(EYE_STYLES, (eyes) => sample({ eyes })), nose: samples(NOSES, (nose) => sample({ nose })), mouth: samples(MOUTHS, (mouth) => sample({ mouth })),
  extra: samples(EXTRAS, (extra) => sample({ extras: [extra] })),
};

function Group({ title, children }: { title: string; children: ReactNode }) {
  return <section aria-label={title} className="border-t border-[var(--customize-divider)] py-4 first:border-t-0 first:pt-0">
    <h3 className="mb-2.5 text-[13px] font-medium text-foreground">{title}</h3>
    {children}
  </section>;
}

function Tile({ label, picture, onClick, ...state }: { label: string; picture: BotCharacter; onClick: () => void; role?: "radio"; "aria-checked"?: boolean; "aria-pressed"?: boolean }) {
  return <button {...state} aria-label={label} className={`${TILE} w-[76px] flex-col gap-1 px-1 pb-1.5 pt-2`} onClick={onClick} type="button">
    <BotCharacterView character={picture} label="" size={46} />
    <span aria-hidden="true" className="max-w-full truncate text-[12px] leading-4 text-muted-foreground">{label}</span>
  </button>;
}

function Tiles<T extends string>({ label, options, labels, pictures, value, onChange }: {
  label: string; options: readonly T[]; labels: Record<T, string>; pictures: Record<T, BotCharacter>; value: T; onChange: (value: T) => void;
}) {
  return <div aria-label={label} className="flex flex-wrap gap-2" role="radiogroup">
    {options.map((option) => <Tile aria-checked={value === option} key={option} label={labels[option]} onClick={() => onChange(option)} picture={pictures[option]} role="radio" />)}
  </div>;
}

function Slider({ label, name = label, value, range, step = 0.01, onChange }: {
  label: string; name?: string; value: number; range: readonly [number, number]; step?: number; onChange: (value: number) => void;
}) {
  return <label className="grid grid-cols-[92px_minmax(0,1fr)] items-center gap-3 text-[13px] text-muted-foreground">
    <span>{label}</span>
    <input aria-label={name} className="w-full min-w-0 accent-foreground" max={range[1]} min={range[0]} step={step} type="range" value={value}
      onChange={(event) => onChange(event.currentTarget.valueAsNumber)} />
  </label>;
}

function ColorRow({ label, value, onChange }: { label: string; value: string; onChange: (value: string) => void }) {
  return <div className="grid grid-cols-[92px_minmax(0,1fr)] items-center gap-3">
    <span className="text-[13px] text-muted-foreground">{label}</span>
    <div className="flex flex-wrap items-center gap-1.5">
      <div aria-label={label} className="contents" role="radiogroup">
        {CHARACTER_COLORS.map((color) => <button aria-checked={value === color} aria-label={`${label} ${color}`} key={color} onClick={() => onChange(color)} role="radio"
          className="size-6 rounded-full border border-white/15 outline-offset-2 aria-checked:outline-2 aria-checked:outline-[var(--customize-accent)] focus-visible:outline-2 focus-visible:outline-ring"
          style={{ background: color }} type="button" />)}
      </div>
      <label className="relative size-6 cursor-pointer overflow-hidden rounded-full border border-white/15 focus-within:outline-2 focus-within:outline-ring" title={t("Başka renk seç")}
        style={{ background: "conic-gradient(#ef6461, #f5c542, #7bc26b, #4aa8e0, #9a7bea, #ef6461)" }}>
        <input aria-label={t("{label}: başka renk", { label })} className="absolute inset-0 cursor-pointer opacity-0" onChange={(event) => onChange(event.currentTarget.value.toLowerCase())} type="color" value={value} />
      </label>
    </div>
  </div>;
}

/** The character at large; dragging turns it, and it keeps the way it was left facing. */
function TurnTable({ character, onChange }: { character: BotCharacter; onChange: (character: BotCharacter) => void }) {
  const from = useRef<{ x: number; y: number; turn: number; tilt: number } | null>(null);
  const face = (turn: number, tilt: number) => onChange({ ...character, view: { turn: clamp(Math.round(turn), LIMITS.turn), tilt: clamp(Math.round(tilt), LIMITS.viewTilt) } });
  const { turn, tilt } = character.view;
  const drag = (event: PointerEvent) => {
    if (from.current) face(from.current.turn + (event.clientX - from.current.x) * 0.5, from.current.tilt - (event.clientY - from.current.y) * 0.35);
  };
  const steer = (event: KeyboardEvent) => {
    const [x, y] = ({ ArrowLeft: [-5, 0], ArrowRight: [5, 0], ArrowUp: [0, 5], ArrowDown: [0, -5] } as Record<string, [number, number]>)[event.key] ?? [0, 0];
    if (x === 0 && y === 0) return;
    event.preventDefault();
    face(turn + x, tilt + y);
  };
  return <div aria-label={t("Karakteri çevir")} className="flex cursor-grab touch-none justify-center rounded-lg outline-none select-none active:cursor-grabbing focus-visible:ring-1 focus-visible:ring-ring" role="application" tabIndex={0}
    onDoubleClick={() => face(0, 0)} onKeyDown={steer} onPointerCancel={() => { from.current = null; }} onPointerMove={drag} onPointerUp={() => { from.current = null; }}
    onPointerDown={(event) => { from.current = { x: event.clientX, y: event.clientY, turn, tilt }; event.currentTarget.setPointerCapture(event.pointerId); }}>
    <BotCharacterView animated character={character} label={t("Karakter önizlemesi")} size={228} />
  </div>;
}

export function CharacterStudio({ character, saving, onChange, onCancel, onDone, onSaveToLibrary }: {
  character: BotCharacter;
  saving: boolean;
  onChange: (character: BotCharacter) => void;
  onCancel: () => void;
  onDone: () => void;
  // Absent where the library of this computer must not be touched (a server's bot).
  onSaveToLibrary?: () => void;
}) {
  const [tab, setTab] = useState<Tab>("body");
  const { body, eyes, mouth, colors, extras, ears, top, nose } = character;
  const set = (change: Partial<BotCharacter>) => onChange({ ...character, ...change });
  const setBody = (change: Partial<BotCharacter["body"]>) => set({ body: { ...body, ...change } });
  const setEyes = (change: Partial<BotCharacter["eyes"]>) => set({ eyes: { ...eyes, ...change } });
  const setColors = (change: Partial<BotCharacter["colors"]>) => set({ colors: { ...colors, ...change } });
  // The face goes to where this shape has it.
  const setShape = (shape: BodyShape) => {
    const { eyesY, ...size } = SHAPE_SIZES[shape];
    set({ body: { shape, ...size }, eyes: { ...eyes, y: eyesY } });
  };
  const setEyeStyle = (style: EyeStyle) => setEyes({ style, ...EYE_SIZES[style] });
  // Eyes that would vanish into the new body colour change with it.
  const setBodyColor = (color: string) => setColors({ body: color, ...(readableEyeColor(color) === readableEyeColor(colors.body) ? {} : { eyes: readableEyeColor(color) }) });
  const toggle = (extra: Extra) => set({ extras: EXTRAS.filter((item) => item === extra ? !extras.includes(extra) : extras.includes(item)) });
  const wears = (...some: Extra[]) => some.some((extra) => extras.includes(extra));
  const colorRows: [keyof BotCharacter["colors"], string, boolean][] = [
    ["second", t("Açık bölgeler"), wears("muzzle", "belly") || ["round", "cat", "bunny"].includes(ears)],
    ["accent", t("Aksesuar"), wears("petals", "headphones") || ears === "floppy" || nose === "beak" || !["none", "tuft"].includes(top)],
    ["eyes", t("Göz ve ağız"), !wears("visor")],
    ["nose", t("Burun, gözlük"), wears("glasses", "visor") || nose === "button" || nose === "big"],
  ];

  return <section aria-label={t("Karakter düzenleyici")} className="grid items-start gap-6 sm:grid-cols-[260px_minmax(0,1fr)] sm:gap-10">
    <div className="rounded-xl border border-[var(--customize-border)] bg-[var(--customize-panel)] p-4 sm:sticky sm:top-4">
      <TurnTable character={character} onChange={onChange} />
      <p className="mt-1 text-center text-[12px] text-[var(--customize-hint)]">{t("Çevirmek için sürükle")}</p>
      <input aria-label={t("Karakterin adı")} className="mt-3 h-8 w-full rounded-lg border border-[var(--customize-border)] bg-[var(--customize-input)] px-2.5 text-center text-[13px] text-foreground outline-none focus-visible:ring-1 focus-visible:ring-ring"
        maxLength={60} onChange={(event) => set({ name: event.currentTarget.value })} placeholder={t("Karakterin adı")} value={character.name} />
      <div className="mt-3 grid gap-2 [&>button]:justify-center">
        <button className={BUTTON} onClick={() => onChange(randomCharacter(character.name))} type="button"><Shuffle aria-hidden="true" className="size-3.5" />{t("Rastgele")}</button>
        {onSaveToLibrary && <button className={BUTTON} disabled={saving} onClick={onSaveToLibrary} type="button">{saving ? t("Kaydediliyor…") : t("Kitaplığa kaydet")}</button>}
        <button className="inline-flex h-8 items-center rounded-lg bg-[var(--customize-primary)] px-3.5 text-[13px] font-semibold text-[var(--customize-primary-ink)] hover:opacity-90" onClick={onDone} type="button">{t("Bitti")}</button>
        <button className="h-7 text-[13px] text-muted-foreground hover:text-foreground" onClick={onCancel} type="button">{t("Değişiklikleri geri al")}</button>
      </div>
    </div>
    <div className="min-w-0">
      <Group title={t("Hazır karakterler")}>
        <div className="flex flex-wrap gap-1.5">
          {CHARACTER_PRESETS.map((preset) => <button aria-label={t("{presetName} karakterinden başla", { presetName: preset.name })} className={`${TILE} size-[58px]`} key={preset.name} onClick={() => onChange(preset)} title={preset.name} type="button">
            <BotCharacterView character={preset} label="" size={48} />
          </button>)}
        </div>
      </Group>
      <div aria-label={t("Düzenleme bölümleri")} className="mb-5 flex gap-1 rounded-full border border-[var(--customize-border)] p-1" role="tablist">
        {TABS.map(([id, label]) => <button aria-selected={tab === id} className="h-7 flex-1 rounded-full text-[13px] text-muted-foreground outline-none hover:text-foreground focus-visible:ring-1 focus-visible:ring-ring aria-selected:bg-[var(--settings-selected)] aria-selected:text-foreground"
          key={id} onClick={() => setTab(id)} role="tab" type="button">{label}</button>)}
      </div>
      <div aria-label={TABS.find(([id]) => id === tab)![1]} role="tabpanel">
        {tab === "body" && <>
          <Group title={t("Biçim")}><Tiles label={t("Biçim")} labels={SHAPE_LABELS} onChange={setShape} options={BODY_SHAPES} pictures={SAMPLES.shape} value={body.shape} /></Group>
          <Group title={t("Ölçü")}>
            <div className="grid gap-2">
              <Slider label={t("Genişlik")} name={t("Gövde genişliği")} onChange={(width) => setBody({ width })} range={LIMITS.width} value={body.width} />
              <Slider label={t("Yükseklik")} name={t("Gövde yüksekliği")} onChange={(height) => setBody({ height })} range={LIMITS.height} value={body.height} />
              <Slider label={t("Derinlik")} name={t("Gövde derinliği")} onChange={(depth) => setBody({ depth })} range={LIMITS.depth} value={body.depth} />
              {(body.shape === "box" || body.shape === "diamond") && <Slider label={t("Yuvarlaklık")} onChange={(roundness) => setBody({ roundness })} range={[0, 1]} value={body.roundness} />}
            </div>
          </Group>
        </>}
        {tab === "face" && <>
          <Group title={t("Gözler")}>
            <Tiles label={t("Gözler")} labels={EYE_LABELS} onChange={setEyeStyle} options={EYE_STYLES} pictures={SAMPLES.eyes} value={eyes.style} />
            <div className="mt-3 grid gap-2">
              {eyes.style !== "big" && <Slider label={t("Genişlik")} name={t("Göz genişliği")} onChange={(width) => setEyes({ width })} range={LIMITS.eyeWidth} step={0.005} value={eyes.width} />}
              <Slider label={eyes.style === "big" ? t("Boy") : t("Yükseklik")} name={t("Göz yüksekliği")} onChange={(height) => setEyes({ height })} range={LIMITS.eyeHeight} step={0.005} value={eyes.height} />
              <Slider label={t("Aralık")} name={t("Göz aralığı")} onChange={(gap) => setEyes({ gap })} range={LIMITS.gap} value={eyes.gap} />
              <Slider label={t("Yüzün yeri")} onChange={(y) => setEyes({ y })} range={LIMITS.eyeY} value={eyes.y} />
              <Slider label={t("Eğim")} name={t("Göz eğimi")} onChange={(tilt) => setEyes({ tilt })} range={LIMITS.tilt} step={1} value={eyes.tilt} />
            </div>
          </Group>
          <Group title={t("Ağız")}>
            <Tiles label={t("Ağız")} labels={MOUTH_LABELS} onChange={(style) => set({ mouth: { ...mouth, style } })} options={MOUTHS} pictures={SAMPLES.mouth} value={mouth.style} />
            {mouth.style !== "none" && <div className="mt-3 grid gap-2">
              <Slider label={t("Boy")} name={t("Ağız boyu")} onChange={(size) => set({ mouth: { ...mouth, size } })} range={LIMITS.mouthSize} step={0.005} value={mouth.size} />
              <Slider label={t("Yer")} name={t("Ağzın yeri")} onChange={(y) => set({ mouth: { ...mouth, y } })} range={LIMITS.mouthY} value={mouth.y} />
            </div>}
          </Group>
          <Group title={t("Burun")}><Tiles label={t("Burun")} labels={NOSE_LABELS} onChange={(next) => set({ nose: next })} options={NOSES} pictures={SAMPLES.nose} value={nose} /></Group>
        </>}
        {tab === "parts" && <>
          <Group title={t("Kulaklar")}><Tiles label={t("Kulaklar")} labels={EAR_LABELS} onChange={(next) => set({ ears: next })} options={EARS} pictures={SAMPLES.ears} value={ears} /></Group>
          <Group title={t("Başının üstü")}><Tiles label={t("Başının üstü")} labels={TOP_LABELS} onChange={(next) => set({ top: next })} options={TOPS} pictures={SAMPLES.top} value={top} /></Group>
          <Group title={t("Süsler")}>
            <div className="flex flex-wrap gap-2">
              {EXTRAS.map((extra) => <Tile aria-pressed={extras.includes(extra)} key={extra} label={EXTRA_LABELS[extra]} onClick={() => toggle(extra)} picture={SAMPLES.extra[extra]} />)}
            </div>
            {character.parts.length > 0 && <button className={`${BUTTON} mt-3`} onClick={() => set({ parts: [] })} type="button">{t("Eski parçaları kaldır")}</button>}
          </Group>
        </>}
        {tab === "colors" && <Group title={t("Renkler")}>
          <div className="grid gap-3">
            <ColorRow label={t("Gövde")} onChange={setBodyColor} value={colors.body} />
            {colorRows.map(([field, label, used]) => used && <ColorRow key={field} label={label} onChange={(color) => setColors({ [field]: color })} value={colors[field]} />)}
          </div>
        </Group>}
      </div>
    </div>
  </section>;
}
