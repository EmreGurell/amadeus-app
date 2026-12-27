import {
  AlignLeft, AppWindow, ArrowLeft, ArrowUp, Bell, Brain, Check, ChevronDown, ChevronRight, ChevronUp, Circle, CircleAlert, CircleCheck, CircleX, CloudOff,
  FileSearch, FileText, Folder, Globe2, Image, Lightbulb, ListChecks, ListTodo, LoaderCircle, LogOut, MessageSquare, MoreHorizontal, NotebookText, Paperclip,
  PanelLeft, Pencil, Plug, Plus, RefreshCw, Search, Settings, ShieldCheck, Smartphone, Square, SquarePen, SquareTerminal,
  Trash2, Users, UsersRound, Wrench, X, Zap,
} from 'lucide-react-native';

// Same icon set as the desktop (lucide). Names are the lucide export names, kept as plain strings so
// navigation.ts can name them under node --test without loading React Native.
export const iconSet = {
  AlignLeft, AppWindow, ArrowLeft, ArrowUp, Bell, Brain, Check, ChevronDown, ChevronRight, ChevronUp, Circle, CircleAlert, CircleCheck, CircleX, CloudOff,
  FileSearch, FileText, Folder, Globe2, Image, Lightbulb, ListChecks, ListTodo, LoaderCircle, LogOut, MessageSquare, MoreHorizontal, NotebookText, Paperclip,
  PanelLeft, Pencil, Plug, Plus, RefreshCw, Search, Settings, ShieldCheck, Smartphone, Square, SquarePen, SquareTerminal,
  Trash2, Users, UsersRound, Wrench, X, Zap,
};

export type IconName = keyof typeof iconSet;

// Desktop draws its lucide icons at strokeWidth 1.5 in most places (chat-right-panel, App.tsx, dictation-footer);
// callers pass the desktop value where a component differs (activity icons 1.75, pickers and cards lucide's own 2).
export const DEFAULT_STROKE_WIDTH = 1.5;

export function Icon({ name, size, color, strokeWidth = DEFAULT_STROKE_WIDTH }: {
  name: IconName; size: number; color: string; strokeWidth?: number;
}) {
  const Glyph = iconSet[name];
  return <Glyph size={size} color={color} strokeWidth={strokeWidth} />;
}
