import { useEffect, useRef, type ReactNode } from "react";
import { SettingsSection } from "@/components/app/settings-controls";
import { useChatBackground } from "@/components/app/chat-background";
import {
  CHAT_BACKGROUND_SCENES,
  MAX_BRIGHTNESS,
  MAX_TRANSPARENCY,
  MIN_BRIGHTNESS,
  writeChatBackground,
  type ChatBackgroundChoice,
  type ChatBackgroundScene,
} from "@/lib/chat-background";
import { t } from "@amadeus/chat-core/i18n";

const PREVIEW_ZOOM = .2;
// Shrunk characters lose most of their light; faint ones are lifted, bright ones stop at full.
const PREVIEW_BRIGHTNESS = 2;

// One still frame of the scene, drawn at a fifth of its size.
function ScenePreview({ scene }: { scene: ChatBackgroundScene }) {
  const canvasRef = useRef<HTMLCanvasElement>(null);
  useEffect(() => {
    let mounted = true;
    void import("@/lib/ascii-scenes/renderer").then(({ AsciiRenderer }) => {
      const canvas = canvasRef.current;
      if (!mounted || !canvas || canvas.clientWidth === 0) return;
      const renderer = new AsciiRenderer(canvas, scene);
      renderer.setBrightness(PREVIEW_BRIGHTNESS);
      renderer.resize(canvas.clientWidth, canvas.clientHeight, PREVIEW_ZOOM);
      renderer.render(0, { working: false, dimmed: false });
    }).catch((error: unknown) => console.warn("Arkaplan önizlemesi çizilemedi:", error));
    return () => { mounted = false; };
  }, [scene]);
  return <canvas ref={canvasRef} aria-hidden="true" className="size-full" />;
}

function SceneOption({ id, label, selected, children }: {
  id: ChatBackgroundChoice; label: string; selected: boolean; children?: ReactNode;
}) {
  return <button aria-checked={selected} onClick={() => writeChatBackground({ scene: id })} role="radio" type="button"
    className="group min-w-0 rounded-lg text-left outline-none focus-visible:ring-1 focus-visible:ring-ring">
    <span className="block aspect-[8/5] overflow-hidden rounded-lg border border-settings-frame bg-[var(--workspace-background)] group-hover:border-muted-foreground/50 group-aria-checked:border-foreground/70">
      {children}
    </span>
    <span className="mt-1 block truncate px-0.5 text-[12px] leading-4 text-muted-foreground group-aria-checked:text-foreground">{label}</span>
  </button>;
}

function PercentRow({ label, description, min, max, value, onChange }: {
  label: string; description: string; min: number; max: number; value: number; onChange: (value: number) => void;
}) {
  return <label className="flex min-h-[56px] items-center justify-between gap-6 px-4 py-3">
    <span className="min-w-0">
      <span className="block text-[14px] leading-5 text-foreground">{label}</span>
      <span className="block text-[12px] leading-4 text-muted-foreground">{description}</span>
    </span>
    <span className="flex shrink-0 items-center gap-2.5">
      <input aria-label={label} className="w-[180px] accent-foreground" max={max} min={min}
        onChange={(event) => onChange(event.currentTarget.valueAsNumber)} type="range" value={value} />
      <span className="w-9 text-right text-[12px] tabular-nums text-muted-foreground">{t("%{percent}", { percent: value })}</span>
    </span>
  </label>;
}

export function ChatBackgroundSettings() {
  const { scene, brightness, transparency } = useChatBackground();
  const description = CHAT_BACKGROUND_SCENES.find((option) => option.id === scene)?.description
    ?? t("Sohbetin arkasında yazı karakterlerinden bir sahne gösterir.");
  return (
    <SettingsSection title={t("Sohbet arkaplanı")} description={description}>
      <div aria-label={t("Sohbet arkaplanı")} className="grid grid-cols-3 gap-3 p-4 sm:grid-cols-4" role="radiogroup">
        <SceneOption id="none" label={t("Yok")} selected={scene === "none"} />
        {CHAT_BACKGROUND_SCENES.map((option) => (
          <SceneOption id={option.id} key={option.id} label={option.label} selected={scene === option.id}>
            <ScenePreview scene={option.id} />
          </SceneOption>
        ))}
      </div>
      {scene !== "none" && <PercentRow label={t("Arkaplan belirginliği")} min={MIN_BRIGHTNESS} max={MAX_BRIGHTNESS} value={brightness}
        description={t("Sahnenin ne kadar parlak çizileceği.")} onChange={(value) => writeChatBackground({ brightness: value })} />}
      <PercentRow label={t("Arkaplan saydamlığı")} min={0} max={MAX_TRANSPARENCY} value={transparency}
        description={t("Arttıkça pencerenin arkası sohbetten daha çok görünür.")} onChange={(value) => writeChatBackground({ transparency: value })} />
    </SettingsSection>
  );
}
