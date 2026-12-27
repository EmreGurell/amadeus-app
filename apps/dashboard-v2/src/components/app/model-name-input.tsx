import { useId, useState, type KeyboardEvent } from "react";
import { matchesQuery } from "@/components/app/model-picker";
import type { ModelCatalogEntry } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

// OpenRouter lists hundreds of models; the rest is a few letters away.
const VISIBLE_MODELS = 50;

// A model by name: pick one from the provider's list, or write one the list does not have (or there is no list).
export function ModelNameInput({ id, label, value, onChange, models, state, error, onRetry, placeholder, className }: {
  id?: string;
  label: string;
  value: string;
  onChange: (model: string) => void;
  models: ModelCatalogEntry[];
  state: "idle" | "loading" | "ready" | "error";
  error?: string | null;
  onRetry?: () => void;
  placeholder?: string;
  className: string;
}) {
  const listId = useId();
  const [open, setOpen] = useState(false);
  // What was typed since the list opened; a value that was already there does not narrow it.
  const [query, setQuery] = useState("");
  const [active, setActive] = useState(-1);
  const matches = models.filter((model) => matchesQuery([model.label, model.id], query));
  const visible = matches.slice(0, VISIBLE_MODELS);
  const show = open && visible.length > 0;
  const close = () => { setOpen(false); setQuery(""); setActive(-1); };
  const choose = (model: string) => { onChange(model); close(); };
  const onKeyDown = (event: KeyboardEvent<HTMLInputElement>) => {
    if (event.key === "ArrowDown" || event.key === "ArrowUp") {
      event.preventDefault();
      if (!show) { setOpen(true); return; }
      const step = event.key === "ArrowDown" ? 1 : -1;
      setActive((index) => Math.min(visible.length - 1, Math.max(0, index + step)));
    } else if (event.key === "Enter" && show && active >= 0) {
      event.preventDefault();
      choose(visible[active].id);
    } else if (event.key === "Escape" && open) {
      event.preventDefault();
      event.stopPropagation();
      close();
    }
  };
  return <div className="relative grid gap-1">
    <input id={id} aria-label={label} role="combobox" aria-expanded={show} aria-controls={listId} aria-autocomplete="list"
      aria-activedescendant={show && active >= 0 ? `${listId}-${active}` : undefined}
      autoComplete="off" autoCapitalize="none" autoCorrect="off" spellCheck={false}
      className={className} placeholder={placeholder} value={value}
      onFocus={() => setOpen(true)} onClick={() => setOpen(true)} onBlur={close} onKeyDown={onKeyDown}
      onChange={(event) => { onChange(event.target.value); setQuery(event.target.value); setOpen(true); setActive(-1); }} />
    {show && <div id={listId} role="listbox" aria-label={t("{label} listesi", { label })}
      // Keeps focus in the field, so picking with the mouse does not close the list first.
      onMouseDown={(event) => event.preventDefault()}
      className="absolute inset-x-0 top-full z-20 mt-1 max-h-[240px] overflow-y-auto rounded-lg border border-picker-border bg-surface-raised p-1 shadow-xl">
      {visible.map((model, index) => <div key={model.id} id={`${listId}-${index}`} role="option" aria-selected={model.id === value}
        ref={(node) => { if (index === active) node?.scrollIntoView?.({ block: "nearest" }); }}
        onClick={() => choose(model.id)}
        className={`flex min-h-7 cursor-default items-center gap-2 rounded-md px-2 py-1 text-[12px] text-foreground hover:bg-picker-chip/40 ${index === active ? "bg-picker-selected" : ""}`}>
        <span className="min-w-0 flex-1 truncate">{model.label}</span>
        {model.label !== model.id && <span className="max-w-[50%] shrink-0 truncate text-[11px] text-text-dim">{model.id}</span>}
      </div>)}
      {matches.length > visible.length && <p className="px-2 py-1 text-[11px] text-text-dim" role="status">
        {t("{matchesLength} model daha var; daraltmak için yaz.", { matchesLength: matches.length - visible.length })}
      </p>}
    </div>}
    {state === "loading" && <p className="text-[11px] font-normal text-text-dim" role="status">{t("Model listesi yükleniyor…")}</p>}
    {state === "error" && <p className="text-[11px] font-normal text-warning" role="alert">
      {t("{error} Model adını elle yazabilirsin.", { error: error || t("Model listesi alınamadı.") })}
      {onRetry && <button className="ml-1 underline" onClick={onRetry} type="button">{t("Tekrar dene")}</button>}
    </p>}
    {state === "ready" && models.length === 0 && <p className="text-[11px] font-normal text-text-dim">{t("Sağlayıcı model listelemedi; model adını elle yaz.")}</p>}
  </div>;
}
