import { ApiError, apiJson } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

// Claude Code'dan beceri ve bağlantı aktarma (H8.5c). Backend bu bilgisayardaki ~/.claude dosyalarını yalnız okur
// (yalnız bu bilgisayardaki uygulamadan; aksi 403). Gizli değerler cevapta hiç yoktur: yalnız alan adı gelir.

const LIST_TIMEOUT_MS = 20_000;
// Her beceri tek tek gateway'e yazılır; onlarcası uzun sürebilir.
const IMPORT_TIMEOUT_MS = 180_000;

export type ClaudeSkillStatus = "yeni" | "ayni" | "ad_cakisiyor";
export type ClaudeConnectionStatus = "yeni" | "var";

export interface ClaudeSkillRow {
  id: string;
  name: string;
  description: string;
  chars: number;
  has_extra_files: boolean;
  warnings: string[];
  status: ClaudeSkillStatus;
}

export interface ClaudeConnectionField { name: string; secret: boolean }

export interface ClaudeConnectionRow {
  id: string;
  server: string;
  scope: string;
  transport: "stdio" | "http" | "unknown";
  supported: boolean;
  reason?: string;
  command_line?: string;
  url?: string;
  fields: ClaudeConnectionField[];
  warnings: string[];
  stored_fields: string[];
  status: ClaudeConnectionStatus;
}

export interface ClaudeSkipped { kind: "skill" | "connection"; name: string; reason: string }

export interface ClaudeSettingsList {
  skills: ClaudeSkillRow[];
  connections: ClaudeConnectionRow[];
  skipped: ClaudeSkipped[];
  truncated: boolean;
  digest: string;
}

export interface ClaudeItemResult { id: string; ok: boolean; skill_id?: string; name?: string; error?: string }
export interface ClaudeImportResult { skills: ClaudeItemResult[]; connections: ClaudeItemResult[] }

export interface ClaudeBodyLine { text: string; cut?: true; chars?: number }
export interface ClaudeSkillBody {
  id: string;
  body_lines: ClaudeBodyLine[];
  body_truncated: boolean;
  more_lines: number;
  not_fully_shown: boolean;
}

export function fetchClaudeSettings(): Promise<ClaudeSettingsList> {
  return apiJson<ClaudeSettingsList>("backend", "GET", "/claude-settings", undefined, LIST_TIMEOUT_MS);
}

export function fetchClaudeSkillBody(id: string): Promise<ClaudeSkillBody> {
  return apiJson<ClaudeSkillBody>("backend", "GET", `/claude-settings/skills/${encodeURIComponent(id)}`, undefined, LIST_TIMEOUT_MS);
}

export function importClaudeSettings(body: ClaudeImportBody): Promise<ClaudeImportResult> {
  return apiJson<ClaudeImportResult>("backend", "POST", "/claude-settings/import", body, IMPORT_TIMEOUT_MS);
}

export interface ClaudeImportBody {
  digest: string;
  skills: string[];
  connections: { id: string; values?: Record<string, string>; use_stored?: string[] }[];
}

// Düz bir cümle: 403 / 404 ayrı söylenir, gerisi backend'in kendi cümlesi.
export function claudeSettingsErrorText(error: unknown): string {
  if (error instanceof ApiError) {
    if (error.status === 403) return t("Claude Code ayarları yalnız bu bilgisayardaki uygulamadan okunabilir.");
    if (error.status === 404) return t("Bu sürüm Claude Code aktarımını desteklemiyor.");
    try {
      const parsed = JSON.parse(error.body) as { message?: unknown };
      if (typeof parsed.message === "string" && parsed.message) return parsed.message;
    } catch {
      // gövde JSON değil: genel cümleye düş, gövdeyi gösterme
    }
    return error.status === 0 ? t("Amadeus servisine ulaşılamadı.") : t("İstek tamamlanamadı.");
  }
  return t("İstek tamamlanamadı.");
}

export const isChangedError = (error: unknown): boolean => error instanceof ApiError && error.status === 409;

/** Bir bağlantı için seçim: dosyadaki değerle mi, yazılan değerle mi. */
export interface ConnectionChoice {
  // Dosyadaki değeri kullanılacak alanlar (varsayılan: dosyada değeri olan her alan).
  useStored: Record<string, boolean>;
  values: Record<string, string>;
}

export function initialChoice(row: ClaudeConnectionRow): ConnectionChoice {
  return {
    useStored: Object.fromEntries(row.stored_fields.map((name) => [name, true])),
    values: Object.fromEntries(row.fields.filter((f) => !row.stored_fields.includes(f.name)).map((f) => [f.name, ""])),
  };
}

export const skillSelectable = (row: ClaudeSkillRow): boolean => row.status === "yeni" || row.status === "ad_cakisiyor";
export const connectionSelectable = (row: ClaudeConnectionRow): boolean => row.supported && row.status === "yeni";

/** Dosyadaki değer yalnız adıyla istenir; boş alan gönderilmez. */
export function importBody(
  list: ClaudeSettingsList,
  skillIds: ReadonlySet<string>,
  connectionIds: ReadonlySet<string>,
  choices: Readonly<Record<string, ConnectionChoice>>,
): ClaudeImportBody {
  return {
    digest: list.digest,
    skills: list.skills.filter((row) => skillIds.has(row.id) && skillSelectable(row)).map((row) => row.id),
    connections: list.connections.filter((row) => connectionIds.has(row.id) && connectionSelectable(row)).map((row) => {
      const choice = choices[row.id] ?? initialChoice(row);
      const useStored = row.stored_fields.filter((name) => choice.useStored[name] !== false);
      const values: Record<string, string> = {};
      for (const field of row.fields) {
        if (useStored.includes(field.name)) continue;
        const typed = choice.values[field.name] ?? "";
        if (typed !== "") values[field.name] = typed;
      }
      return { id: row.id, ...(Object.keys(values).length > 0 ? { values } : {}), ...(useStored.length > 0 ? { use_stored: useStored } : {}) };
    }),
  };
}

export interface ResultSummary {
  added: number;
  failed: { id: string; name: string; error: string }[];
  // Eklendi ama bağlantı için bir giriş ya da değer gerekiyor: gizli alanı boş kaldı.
  needsValue: string[];
  // Adres bağlantısı, başlıkta anahtar yok: Claude Code'da tarayıcıyla giriş yapılmış olabilir; burada ayrıca girmek gerekir.
  needsSignIn: string[];
}

export function summarize(list: ClaudeSettingsList, result: ClaudeImportResult, body: ClaudeImportBody): ResultSummary {
  const skillName = new Map(list.skills.map((row) => [row.id, row.name]));
  const connectionRow = new Map(list.connections.map((row) => [row.id, row]));
  const failed = [
    ...result.skills.filter((r) => !r.ok).map((r) => ({ id: r.id, name: skillName.get(r.id) ?? r.id, error: r.error ?? t("Eklenemedi.") })),
    ...result.connections.filter((r) => !r.ok).map((r) => ({ id: r.id, name: connectionRow.get(r.id)?.server ?? r.id, error: r.error ?? t("Eklenemedi.") })),
  ];
  const sent = new Map(body.connections.map((item) => [item.id, item]));
  const needsValue: string[] = [];
  const needsSignIn: string[] = [];
  for (const item of result.connections.filter((r) => r.ok)) {
    const row = connectionRow.get(item.id);
    const given = sent.get(item.id);
    if (!row) continue;
    const empty = row.fields.some((f) => f.secret && !(given?.use_stored ?? []).includes(f.name) && !(given?.values?.[f.name]));
    if (empty) needsValue.push(row.server);
    else if (row.transport === "http" && row.fields.length === 0) needsSignIn.push(row.server);
  }
  return { added: result.skills.filter((r) => r.ok).length + result.connections.filter((r) => r.ok).length, failed, needsValue, needsSignIn };
}

/** Başarıyla eklenen becerilerin kimlikleri (bota verilecekler). */
export const addedSkills = (result: ClaudeImportResult): { id: string; name: string }[] =>
  result.skills.filter((r) => r.ok && r.skill_id).map((r) => ({ id: r.skill_id as string, name: r.name ?? r.id }));
