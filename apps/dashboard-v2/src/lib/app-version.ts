import { t } from "@amadeus/chat-core/i18n";
// Version label for the status bar. Build info is injected by Vite (see vite.config.ts); no personal data.
export type AppBuildInfo = { version: string; commit: string; date: string; mode: string };

const VERSION_PATTERN = /^\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.-]+)?$/;

/** Returns a clean semver string or "" when the input is not a plausible version. */
export function cleanVersion(raw: unknown): string {
  if (typeof raw !== "string") return "";
  const trimmed = raw.trim().replace(/^v/i, "");
  return VERSION_PATTERN.test(trimmed) ? trimmed : "";
}

export function formatVersionLabel(raw: unknown): string {
  const version = cleanVersion(raw);
  return version ? `v${version}` : "";
}

/** Build-time constants; safe fallback when the define is missing (tests, odd tooling). */
export function readBuildInfo(): AppBuildInfo {
  const info = typeof __APP_BUILD__ === "undefined" ? undefined : __APP_BUILD__;
  return { version: cleanVersion(info?.version), commit: /^[0-9a-f]{4,40}$/i.test(info?.commit ?? "") ? info!.commit.slice(0, 7) : "",
    date: /^\d{4}-\d{2}-\d{2}$/.test(info?.date ?? "") ? info!.date : "", mode: info?.mode === "development" ? t("geliştirme") : info?.mode ? t("üretim") : "" };
}

/** Prefers the native app version (the real bundle), falling back to the build-time value. */
export async function resolveAppVersion(native: (() => Promise<string>) | null, fallback: string): Promise<string> {
  if (!native) return cleanVersion(fallback);
  try { return cleanVersion(await native()) || cleanVersion(fallback); } catch { return cleanVersion(fallback); }
}

export function versionTooltip(version: string, info: AppBuildInfo): string {
  const lines = [`Amadeus ${formatVersionLabel(version)}`];
  if (info.commit) lines.push(t("Derleme: {commit}", { commit: info.commit }));
  if (info.date) lines.push(t("Derleme tarihi: {date}", { date: info.date }));
  if (info.mode) lines.push(t("Ortam: {mode}", { mode: info.mode }));
  return lines.join("\n");
}
