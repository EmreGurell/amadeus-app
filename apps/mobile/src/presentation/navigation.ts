// The bottom menu, in its order. `href` is the expo-router path; the screen file lives under app/(app)/. `icon` is a name
// in icon-glyphs.ts (kept a plain string so this file runs under node --test).
export const tabItems = [
  { name: 'index', title: 'Sohbet', href: '/', icon: 'Chat' },
  { name: 'projeler', title: 'Projeler', href: '/projeler', icon: 'Folder' },
  { name: 'ajanlar', title: 'Ajanlar', href: '/ajanlar', icon: 'RobotHead' },
  { name: 'otomasyonlar', title: 'Otomasyonlar', href: '/otomasyonlar', icon: 'Clock' },
] as const;
type Tab = (typeof tabItems)[number];

const isChat = (pathname: string): boolean => pathname === '/' || pathname.startsWith('/sohbet/');

/** The bottom menu's place a path belongs to. */
export function tabOf(pathname: string): Tab['name'] | null {
  return isChat(pathname) ? 'index' : tabItems.find((item) => item.href === pathname)?.name ?? null;
}

/** How a touch on the bottom menu moves. The other places open over the chat and take each other's spot; the chat's own
 *  button goes back to it, and on a chat it starts a new one. Null: already there. */
export function openTab(item: Tab, pathname: string, now: number): { how: 'push' | 'replace' | 'dismissTo'; href: string } | null {
  if (item.name === 'index') return pathname === '/' ? { how: 'replace', href: `/?fresh=${now}` } : { how: 'dismissTo', href: '/' };
  if (item.href === pathname) return null;
  return { how: isChat(pathname) ? 'push' : 'replace', href: item.href };
}

// The side menu's "Diğer" rows.
export const drawerItems = [
  { name: 'odalar', title: 'Odalar', href: '/odalar', icon: 'UsersRound' },
  { name: 'notlar', title: 'Notlar', href: '/notlar', icon: 'NotebookText' },
  { name: 'bellek', title: 'Bellek', href: '/bellek', icon: 'Brain' },
] as const;

export const newChatItem = { name: 'index', title: 'Yeni sohbet', href: '/', icon: 'SquarePen' } as const;
export const settingsItem = { name: 'ayarlar', title: 'Ayarlar', href: '/ayarlar', icon: 'Settings' } as const;

export const screenTitles: Record<string, string> = Object.fromEntries(
  [newChatItem, ...tabItems.slice(1), ...drawerItems, settingsItem].map((item) => [item.href, item.title]),
);

// Glyphs the chrome uses besides the destinations above.
export const icons = {
  drawer: 'PanelLeft',
  closeSidebar: 'PanelLeft',
  search: 'Search',
  project: 'Folder',
  expanded: 'ChevronDown',
  collapsed: 'ChevronRight',
  device: 'Smartphone',
  computer: 'Laptop',
  send: 'ArrowUp',
  stop: 'Square',
  back: 'ChevronLeft',
  refresh: 'RefreshCw',
  forget: 'LogOut',
  secure: 'ShieldCheck',
  clear: 'X',
  more: 'MoreHorizontal',
  add: 'Plus',
} as const;
