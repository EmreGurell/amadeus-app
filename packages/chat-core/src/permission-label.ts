import { t } from "./i18n.ts";
export function filesystemPermission(signature: string): { root: string; access: string } | null {
  const match = /^fsroot:(r|rw):(.+)$/.exec(signature);
  if (!match) return null;
  return { root: match[2]!, access: match[1] === "rw" ? t("okuma ve yazma") : t("okuma") };
}

export function permissionLabel(signature: string): string {
  const permission = filesystemPermission(signature);
  return permission ? `${permission.root} · ${permission.access}` : signature;
}
