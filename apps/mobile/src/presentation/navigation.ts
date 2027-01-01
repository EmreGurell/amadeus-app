// Drawer destinations, in the order the sidebar shows them. `href` is the
// expo-router path; the screen file lives under app/(app)/. `icon` is a name
// in icon-glyphs.ts (kept a plain string so this file runs under node --test).
// New chat is the sidebar's floating button and the start screen, not a row.
export const drawerItems = [
  { name: 'ajanlar', title: 'Ajanlar', href: '/ajanlar', icon: 'Users' },
  { name: 'otomasyonlar', title: 'Otomasyonlar', href: '/otomasyonlar', icon: 'Zap' },
  { name: 'odalar', title: 'Odalar', href: '/odalar', icon: 'UsersRound' },
  { name: 'notlar', title: 'Notlar', href: '/notlar', icon: 'NotebookText' },
  { name: 'bellek', title: 'Bellek', href: '/bellek', icon: 'Brain' },
] as const;

export const newChatItem = { name: 'index', title: 'Yeni sohbet', href: '/', icon: 'SquarePen' } as const;
export const settingsItem = { name: 'ayarlar', title: 'Ayarlar', href: '/ayarlar', icon: 'Settings' } as const;

export const screenTitles: Record<string, string> = Object.fromEntries(
  [newChatItem, ...drawerItems, settingsItem].map((item) => [item.href, item.title]),
);

// Glyphs the chrome uses besides the destinations above.
export const icons = {
  drawer: 'AlignLeft',
  closeSidebar: 'PanelLeft',
  search: 'Search',
  project: 'Folder',
  expanded: 'ChevronDown',
  collapsed: 'ChevronRight',
  device: 'Smartphone',
  computer: 'Laptop',
  send: 'ArrowUp',
  stop: 'Square',
  back: 'ArrowLeft',
  refresh: 'RefreshCw',
  forget: 'LogOut',
  secure: 'ShieldCheck',
  clear: 'X',
} as const;
