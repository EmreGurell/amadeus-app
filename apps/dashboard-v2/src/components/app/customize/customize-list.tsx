import type { ReactNode } from "react";
import { t } from "@amadeus/chat-core/i18n";

export function normalizeCustomizeSearch(value: string): string {
  return value.toLocaleLowerCase("tr-TR").normalize("NFKD")
    .replace(/\p{Diacritic}/gu, "").replace(/ı/g, "i");
}

export function matchesCustomizeSearch(query: string, ...values: string[]): boolean {
  const normalizedQuery = normalizeCustomizeSearch(query.trim());
  return normalizedQuery.length === 0 || values.some((value) => normalizeCustomizeSearch(value).includes(normalizedQuery));
}

export function CustomizeSection({ title, count, action, children }: {
  title: string;
  count: number;
  action?: ReactNode;
  children: ReactNode;
}) {
  return (
    <section aria-label={title} className="w-full min-w-0">
      <div className="mb-2 flex min-h-8 items-center justify-between gap-3">
        <h2 className="flex items-baseline gap-2 text-[14px] leading-5 font-semibold text-foreground">
          <span>{title}</span>
          <span className="text-[13px] font-normal text-text-dim">{count}</span>
        </h2>
        {action}
      </div>
      {children}
    </section>
  );
}

/** A list that could not be read: which one, and the way to ask for it again. */
export function CustomizeListError({ children, onRetry }: { children: ReactNode; onRetry: () => void }) {
  return <div className="flex flex-wrap items-center gap-3 py-3 text-[13px] leading-5 text-foreground" role="alert">
    <p>{children}</p>
    <button className="h-7 rounded-lg border border-[var(--customize-border)] px-3 text-[12px] font-medium hover:bg-[var(--settings-selected)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring" onClick={onRetry} type="button">{t("Yeniden dene")}</button>
  </div>;
}

export function CustomizeListMessage({ children }: { children: ReactNode }) {
  return <p className="py-3 text-[13px] leading-4 text-text-dim">{children}</p>;
}

export function ShowMoreRows({ remaining, expanded, onToggle }: {
  remaining: number;
  expanded: boolean;
  onToggle: () => void;
}) {
  if (!expanded && remaining <= 0) return null;
  return (
    <button
      className="py-3 text-[13px] leading-4 font-medium text-muted-foreground hover:text-foreground"
      onClick={onToggle}
      type="button"
    >
      {expanded ? t("Daha az göster") : t("{remaining} tane daha göster", { remaining })}
    </button>
  );
}
