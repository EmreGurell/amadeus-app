import { exploreActivity, isExploreTool, isWorkflowTool, workflowActivity, type TranscriptItem } from '@amadeus/chat-core';

export type ActivityKind = 'command' | 'read' | 'search' | 'edit' | 'web' | 'mcp' | 'other';

// Desktop apps/dashboard-v2/src/lib/tool-activity.ts (0b676e13, 4eb677b7), ported verbatim.
// Amadeus's own MCP bridge. Since H1.2 its file reader is mcp__amadeus__Read (was read_file),
// so a bridged "read" is a file read, unlike another server's generic "read".
const AMADEUS_BRIDGE_PREFIX = 'mcp__amadeus__';

// An external MCP tool under Amadeus's mediation alias (ext_<24 hex>_<tool>): the native main chat names it
// so (H3.6h), the bridge as mcp__amadeus__ext_…. Its name says nothing about what it does.
const EXTERNAL_ALIAS = /^(mcp__amadeus__)?ext_[0-9a-f]{24}_/;

// H8.4a: the LSP tool's label follows its operation.
const LSP_LABELS: Record<string, string> = {
  definition: 'Tanıma gitti',
  references: 'Kullanımları buldu',
  diagnostics: 'Kod hatalarına baktı',
};

// H9.1a: the Browser tool. An address is shown by its host only; what a page says never reaches the label.
const BROWSER_LABELS: Record<string, string> = {
  read: 'Sayfayı okudu',
  scroll: 'Sayfayı kaydırdı',
  screenshot: 'Sayfanın görüntüsünü aldı',
  back: 'Önceki sayfaya döndü',
  close: 'Tarayıcıyı kapattı',
  // BrowserAct (H9.1b).
  click: 'Sayfada tıkladı',
  fill: 'Formu doldurdu',
  key: 'Sayfada tuşa bastı',
  upload: 'Siteye dosya verdi',
  download: 'Siteden dosya indirdi',
};

function browserLabel(input: unknown): string {
  const fields = input && typeof input === 'object' && !Array.isArray(input) ? input as Record<string, unknown> : {};
  const action = typeof fields.action === 'string' ? fields.action : '';
  if (action === 'open') {
    const host = typeof fields.url === 'string' ? /^\s*https?:\/\/([^/?#@\s]{1,100})(?:[/?#]|\s*$)/i.exec(fields.url)?.[1] : undefined;
    return host ? `Siteyi açtı: ${host}` : fields.link ? 'Bağlantıyı açtı' : 'Siteyi açtı';
  }
  return (Object.prototype.hasOwnProperty.call(BROWSER_LABELS, action) ? BROWSER_LABELS[action] : undefined) ?? 'Tarayıcıyı kullandı';
}

// H9.1g: the Computer tools. The app's name is the bot's own word for it; what a window says never reaches the label.
const COMPUTER_LABELS: Record<string, string> = {
  apps: 'Kullanabildiği uygulamalara baktı',
  open: 'Uygulamayı açtı',
  read: 'Uygulama penceresini okudu',
  screenshot: 'Pencerenin görüntüsünü aldı',
  // Computer reads its names, ComputerAct runs an item.
  menu: 'Uygulamanın menüsünü kullandı',
  // ComputerAct.
  point: 'Uygulamada bir noktaya bastı',
  press: 'Uygulamada bir düğmeye bastı',
  fill: 'Uygulamada alan doldurdu',
  key: 'Uygulamada tuşa bastı',
  scroll: 'Uygulama penceresini kaydırdı',
};

function computerLabel(input: unknown): string {
  const fields = input && typeof input === 'object' && !Array.isArray(input) ? input as Record<string, unknown> : {};
  const action = typeof fields.action === 'string' ? fields.action : '';
  const app = typeof fields.app === 'string' ? fields.app.replace(/\s+/g, ' ').trim().slice(0, 60) : '';
  const label = (Object.prototype.hasOwnProperty.call(COMPUTER_LABELS, action) ? COMPUTER_LABELS[action] : undefined) ?? 'Bilgisayarı kullandı';
  return app ? `${label}: ${app}` : label;
}

function lspLabel(input: unknown): string {
  const op = input && typeof input === 'object' && !Array.isArray(input) ? (input as Record<string, unknown>).operation : undefined;
  return (typeof op === 'string' && Object.prototype.hasOwnProperty.call(LSP_LABELS, op) ? LSP_LABELS[op] : undefined) ?? 'Kod dilini sordu';
}

// Only classify names with known semantics. Unknown MCP calls retain a neutral label.
export function toolActivity(item: TranscriptItem): { kind: ActivityKind; label: string; description?: string } {
  const name = (item.tool ?? '').toLowerCase();
  const suffix = name.split('__').at(-1) ?? '';
  let kind: ActivityKind = 'other';
  let label = 'Araç kullan';
  if (EXTERNAL_ALIAS.test(name)) {
    kind = 'mcp'; label = 'Bağlı aracı kullan';
  } else if (isExploreTool(name)) {
    // H6.3b: the project search; the words live in the shared package (desktop and phone say the same).
    const explore = exploreActivity(item);
    return { kind: 'search', label: explore.label, ...(explore.description ? { description: explore.description } : {}) };
  } else if (isWorkflowTool(name)) {
    // H7.4a: the model's own program over the read tools; same words as the desktop.
    return { kind: 'search', ...workflowActivity(item) };
  } else if (['bash', 'command_execution', 'exec_command'].includes(suffix)) {
    kind = 'command'; label = 'Komut çalıştır';
  } else if (suffix === 'read_file' || (suffix === 'read' && (!name.startsWith('mcp__') || name.startsWith(AMADEUS_BRIDGE_PREFIX)))) {
    kind = 'read'; label = 'Dosya oku';
  } else if (suffix === 'read') {
    kind = 'read'; label = 'İçeriği oku';
  } else if (suffix === 'readmediafile' && (!name.startsWith('mcp__') || name.startsWith(AMADEUS_BRIDGE_PREFIX))) {
    // H2.9a: an image read; same quiet row as Read, no thumbnail (the bytes never reach the client).
    kind = 'read'; label = 'Görseli oku';
  } else if (['grep', 'glob', 'search_files', 'list_files'].includes(suffix)) {
    kind = 'search'; label = 'Dosyalarda ara';
  } else if (suffix === 'search') {
    kind = 'search'; label = 'Arama yap';
  } else if (['edit', 'edit_file', 'multiedit', 'write', 'write_file', 'apply_patch'].includes(suffix)) {
    kind = 'edit'; label = 'Dosyayı düzenle';
  } else if (['websearch', 'web_search', 'webfetch', 'web_fetch', 'web_run'].includes(suffix)) {
    kind = 'web'; label = "Web'de araştır";
  } else if (name === 'skill') {
    // H2.9c: the native loop's Skill tool (also Claude Code's own on a CLI turn): the label names the
    // skill; the loaded instructions stay in the row's expandable result.
    const skill = item.input && typeof item.input === 'object' && !Array.isArray(item.input)
      ? (item.input as Record<string, unknown>).skill : undefined;
    const skillName = typeof skill === 'string' ? skill.replace(/\s+/g, ' ').trim().slice(0, 80) : '';
    kind = 'read'; label = skillName ? `Skill yüklendi: ${skillName}` : 'Skill yükle';
  } else if (suffix === 'listavailablepluginstoinstall' && (!name.startsWith('mcp__') || name.startsWith(AMADEUS_BRIDGE_PREFIX))) {
    // H8.2-5b: the read-only look at the plugin lists the person registered.
    kind = 'search'; label = 'Eklenti listelerine baktı';
  } else if ((suffix === 'browser' || suffix === 'browseract') && (!name.startsWith('mcp__') || name.startsWith(AMADEUS_BRIDGE_PREFIX))) {
    kind = 'web'; label = browserLabel(item.input);
  } else if ((suffix === 'computer' || suffix === 'computeract') && (!name.startsWith('mcp__') || name.startsWith(AMADEUS_BRIDGE_PREFIX))) {
    kind = 'read'; label = computerLabel(item.input);
  } else if (suffix === 'lsp' && (!name.startsWith('mcp__') || name.startsWith(AMADEUS_BRIDGE_PREFIX))) {
    // H8.4a: code intelligence over the language servers; read only.
    kind = 'search'; label = lspLabel(item.input);
  } else if (suffix === 'listmcpresourcestool' && (!name.startsWith('mcp__') || name.startsWith(AMADEUS_BRIDGE_PREFIX))) {
    // H8.3: the model looking at the resources its connectors offer.
    kind = 'search'; label = 'Bağlı kaynaklara baktı';
  } else if (suffix === 'readmcpresourcetool' && (!name.startsWith('mcp__') || name.startsWith(AMADEUS_BRIDGE_PREFIX))) {
    // H8.3: one resource read from a connector.
    kind = 'read'; label = 'Bağlı kaynağı okudu';
  } else if (['taskcreate', 'taskget', 'tasklist', 'taskupdate'].includes(name)) {
    // H2.9f: the native main chat's task list (Claude Code's names); TaskStop (background jobs) is not one.
    label = taskLabel(name, item.input);
  } else if (name === 'toolsearch') {
    // H2.9d: the native main chat searching its deferred external tools; the schemas stay in the result.
    const query = oneLine((item.input as Record<string, unknown> | undefined)?.query);
    kind = 'search'; label = query ? `Araç ara: ${query}` : 'Araç ara';
  } else if (name === 'calltool') {
    // H2.9d: a deferred external tool called through CallTool: the row names the target, as the event's target
    // ("connector / tool") when the transcript keeps it, else the tool part of the alias the model named.
    kind = 'mcp'; label = callToolLabel(item);
  } else if (name.startsWith('mcp__')) {
    kind = 'mcp'; label = 'Bağlı aracı kullan';
  }
  const input = item.input && typeof item.input === 'object' && !Array.isArray(item.input)
    ? item.input as Record<string, unknown> : null;
  const value = [input?.description, ...(kind === 'command' ? [input?.justification] : [])].find((field) =>
    typeof field === 'string' && field.trim().length > 0);
  const description = typeof value === 'string' ? value.replace(/\s+/g, ' ').trim().slice(0, 240) : undefined;
  return { kind, label, ...(description ? { description } : {}) };
}

// A string field folded to one line and cut; '' for anything else.
function oneLine(value: unknown, max = 80): string {
  return typeof value === 'string' ? value.replace(/\s+/g, ' ').trim().slice(0, max) : '';
}

// CallTool's row: 'Bağlı aracı kullan: <connector> / <tool>' from the event's target, else the alias's tool part.
function callToolLabel(item: TranscriptItem): string {
  const target = (item as unknown as { target?: { connector?: unknown; name?: unknown } }).target;
  const connector = oneLine(target?.connector, 64);
  const server = oneLine(target?.name);
  if (server) return `Bağlı aracı kullan: ${connector ? `${connector} / ` : ''}${server}`;
  const input = item.input && typeof item.input === 'object' && !Array.isArray(item.input)
    ? item.input as Record<string, unknown> : {};
  const tool = oneLine(input.name).replace(EXTERNAL_ALIAS, '');
  return tool ? `Bağlı aracı kullan: ${tool}` : 'Bağlı aracı kullan';
}

// The task list row's label: the subject of a new task, the id of the one read or changed.
function taskLabel(name: string, raw: unknown): string {
  const input = raw && typeof raw === 'object' && !Array.isArray(raw) ? raw as Record<string, unknown> : {};
  const id = typeof input.taskId === 'string' || typeof input.taskId === 'number' ? String(input.taskId).trim().slice(0, 20) : '';
  const ref = id ? `: #${id}` : '';
  switch (name) {
    case 'taskcreate': {
      const subject = typeof input.subject === 'string' ? input.subject.replace(/\s+/g, ' ').trim().slice(0, 80) : '';
      return subject ? `Görev ekle: ${subject}` : 'Görev ekle';
    }
    case 'taskget':
      return `Görevi oku${ref}`;
    case 'tasklist':
      return 'Görev listesini oku';
  }
  const verb = input.status === 'in_progress' ? 'Görevi başlat' : input.status === 'completed' ? 'Görevi tamamla'
    : input.status === 'deleted' ? 'Görevi sil' : 'Görevi güncelle';
  return verb + ref;
}
