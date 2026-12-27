import { exploreActivity, isExploreTool } from "@amadeus/chat-core/explore-activity";
import { isWorkflowTool, workflowActivity } from "@amadeus/chat-core/workflow-activity";
import type { TranscriptItem } from "@/lib/transcript";
import { t } from "@amadeus/chat-core/i18n";

export type ActivityKind = "command" | "read" | "search" | "edit" | "web" | "mcp" | "other";

// Amadeus's own MCP bridge. Since H1.2 its file reader is mcp__amadeus__Read (was read_file),
// so a bridged "read" is a file read, unlike another server's generic "read".
const AMADEUS_BRIDGE_PREFIX = "mcp__amadeus__";

// An external MCP tool under Amadeus's mediation alias (ext_<24 hex>_<tool>): the native main chat names it
// so (H3.6h), the bridge as mcp__amadeus__ext_…. Its name says nothing about what it does.
const EXTERNAL_ALIAS = /^(mcp__amadeus__)?ext_[0-9a-f]{24}_/;

// The Gmail connector's own tools. The alias keeps 21 characters of the tool name (ext_ + 24 hex + _ + name must fit
// the 50 of internal/mcpmediation MaxAliasLength): a longer name reaches here cut, with a hash at its end
// (gmail_unanswered_senders is gmail_unanswer_<hash>), a shorter one whole. gmail_outbox_files (18) and
// gmail_send_new (14) fit whole.
const GMAIL_LABELS: [RegExp, ActivityKind, string][] = [
  [/_gmail_outbox_files$/, "search", t("Eklenebilecek dosyalara bak")],
  [/_gmail_send_new$/, "mcp", t("Yeni mail gönder")],
  [/_gmail_search$/, "search", t("Maillerde ara")],
  [/_gmail_read$/, "read", t("Maili oku")],
  [/_gmail_unanswer/, "search", t("Cevapsız göndericileri bul")],
  [/_gmail_trash_senders$/, "mcp", t("Mailleri çöpe taşı")],
  [/_gmail_untrash$/, "mcp", t("Mailleri geri al")],
  [/_gmail_send_reply$/, "mcp", t("Maile yanıt gönder")],
];

// H6.1b+c: the inviting agent's sub-agent lifecycle tools (lower-cased name).
const AGENT_LIFECYCLE_LABELS: Record<string, string> = {
  listagents: t("Yardımcı botlar listelendi"),
  interruptagent: t("Yardımcı bot durduruldu"),
  closeagent: t("Yardımcı bot kapatıldı"),
  resumeagent: t("Yardımcı bot sürdürüldü"),
};

function agentLifecycleLabel(suffix: string): string | undefined {
  return AGENT_LIFECYCLE_LABELS[suffix];
}

// H8.4a: the LSP tool's label follows its operation.
const LSP_LABELS: Record<string, string> = {
  definition: t("Tanıma gitti"),
  references: t("Kullanımları buldu"),
  diagnostics: t("Kod hatalarına baktı"),
};

// H4.4c: the person's own notes; writing follows the action.
const NOTE_LABELS: Record<string, string> = { create: t("Not oluşturdu"), append: t("Nota ekledi"), replace: t("Notu değiştirdi"), delete: t("Notu sildi") };

function noteActivity(suffix: string, input: unknown): { kind: ActivityKind; label: string } | null {
  if (suffix === "memorysearch") return { kind: "search", label: t("Notlarda ara") };
  const field = (key: string) => oneLine((input && typeof input === "object" ? input as Record<string, unknown> : {})[key], 200);
  const name = (field("path").split(/[\\/]/).at(-1) ?? "").replace(/\.md$/i, "");
  const named = (label: string) => name ? `${label}: ${name}` : label;
  if (suffix === "memoryread") return { kind: "read", label: named(t("Notu oku")) };
  if (suffix !== "memorywrite") return null;
  const action = field("action");
  return { kind: "edit", label: named(Object.prototype.hasOwnProperty.call(NOTE_LABELS, action) ? NOTE_LABELS[action] : t("Not yaz")) };
}

// H9.1a: the Browser tool. An address is shown by its host only; what a page says never reaches the label.
const BROWSER_LABELS: Record<string, string> = {
  read: t("Sayfayı okudu"),
  scroll: t("Sayfayı kaydırdı"),
  screenshot: t("Sayfanın görüntüsünü aldı"),
  back: t("Önceki sayfaya döndü"),
  close: t("Tarayıcıyı kapattı"),
  // BrowserAct (H9.1b).
  click: t("Sayfada tıkladı"),
  fill: t("Formu doldurdu"),
  key: t("Sayfada tuşa bastı"),
  upload: t("Siteye dosya verdi"),
  download: t("Siteden dosya indirdi"),
};

function browserLabel(input: unknown): string {
  const fields = input && typeof input === "object" && !Array.isArray(input) ? input as Record<string, unknown> : {};
  const action = typeof fields.action === "string" ? fields.action : "";
  if (action === "open") {
    const host = typeof fields.url === "string" ? /^\s*https?:\/\/([^/?#@\s]{1,100})(?:[/?#]|\s*$)/i.exec(fields.url)?.[1] : undefined;
    return host ? t("Siteyi açtı: {host}", { host }) : fields.link ? t("Bağlantıyı açtı") : t("Siteyi açtı");
  }
  return Object.prototype.hasOwnProperty.call(BROWSER_LABELS, action) ? BROWSER_LABELS[action] : t("Tarayıcıyı kullandı");
}

// H9.1g: the Computer tools. The app's name is the bot's own word for it; what a window says never reaches the label.
const COMPUTER_LABELS: Record<string, string> = {
  apps: t("Kullanabildiği uygulamalara baktı"),
  open: t("Uygulamayı açtı"),
  read: t("Uygulama penceresini okudu"),
  screenshot: t("Pencerenin görüntüsünü aldı"),
  // Computer reads its names, ComputerAct runs an item.
  menu: t("Uygulamanın menüsünü kullandı"),
  // ComputerAct.
  point: t("Uygulamada bir noktaya bastı"),
  press: t("Uygulamada bir düğmeye bastı"),
  fill: t("Uygulamada alan doldurdu"),
  key: t("Uygulamada tuşa bastı"),
  scroll: t("Uygulama penceresini kaydırdı"),
};

function computerLabel(input: unknown): string {
  const fields = input && typeof input === "object" && !Array.isArray(input) ? input as Record<string, unknown> : {};
  const action = typeof fields.action === "string" ? fields.action : "";
  const app = typeof fields.app === "string" ? fields.app.replace(/\s+/g, " ").trim().slice(0, 60) : "";
  const label = (Object.prototype.hasOwnProperty.call(COMPUTER_LABELS, action) ? COMPUTER_LABELS[action] : undefined) ?? t("Bilgisayarı kullandı");
  return app ? `${label}: ${app}` : label;
}

function lspLabel(input: unknown): string {
  const op = input && typeof input === "object" && !Array.isArray(input) ? (input as Record<string, unknown>).operation : undefined;
  return (typeof op === "string" && Object.prototype.hasOwnProperty.call(LSP_LABELS, op) ? LSP_LABELS[op] : undefined) ?? t("Kod dilini sordu");
}

// Only classify names with known semantics. Unknown MCP calls retain a neutral label.
export function toolActivity(item: TranscriptItem): { kind: ActivityKind; label: string; description?: string } {
  const name = (item.tool ?? "").toLowerCase();
  const suffix = name.split("__").at(-1) ?? "";
  let kind: ActivityKind = "other";
  let label = t("Araç kullan");
  if (EXTERNAL_ALIAS.test(name)) {
    const gmail = GMAIL_LABELS.find(([pattern]) => pattern.test(name));
    kind = gmail?.[1] ?? "mcp"; label = gmail?.[2] ?? t("Bağlı aracı kullan");
  } else if (isExploreTool(name)) {
    // H6.3b: the project search; the row names the query and, once done, says what came of it.
    const explore = exploreActivity(item);
    return { kind: "search", label: explore.label, ...(explore.description ? { description: explore.description } : {}) };
  } else if (isWorkflowTool(name)) {
    // H7.4a: the model's own program over the read tools; the row names it and, once done, counts its calls.
    return { kind: "search", ...workflowActivity(item) };
  } else if (noteActivity(suffix, item.input) && (!name.startsWith("mcp__") || name.startsWith(AMADEUS_BRIDGE_PREFIX))) {
    ({ kind, label } = noteActivity(suffix, item.input)!);
  } else if (suffix === "waitagent" && (!name.startsWith("mcp__") || name.startsWith(AMADEUS_BRIDGE_PREFIX))) {
    label = t("Yardımcı bot bekleniyor");
  } else if (suffix === "returnresult" && (!name.startsWith("mcp__") || name.startsWith(AMADEUS_BRIDGE_PREFIX))) {
    label = t("Sonuç verildi");
  } else if (agentLifecycleLabel(suffix) && (!name.startsWith("mcp__") || name.startsWith(AMADEUS_BRIDGE_PREFIX))) {
    label = agentLifecycleLabel(suffix) ?? label;
  } else if (["bash", "command_execution", "exec_command"].includes(suffix)) {
    kind = "command"; label = t("Komut çalıştır");
  } else if (suffix === "read_file" || (suffix === "read" && (!name.startsWith("mcp__") || name.startsWith(AMADEUS_BRIDGE_PREFIX)))) {
    kind = "read"; label = t("Dosya oku");
  } else if (suffix === "read") {
    kind = "read"; label = t("İçeriği oku");
  } else if (suffix === "readmediafile" && (!name.startsWith("mcp__") || name.startsWith(AMADEUS_BRIDGE_PREFIX))) {
    // H2.9a: an image read; same quiet row as Read, no thumbnail (the bytes never reach the client).
    kind = "read"; label = t("Görseli oku");
  } else if (["grep", "glob", "search_files", "list_files"].includes(suffix)) {
    kind = "search"; label = t("Dosyalarda ara");
  } else if (suffix === "search") {
    kind = "search"; label = t("Arama yap");
  } else if (["edit", "edit_file", "multiedit", "write", "write_file", "apply_patch"].includes(suffix)) {
    kind = "edit"; label = t("Dosyayı düzenle");
  } else if (["websearch", "web_search", "webfetch", "web_fetch", "web_run"].includes(suffix)) {
    kind = "web"; label = t("Web'de araştır");
  } else if (name === "skill") {
    // H2.9c: the native loop's Skill tool (also Claude Code's own on a CLI turn): the label names the
    // skill; the loaded instructions stay in the row's expandable result.
    const skill = item.input && typeof item.input === "object" && !Array.isArray(item.input)
      ? (item.input as Record<string, unknown>).skill : undefined;
    const skillName = typeof skill === "string" ? skill.replace(/\s+/g, " ").trim().slice(0, 80) : "";
    kind = "read"; label = skillName ? t("Beceri yüklendi: {skillName}", { skillName }) : t("Beceri yükle");
  } else if (suffix === "listavailablepluginstoinstall" && (!name.startsWith("mcp__") || name.startsWith(AMADEUS_BRIDGE_PREFIX))) {
    // H8.2-5b: the read-only look at the plugin lists the person registered.
    kind = "search"; label = t("Eklenti listelerine baktı");
  } else if ((suffix === "browser" || suffix === "browseract") && (!name.startsWith("mcp__") || name.startsWith(AMADEUS_BRIDGE_PREFIX))) {
    kind = "web"; label = browserLabel(item.input);
  } else if ((suffix === "computer" || suffix === "computeract") && (!name.startsWith("mcp__") || name.startsWith(AMADEUS_BRIDGE_PREFIX))) {
    kind = "read"; label = computerLabel(item.input);
  } else if (suffix === "lsp" && (!name.startsWith("mcp__") || name.startsWith(AMADEUS_BRIDGE_PREFIX))) {
    // H8.4a: code intelligence over the language servers; read only.
    kind = "search"; label = lspLabel(item.input);
  } else if (suffix === "listmcpresourcestool" && (!name.startsWith("mcp__") || name.startsWith(AMADEUS_BRIDGE_PREFIX))) {
    // H8.3: the model looking at the resources its connectors offer.
    kind = "search"; label = t("Bağlı kaynaklara baktı");
  } else if (suffix === "readmcpresourcetool" && (!name.startsWith("mcp__") || name.startsWith(AMADEUS_BRIDGE_PREFIX))) {
    // H8.3: one resource read from a connector.
    kind = "read"; label = t("Bağlı kaynağı okudu");
  } else if (["taskcreate", "taskget", "tasklist", "taskupdate"].includes(name)) {
    // H2.9f: the native main chat's task list (Claude Code's names); TaskStop (background jobs) is not one.
    label = taskLabel(name, item.input);
  } else if (name === "toolsearch") {
    // H2.9d: the native main chat searching its deferred external tools; the schemas stay in the result.
    const query = oneLine((item.input as Record<string, unknown> | undefined)?.query);
    kind = "search"; label = query ? t("Araç ara: {query}", { query }) : t("Araç ara");
  } else if (name === "calltool") {
    // H2.9d: a deferred external tool called through CallTool: the row names the target, as the event's target
    // ("connector / tool") when the transcript keeps it, else the tool part of the alias the model named.
    kind = "mcp"; label = callToolLabel(item);
  } else if (name.startsWith("mcp__")) {
    kind = "mcp"; label = t("Bağlı aracı kullan");
  }
  const input = item.input && typeof item.input === "object" && !Array.isArray(item.input)
    ? item.input as Record<string, unknown> : null;
  const value = [input?.description, ...(kind === "command" ? [input?.justification] : [])].find((field) =>
    typeof field === "string" && field.trim().length > 0);
  const description = typeof value === "string" ? value.replace(/\s+/g, " ").trim().slice(0, 240) : undefined;
  return { kind, label, ...(description ? { description } : {}) };
}

// A string field folded to one line and cut; "" for anything else.
function oneLine(value: unknown, max = 80): string {
  return typeof value === "string" ? value.replace(/\s+/g, " ").trim().slice(0, max) : "";
}

// CallTool's row: "Bağlı aracı kullan: <connector> / <tool>" from the event's target, else the alias's tool part.
function callToolLabel(item: TranscriptItem): string {
  const target = (item as unknown as { target?: { connector?: unknown; name?: unknown } }).target;
  const connector = oneLine(target?.connector, 64);
  const server = oneLine(target?.name);
  if (server) return t("Bağlı aracı kullan: {part}{server}", { part: connector ? `${connector} / ` : "", server });
  const input = item.input && typeof item.input === "object" && !Array.isArray(item.input)
    ? item.input as Record<string, unknown> : {};
  const tool = oneLine(input.name).replace(EXTERNAL_ALIAS, "");
  return tool ? t("Bağlı aracı kullan: {tool}", { tool }) : t("Bağlı aracı kullan");
}

// The task list row's label: the subject of a new task, the id of the one read or changed.
function taskLabel(name: string, raw: unknown): string {
  const input = raw && typeof raw === "object" && !Array.isArray(raw) ? raw as Record<string, unknown> : {};
  const id = typeof input.taskId === "string" || typeof input.taskId === "number" ? String(input.taskId).trim().slice(0, 20) : "";
  const ref = id ? `: #${id}` : "";
  switch (name) {
    case "taskcreate": {
      const subject = typeof input.subject === "string" ? input.subject.replace(/\s+/g, " ").trim().slice(0, 80) : "";
      return subject ? t("Görev ekle: {subject}", { subject }) : t("Görev ekle");
    }
    case "taskget":
      return t("Görevi oku{ref}", { ref });
    case "tasklist":
      return t("Görev listesini oku");
  }
  const verb = input.status === "in_progress" ? t("Görevi başlat") : input.status === "completed" ? t("Görevi tamamla")
    : input.status === "deleted" ? t("Görevi sil") : t("Görevi güncelle");
  return verb + ref;
}
