import { describe, expect, it } from "vitest";
import { toolActivity } from "@/lib/tool-activity";

describe("tool activity descriptions", () => {
  it.each([
    ["Bash", "command", "Komut çalıştır"],
    ["exec_command", "command", "Komut çalıştır"],
    ["mcp__calendar__search", "search", "Arama yap"],
    ["mcp__docs__read", "read", "İçeriği oku"],
    ["mcp__service__read_file", "read", "Dosya oku"],
    ["Grep", "search", "Dosyalarda ara"],
    ["Edit", "edit", "Dosyayı düzenle"],
    ["WebSearch", "web", "Web'de araştır"],
    ["mcp__service__custom", "mcp", "Bağlı aracı kullan"],
    // H3.6h: the native main chat's external MCP alias, and the same alias on the bridge.
    ["ext_0123456789abcdef01234567_search", "mcp", "Bağlı aracı kullan"],
    ["ext_0123456789abcdef01234567_read", "mcp", "Bağlı aracı kullan"],
    ["mcp__amadeus__ext_0123456789abcdef01234567_bash", "mcp", "Bağlı aracı kullan"],
    ["ext_short_read", "other", "Araç kullan"],
    ["unknown", "other", "Araç kullan"],
    ["WaitAgent", "other", "Yardımcı bot bekleniyor"],
    ["mcp__amadeus__WaitAgent", "other", "Yardımcı bot bekleniyor"],
    ["ReturnResult", "other", "Sonuç verildi"],
    ["mcp__amadeus__ReturnResult", "other", "Sonuç verildi"],
    // H6.1b+c: the inviting side's lifecycle tools, bare and on the Amadeus bridge.
    ["ListAgents", "other", "Yardımcı botlar listelendi"],
    ["mcp__amadeus__ListAgents", "other", "Yardımcı botlar listelendi"],
    ["InterruptAgent", "other", "Yardımcı bot durduruldu"],
    ["mcp__amadeus__InterruptAgent", "other", "Yardımcı bot durduruldu"],
    ["CloseAgent", "other", "Yardımcı bot kapatıldı"],
    ["mcp__amadeus__CloseAgent", "other", "Yardımcı bot kapatıldı"],
    ["ResumeAgent", "other", "Yardımcı bot sürdürüldü"],
    ["mcp__amadeus__ResumeAgent", "other", "Yardımcı bot sürdürüldü"],
    // Another server's tool of the same name is not ours.
    ["mcp__other__ListAgents", "mcp", "Bağlı aracı kullan"],
  ])("classifies %s from its actual tool name", (tool, kind, label) => {
    expect(toolActivity({ id: "1", kind: "tool", tool })).toEqual({ kind, label });
  });

  it("uses a bounded purpose field and leaves raw commands in details", () => {
    expect(toolActivity({ id: "1", kind: "tool", tool: "Bash", input: {
      command: "secret command", description: "  Testleri\n çalıştırıyorum  ",
    } })).toEqual({ kind: "command", label: "Komut çalıştır", description: "Testleri çalıştırıyorum" });
    expect(toolActivity({ id: "2", kind: "tool", tool: "Bash", input: { command: "raw" } }).description).toBeUndefined();
    expect(toolActivity({ id: "4", kind: "tool", tool: "mcp__chat__send_message", input: {
      message: "Message body", title: "Document title", justification: "Not a purpose for this tool",
    } }).description).toBeUndefined();
    expect(toolActivity({ id: "5", kind: "tool", tool: "exec_command", input: {
      cmd: "echo ok", justification: "Run the checks",
    } }).description).toBe("Run the checks");
    expect(toolActivity({ id: "3", kind: "tool", input: { description: "a".repeat(300) } }).description).toHaveLength(240);
  });
});

// H1.2 renamed Amadeus's native tools (read_file -> Read, ...). Old chats keep the old names,
// so both spellings, bare and bridged, must land in the same bucket.
describe("Amadeus tool names before and after H1.2", () => {
  it.each([
    ["read_file", "mcp__amadeus__read_file", "Read", "mcp__amadeus__Read", "read", "Dosya oku"],
    ["bash", "mcp__amadeus__bash", "Bash", "mcp__amadeus__Bash", "command", "Komut çalıştır"],
    ["grep", "mcp__amadeus__grep", "Grep", "mcp__amadeus__Grep", "search", "Dosyalarda ara"],
    ["glob", "mcp__amadeus__glob", "Glob", "mcp__amadeus__Glob", "search", "Dosyalarda ara"],
    ["write_file", "mcp__amadeus__write_file", "Write", "mcp__amadeus__Write", "edit", "Dosyayı düzenle"],
    ["edit_file", "mcp__amadeus__edit_file", "Edit", "mcp__amadeus__Edit", "edit", "Dosyayı düzenle"],
    ["web_fetch", "mcp__amadeus__web_fetch", "WebFetch", "mcp__amadeus__WebFetch", "web", "Web'de araştır"],
  ] as const)("%s / %s / %s / %s", (...row) => {
    const [kind, label] = row.slice(4) as [string, string];
    for (const tool of row.slice(0, 4)) {
      expect(toolActivity({ id: "1", kind: "tool", tool }), tool).toEqual({ kind, label });
    }
  });

  it("labels the connector resource tools, native or bridged; another server's same-named tool stays generic", () => {
    for (const tool of ["ListMcpResourcesTool", "mcp__amadeus__ListMcpResourcesTool"]) {
      expect(toolActivity({ id: "1", kind: "tool", tool })).toEqual({ kind: "search", label: "Bağlı kaynaklara baktı" });
    }
    for (const tool of ["ReadMcpResourceTool", "mcp__amadeus__ReadMcpResourceTool"]) {
      expect(toolActivity({ id: "2", kind: "tool", tool })).toEqual({ kind: "read", label: "Bağlı kaynağı okudu" });
    }
    expect(toolActivity({ id: "3", kind: "tool", tool: "mcp__other__ReadMcpResourceTool" }).kind).toBe("mcp");
  });

  it("shows ReadMediaFile, native or bridged, as a read row; another server's tool stays generic", () => {
    for (const tool of ["ReadMediaFile", "mcp__amadeus__ReadMediaFile"]) {
      expect(toolActivity({ id: "1", kind: "tool", tool }), tool).toEqual({ kind: "read", label: "Görseli oku" });
    }
    expect(toolActivity({ id: "2", kind: "tool", tool: "mcp__other__ReadMediaFile" }).kind).toBe("mcp");
  });

  it("labels a Skill call with the skill's name; another server's skill tool stays generic", () => {
    expect(toolActivity({ id: "1", kind: "tool", tool: "Skill", input: { skill: " code  review ", args: "x" } }))
      .toEqual({ kind: "read", label: "Beceri yüklendi: code review" });
    expect(toolActivity({ id: "2", kind: "tool", tool: "Skill" })).toEqual({ kind: "read", label: "Beceri yükle" });
    expect(toolActivity({ id: "3", kind: "tool", tool: "mcp__other__Skill", input: { skill: "x" } }).kind).toBe("mcp");
  });

  it("labels the task list tools (H2.9f); another server's task tool stays generic", () => {
    expect(toolActivity({ id: "1", kind: "tool", tool: "TaskCreate", input: { subject: " Testleri\n yaz ", description: "" } }))
      .toEqual({ kind: "other", label: "Görev ekle: Testleri yaz" });
    expect(toolActivity({ id: "2", kind: "tool", tool: "TaskCreate" })).toEqual({ kind: "other", label: "Görev ekle" });
    expect(toolActivity({ id: "3", kind: "tool", tool: "TaskGet", input: { taskId: "2" } })).toEqual({ kind: "other", label: "Görevi oku: #2" });
    expect(toolActivity({ id: "4", kind: "tool", tool: "TaskList", input: {} })).toEqual({ kind: "other", label: "Görev listesini oku" });
    for (const [status, label] of [["in_progress", "Görevi başlat: #1"], ["completed", "Görevi tamamla: #1"],
      ["deleted", "Görevi sil: #1"], ["pending", "Görevi güncelle: #1"]]) {
      expect(toolActivity({ id: "5", kind: "tool", tool: "TaskUpdate", input: { taskId: "1", status } }), status).toEqual({ kind: "other", label });
    }
    expect(toolActivity({ id: "6", kind: "tool", tool: "TaskUpdate", input: { taskId: 3, owner: "x" } }).label).toBe("Görevi güncelle: #3");
    expect(toolActivity({ id: "7", kind: "tool", tool: "TaskUpdate" }).label).toBe("Görevi güncelle");
    // TaskStop stops a background job: not one of them.
    expect(toolActivity({ id: "8", kind: "tool", tool: "TaskStop" }).label).toBe("Araç kullan");
    expect(toolActivity({ id: "9", kind: "tool", tool: "mcp__other__TaskCreate", input: { subject: "x" } }).kind).toBe("mcp");
  });

  it("labels ToolSearch with its query and CallTool with its target tool (H2.9d)", () => {
    expect(toolActivity({ id: "1", kind: "tool", tool: "ToolSearch", input: { query: " github\n issue " } }))
      .toEqual({ kind: "search", label: "Araç ara: github issue" });
    expect(toolActivity({ id: "2", kind: "tool", tool: "ToolSearch" })).toEqual({ kind: "search", label: "Araç ara" });
    const alias = "ext_0123456789abcdef01234567_create_issue";
    expect(toolActivity({ id: "3", kind: "tool", tool: "CallTool", input: { name: alias, arguments: { title: "x" } } }))
      .toEqual({ kind: "mcp", label: "Bağlı aracı kullan: create_issue" });
    // The event's target, when the transcript keeps it: connector / tool.
    expect(toolActivity({ id: "4", kind: "tool", tool: "CallTool", input: { name: alias },
      target: { tool: alias, connector: "GitHub", name: "create_issue" } } as never).label)
      .toBe("Bağlı aracı kullan: GitHub / create_issue");
    expect(toolActivity({ id: "5", kind: "tool", tool: "CallTool" })).toEqual({ kind: "mcp", label: "Bağlı aracı kullan" });
    // Another server's tools of the same names stay generic.
    expect(toolActivity({ id: "6", kind: "tool", tool: "mcp__other__CallTool", input: { name: alias } }).label).toBe("Bağlı aracı kullan");
  });

  it("keeps another server's generic read apart from our file reader", () => {
    expect(toolActivity({ id: "1", kind: "tool", tool: "mcp__amadeus__Read" }).label).toBe("Dosya oku");
    expect(toolActivity({ id: "2", kind: "tool", tool: "mcp__docs__Read" }).label).toBe("İçeriği oku");
  });
});

// H6.3b: the Explore tool's row, bare and on the Amadeus bridge.
describe("Explore rows", () => {
  const output = JSON.stringify({ status: "partial", summary: "s", findings: [
    { path: "a.go", line: 3, quote: "q", note: "", verified: true }, { path: "b.go", line: 4, quote: "q", note: "", verified: false }],
  not_found: [], searched: "", verified: 1, unverified: 1, dropped: 0, model: "claude-sonnet-5-5", account_brand: "claude",
  attempts: 1, exit_reason: "timeout", duration_ms: 31_000 });

  it.each(["Explore", "mcp__amadeus__Explore"])("labels %s while it runs and when it ended", (tool) => {
    const input = { query: "tur bütçesi nerede", depth: "thorough" };
    expect(toolActivity({ id: "1", kind: "tool", tool, input })).toEqual({
      kind: "search", label: "Projede aranıyor: tur bütçesi nerede", description: "Derin" });
    expect(toolActivity({ id: "1", kind: "tool", tool, input, completed: true, output })).toEqual({
      kind: "search", label: "Projede arandı: tur bütçesi nerede",
      description: "Derin · Sonnet 5.5 · 31 sn · 2 bulgu, 1 doğrulanamadı · Eksik: süre doldu" });
  });

  // H3.5a: an internet search says so and counts sources.
  it.each(["Explore", "mcp__amadeus__Explore"])("labels an internet search of %s", (tool) => {
    const web = JSON.stringify({ status: "ok", where: "web", summary: "s", sources: [
      { url: "https://go.dev/doc/go1.24", title: "Go 1.24", quote: "q", note: "" }, { url: "not a url", title: "Bozuk", quote: "", note: "" }],
    not_found: [], searched: "", dropped: 0, model: "claude-haiku-5-5", account_brand: "claude", attempts: 1,
    exit_reason: "completed", duration_ms: 9_000 });
    const input = { query: "go 1.24 ne zaman", where: "web" };
    expect(toolActivity({ id: "1", kind: "tool", tool, input })).toEqual({
      kind: "search", label: "İnternette aranıyor: go 1.24 ne zaman", description: "Orta" });
    expect(toolActivity({ id: "1", kind: "tool", tool, input, completed: true, output: web })).toEqual({
      kind: "search", label: "İnternette arandı: go 1.24 ne zaman", description: "Orta · Haiku 5.5 · 9 sn · 2 kaynak" });
    expect(toolActivity({ id: "2", kind: "tool", tool, input, completed: true, output: "{" })).toEqual({
      kind: "search", label: "İnternette arandı: go 1.24 ne zaman", description: "Orta" });
  });

  it("falls back to the plain row on a broken result and leaves another server's Explore generic", () => {
    expect(toolActivity({ id: "1", kind: "tool", tool: "Explore", input: { query: "q" }, completed: true, output: "{" }))
      .toEqual({ kind: "search", label: "Projede arandı: q", description: "Orta" });
    expect(toolActivity({ id: "2", kind: "tool", tool: "mcp__other__Explore", input: { query: "q" } }))
      .toEqual({ kind: "mcp", label: "Bağlı aracı kullan" });
  });

  // H8.4a: the LSP tool's row follows its operation, bare and on the Amadeus bridge.
  it("labels LSP by operation and leaves another server's LSP generic", () => {
    for (const tool of ["LSP", "mcp__amadeus__LSP"]) {
      for (const [operation, label] of [["definition", "Tanıma gitti"], ["references", "Kullanımları buldu"], ["diagnostics", "Kod hatalarına baktı"]]) {
        expect(toolActivity({ id: "1", kind: "tool", tool, input: { operation } })).toEqual({ kind: "search", label });
      }
      expect(toolActivity({ id: "2", kind: "tool", tool, input: { operation: "hover" } })).toEqual({ kind: "search", label: "Kod dilini sordu" });
      expect(toolActivity({ id: "3", kind: "tool", tool })).toEqual({ kind: "search", label: "Kod dilini sordu" });
    }
    expect(toolActivity({ id: "4", kind: "tool", tool: "mcp__other__LSP", input: { operation: "definition" } }).kind).toBe("mcp");
  });
});

it("names the note tools, native and on the bridge, and leaves another server's alone", () => {
  const row = (tool: string, input: unknown) => toolActivity({ kind: "tool", tool, input } as never);
  expect(row("MemorySearch", { query: "x" })).toEqual({ kind: "search", label: "Notlarda ara" });
  expect(row("mcp__amadeus__MemoryRead", { path: "Ev/Plan.md" })).toEqual({ kind: "read", label: "Notu oku: Plan" });
  expect(row("mcp__amadeus__MemoryWrite", { action: "append", path: "Ev/Plan.md" })).toEqual({ kind: "edit", label: "Nota ekledi: Plan" });
  expect(row("MemoryWrite", { action: "constructor" })).toEqual({ kind: "edit", label: "Not yaz" });
  expect(row("mcp__baska__MemoryWrite", { action: "append", path: "a.md" }).kind).toBe("mcp");
});

it("labels Browser by what it did, with the host only, and leaves another server's alone (H9.1a)", () => {
  const row = (tool: string, input: unknown) => toolActivity({ kind: "tool", tool, input } as never);
  for (const tool of ["Browser", "mcp__amadeus__Browser"]) {
    expect(row(tool, { action: "open", url: "https://a.com/gizli?t=1" })).toEqual({ kind: "web", label: "Siteyi açtı: a.com" });
    expect(row(tool, { action: "open", url: "https://ad:parola@a.com/" }).label).toBe("Siteyi açtı");
    expect(row(tool, { action: "open", link: 3 }).label).toBe("Bağlantıyı açtı");
    expect(row(tool, { action: "screenshot" }).label).toBe("Sayfanın görüntüsünü aldı");
    expect(row(tool, { action: "constructor" }).label).toBe("Tarayıcıyı kullandı");
  }
  expect(row("mcp__baska__Browser", { action: "open" }).kind).toBe("mcp");
  expect(row("mcp__amadeus__BrowserAct", { action: "fill", fields: [{ element: 1, text: "gizli" }] })).toEqual({ kind: "web", label: "Formu doldurdu" });
  expect(row("BrowserAct", { action: "click", element: 3 }).label).toBe("Sayfada tıkladı");
  expect(row("BrowserAct", { action: "upload", element: 3, paths: ["a.pdf"] }).label).toBe("Siteye dosya verdi");
  expect(row("BrowserAct", { action: "download", element: 3 }).label).toBe("Siteden dosya indirdi");
  expect(row("mcp__baska__BrowserAct", { action: "click" }).kind).toBe("mcp");
  expect(row("mcp__amadeus__Computer", { action: "read", app: "Notlar" })).toEqual({ kind: "read", label: "Uygulama penceresini okudu: Notlar" });
  expect(row("ComputerAct", { action: "fill", fields: [{ element: 1, text: "gizli" }] }).label).toBe("Uygulamada alan doldurdu");
  expect(row("ComputerAct", { action: "point", x: 3, y: 4, what: "gizli" }).label).toBe("Uygulamada bir noktaya bastı");
  expect(row("ComputerAct", { action: "menu", path: ["Dosya", "gizli"] }).label).toBe("Uygulamanın menüsünü kullandı");
  expect(row("mcp__baska__Computer", { action: "read" }).kind).toBe("mcp");
});
