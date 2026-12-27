import { t } from "@amadeus/chat-core/i18n";
export function formatElapsed(start: string | undefined, now: number, minutesOnly = false): string {
  if (!start) return "—";
  const seconds = Math.max(0, Math.floor((now - Date.parse(start)) / 1_000));
  if (!Number.isFinite(seconds)) return "—";
  if (minutesOnly) return t("{minutes} dk", { minutes: Math.floor(seconds / 60) });
  const days = Math.floor(seconds / 86_400);
  const hours = Math.floor((seconds % 86_400) / 3_600);
  const minutes = Math.floor((seconds % 3_600) / 60);
  const remainingSeconds = seconds % 60;
  const parts = [days > 0 ? t("{days} g", { days }) : "", hours > 0 ? t("{hours} sa", { hours }) : "",
    minutes > 0 ? t("{minutes} dk", { minutes }) : "", remainingSeconds > 0 || seconds === 0 ? t("{seconds} sn", { seconds: remainingSeconds }) : ""]
    .filter(Boolean).slice(0, 2);
  return parts.join(" ");
}

