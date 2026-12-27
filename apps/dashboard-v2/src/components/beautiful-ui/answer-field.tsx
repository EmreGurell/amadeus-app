"use client";

import { useLayoutEffect, useRef, type ComponentProps, type KeyboardEvent } from "react";

/* ─────────────────────────────────────────────────────────
 * ANSWER FIELD (Amadeus)
 * The "Diğer…" free text of the Approval and Recommendation
 * cards. Upstream it is a one-line <input>; an answer can be
 * several lines, so it is a textarea that grows with its text
 * up to MAX_HEIGHT and scrolls after that. Enter and
 * Shift+Enter add a line (as the app's earlier question card
 * did); ⌘/Ctrl+Enter calls `onSubmit`, never mid-composition.
 * The height is set in a layout effect, so a card measuring
 * itself in its own layout effect already sees the new size.
 * ───────────────────────────────────────────────────────── */

/** About six lines of 13px text; taller answers scroll. */
export const ANSWER_FIELD_MAX_HEIGHT = 132;

export function AnswerField({ value, onSubmit, onKeyDown, className, ...props }: Omit<ComponentProps<"textarea">, "value"> & {
  value: string;
  /** ⌘/Ctrl+Enter, outside an IME composition. */
  onSubmit?: () => void;
}) {
  const ref = useRef<HTMLTextAreaElement | null>(null);
  useLayoutEffect(() => {
    const field = ref.current;
    if (!field) return;
    field.style.height = "auto";
    const full = field.scrollHeight;
    field.style.height = `${Math.min(full, ANSWER_FIELD_MAX_HEIGHT)}px`;
    field.style.overflowY = full > ANSWER_FIELD_MAX_HEIGHT ? "auto" : "hidden";
  }, [value]);
  return (
    <textarea
      ref={ref}
      rows={1}
      value={value}
      onKeyDown={(event: KeyboardEvent<HTMLTextAreaElement>) => {
        onKeyDown?.(event);
        if (event.defaultPrevented) return;
        if (event.key === "Enter" && (event.metaKey || event.ctrlKey) && !event.nativeEvent.isComposing && onSubmit) {
          event.preventDefault();
          onSubmit();
        }
      }}
      className={`block resize-none leading-5 ${className ?? ""}`}
      {...props}
    />
  );
}

/** Whether an arrow key in the field should leave it: up only from its first line, down only from its last. */
export function leavesAnswerField(field: HTMLTextAreaElement, key: "ArrowUp" | "ArrowDown"): boolean {
  const { selectionStart, selectionEnd, value } = field;
  if (selectionStart !== selectionEnd) return false;
  return key === "ArrowUp" ? !value.slice(0, selectionStart).includes("\n") : !value.slice(selectionStart).includes("\n");
}
