import type { ReactNode } from "react";
import { NotebookText, Plug, Search } from "@/components/icons";
import {
  Context7LogoIcon,
  DiscordLogoIcon,
  ExaLogoIcon,
  ExcalidrawLogoIcon,
  FigmaLogoIcon,
  GitHubLogoIcon,
  GmailLogoIcon,
  MicrosoftLogoIcon,
  PenpotLogoIcon,
  PlaywrightLogoIcon,
} from "@/components/app/icons";
import type { DashboardSkill } from "@/lib/api";
import { brandOf, type Brand } from "@/lib/brand";
import { BRAND_MARKS } from "@/lib/brand-marks";

const DRAWN: Record<string, (props: { size?: number }) => ReactNode> = {
  context7: Context7LogoIcon, discord: DiscordLogoIcon, exa: ExaLogoIcon, excalidraw: ExcalidrawLogoIcon, figma: FigmaLogoIcon,
  github: GitHubLogoIcon, gmail: GmailLogoIcon, microsoft: MicrosoftLogoIcon, penpot: PenpotLogoIcon, playwright: PlaywrightLogoIcon,
};

export function BrandLogo({ brand, size = 18 }: { brand: Brand; size?: number }) {
  const Drawn = DRAWN[brand];
  if (Drawn) return <Drawn size={size} />;
  if (brand === "obsidian") return <NotebookText aria-hidden="true" size={size} strokeWidth={1.75} />;
  if (brand === "searxng") return <Search aria-hidden="true" size={size} strokeWidth={1.75} />;
  const [color, path] = BRAND_MARKS[brand]!;
  return <svg aria-hidden="true" fill={color} height={size} viewBox="0 0 24 24" width={size}><path d={path} /></svg>;
}

/** The logo of a brand on the white tile the marks are drawn for. */
export function LogoTile({ children }: { children: ReactNode }) {
  return <span aria-hidden="true" className="flex size-9 shrink-0 items-center justify-center rounded-lg bg-white text-[color:var(--primary-foreground)] ring-1 ring-black/10">{children}</span>;
}

export function mcpIcon(skill: Pick<DashboardSkill, "name" | "connection">, size = 18) {
  const brand = brandOf(skill.name, skill.connection?.url);
  return brand ? <BrandLogo brand={brand} size={size} /> : <Plug aria-hidden="true" size={size} strokeWidth={1.5} />;
}
