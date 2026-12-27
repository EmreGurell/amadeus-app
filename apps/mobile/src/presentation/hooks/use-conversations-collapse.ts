import { useCallback, useEffect, useRef, useState } from 'react';
import { loadConversationsCollapsed, saveConversationsCollapsed } from '../../application/conversations-collapse.ts';
import { container } from '../container.ts';

// "Sohbetler" bölümünün açık/kapalı durumu. Okunana kadar açık; okuma bitmeden kullanıcı dokunduysa onun seçimi kazanır.
export function useConversationsCollapse() {
  const [expanded, setExpanded] = useState(true);
  const touched = useRef(false);
  useEffect(() => {
    let live = true;
    void loadConversationsCollapsed(container.preferences).then((collapsed) => {
      if (live && !touched.current) setExpanded(!collapsed);
    });
    return () => { live = false; };
  }, []);
  const toggle = useCallback(() => {
    touched.current = true;
    setExpanded(!expanded);
    void saveConversationsCollapsed(container.preferences, expanded);
  }, [expanded]);
  return { expanded, toggle };
}
