import { useEffect, useRef } from "react";
import { isChatWindowCursorOutside } from "@/lib/chat-window-client";
import { WORKSPACE_TAB_DRAG_TYPE, isWorkspaceTabDrag, readWorkspaceTabDrag } from "@/lib/workspace-tab-drag";
import { Columns2, CopyMinus, ExternalLink, Plus, X } from "@/components/icons";
import { motion } from "motion/react";
import { useReducedAppMotion } from "@/hooks/use-reduced-app-motion";
import { chatWorkspaceKey, type ChatRoute } from "@/lib/chat-workspace";
import type { ChatSession } from "@/lib/api";
import "./workspace.scss";
import { t } from "@amadeus/chat-core/i18n";
export function WorkspaceTabs({ tabs, active, sessions, streaming, onSelect, onClose, onNew,
 groupId = "primary", focused = true, onReorder, onMove, onSplit, onJoin, onDetach, onDragStateChange }: {
 groupId?: string; focused?: boolean;
 onReorder?: (key: string, index: number) => void;
 onMove?: (key: string, index: number) => void;
 onSplit?: (route: ChatRoute) => void;
 onJoin?: () => void;
 onDetach?: (route: ChatRoute) => void;
 onDragStateChange?: (dragging: boolean) => void;
 tabs: ChatRoute[]; active: string | null; sessions: ChatSession[]; streaming: ReadonlySet<number>;
 onSelect: (route: ChatRoute) => void; onClose: (route: ChatRoute) => void; onNew: () => void;
}) {
 const reduced = useReducedAppMotion();
 const dragging = useRef(false), dragCanceled = useRef(false);
 useEffect(() => {
   const cancelDrag = (event: KeyboardEvent) => { if (dragging.current && event.key === "Escape") dragCanceled.current = true; };
   window.addEventListener("keydown", cancelDrag, true);
   return () => window.removeEventListener("keydown", cancelDrag, true);
 }, []);
 return <nav data-tauri-drag-region="" className="workspace-tabs" data-focused={focused} aria-label={t("Sohbet sekmeleri")}
  onDragOver={(event) => { if (onMove && isWorkspaceTabDrag(event.dataTransfer)) { event.preventDefault(); event.dataTransfer.dropEffect = "move"; } }}
  onDrop={(event) => { const payload = readWorkspaceTabDrag(event.dataTransfer); if (payload && onMove) { event.preventDefault(); onMove(payload.key, tabs.length); } }}>
  <div className="workspace-tabs__list" role="tablist" aria-label={t("Açık sohbetler")}>
   {tabs.map((tab, index) => {
    const key = chatWorkspaceKey(tab); const selected = active === key;
    const title = tab.sessionId === null ? t("Yeni sohbet") : sessions.find((s) => s.id === tab.sessionId)?.title || t("Sohbet");
    const running = tab.sessionId !== null && streaming.has(tab.sessionId);
    return <motion.div key={key} className="workspace-tabs__item" data-active={selected}
      draggable={Boolean(onMove || onReorder)}
      onDragStartCapture={(event) => {
        dragging.current = true; dragCanceled.current = false;
        event.dataTransfer.setData(WORKSPACE_TAB_DRAG_TYPE, JSON.stringify({ key, groupId }));
        event.dataTransfer.effectAllowed = "move"; onSelect(tab); onDragStateChange?.(true);
      }}
      onDragEndCapture={(event) => {
        dragging.current = false; onDragStateChange?.(false);
        if (event.dataTransfer.dropEffect !== "none" || dragCanceled.current || !onDetach) return;
        const outside = event.clientX < 0 || event.clientY < 0 || event.clientX > window.innerWidth || event.clientY > window.innerHeight;
        void isChatWindowCursorOutside().then((nativeOutside) => { if (outside || nativeOutside) onDetach(tab); });
      }}
      onDropCapture={(event) => {
        const payload = readWorkspaceTabDrag(event.dataTransfer); if (!payload) return;
        event.preventDefault(); event.stopPropagation();
        if (payload.groupId === groupId) onReorder?.(payload.key, index); else onMove?.(payload.key, index);
        onDragStateChange?.(false);
      }}
      initial={reduced ? false : { opacity: 0, y: -3 }} animate={{ opacity: 1, y: 0 }} transition={{ duration: .12 }}>
     <button role="tab" aria-selected={selected} className="workspace-tabs__select" title={title} onClick={() => onSelect(tab)}
      onKeyDown={(event) => {
       const index = tabs.indexOf(tab);
       if (event.altKey && event.shiftKey && (event.key === "ArrowLeft" || event.key === "ArrowRight")) {
         event.preventDefault(); onReorder?.(key, Math.max(0, Math.min(tabs.length - 1, index + (event.key === "ArrowLeft" ? -1 : 1)))); return;
       }
       const next = event.key === "ArrowRight" ? tabs[(index + 1) % tabs.length] : event.key === "ArrowLeft" ? tabs[(index - 1 + tabs.length) % tabs.length] : event.key === "Home" ? tabs[0] : event.key === "End" ? tabs.at(-1) : null;
       if (next) { event.preventDefault(); onSelect(next); const list = event.currentTarget.closest('[role="tablist"]'); requestAnimationFrame(() => (list?.querySelector('[aria-selected="true"]') as HTMLElement)?.focus()); }
      }}>
      {running && <span className="workspace-tabs__running" aria-label={t("Çalışıyor")} />}
      <span className="workspace-tabs__title">{title}</span>
     </button>
     <button className="workspace-tabs__close" aria-label={t("Sekmeyi kapat: {title}", { title })} title={t("Sekmeyi kapat")} onClick={() => onClose(tab)}><X size={12} /></button>
    </motion.div>;
   })}
  </div>
  <div className="workspace-tabs__secondary">
  {active && onSplit && <button className="workspace-tabs__new" aria-label={t("Sohbeti sağ panele böl")} title={t("Sağ panele böl")}
    onClick={() => { const tab = tabs.find((item) => chatWorkspaceKey(item) === active); if (tab) onSplit(tab); }}><Columns2 size={14} /></button>}
  {onJoin && <button className="workspace-tabs__new" aria-label={t("Panelleri birleştir")} title={t("Panelleri birleştir")} onClick={onJoin}><CopyMinus size={14} /></button>}
  {active && onDetach && <button className="workspace-tabs__new" aria-label={t("Sohbeti ayrı pencerede aç")} title={t("Ayrı pencereye taşı")}
    onClick={() => { const tab = tabs.find((item) => chatWorkspaceKey(item) === active); if (tab) onDetach(tab); }}><ExternalLink size={14} /></button>}
  </div>
  <button className="workspace-tabs__new" aria-label={t("Yeni sohbet sekmesi")} title={t("Yeni sohbet")} onClick={onNew}><Plus size={15} /></button>
 </nav>;
}
