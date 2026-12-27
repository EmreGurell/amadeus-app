import assert from 'node:assert/strict';
import test from 'node:test';
import { toolActivity } from './tool-activity.ts';

// Cases ported from apps/dashboard-v2/tests/tool-activity.test.ts.
test('classifies tools from their actual tool name', () => {
  for (const [tool, kind, label] of [
    ['Bash', 'command', 'Komut çalıştır'],
    ['exec_command', 'command', 'Komut çalıştır'],
    ['mcp__calendar__search', 'search', 'Arama yap'],
    ['mcp__docs__read', 'read', 'İçeriği oku'],
    ['mcp__service__read_file', 'read', 'Dosya oku'],
    ['Read', 'read', 'Dosya oku'],
    ['Grep', 'search', 'Dosyalarda ara'],
    ['Edit', 'edit', 'Dosyayı düzenle'],
    ['WebSearch', 'web', "Web'de araştır"],
    ['mcp__service__custom', 'mcp', 'Bağlı aracı kullan'],
    // H3.6h: the native main chat's external MCP alias, and the same alias on the bridge.
    ['ext_0123456789abcdef01234567_search', 'mcp', 'Bağlı aracı kullan'],
    ['ext_0123456789abcdef01234567_read', 'mcp', 'Bağlı aracı kullan'],
    ['mcp__amadeus__ext_0123456789abcdef01234567_bash', 'mcp', 'Bağlı aracı kullan'],
    ['ext_short_read', 'other', 'Araç kullan'],
    ['unknown', 'other', 'Araç kullan'],
  ] as const) {
    assert.deepEqual(toolActivity({ id: '1', kind: 'tool', tool }), { kind, label }, tool);
  }
});

test('uses a bounded purpose field and leaves raw commands in details', () => {
  assert.deepEqual(toolActivity({ id: '1', kind: 'tool', tool: 'Bash', input: {
    command: 'secret command', description: '  Testleri\n çalıştırıyorum  ',
  } }), { kind: 'command', label: 'Komut çalıştır', description: 'Testleri çalıştırıyorum' });
  assert.equal(toolActivity({ id: '2', kind: 'tool', tool: 'Bash', input: { command: 'raw' } }).description, undefined);
  assert.equal(toolActivity({ id: '4', kind: 'tool', tool: 'mcp__chat__send_message', input: {
    message: 'Message body', title: 'Document title', justification: 'Not a purpose for this tool',
  } }).description, undefined);
  assert.equal(toolActivity({ id: '5', kind: 'tool', tool: 'exec_command', input: {
    cmd: 'echo ok', justification: 'Run the checks',
  } }).description, 'Run the checks');
  assert.equal(toolActivity({ id: '3', kind: 'tool', input: { description: 'a'.repeat(300) } }).description?.length, 240);
});

// H1.2 renamed Amadeus's native tools (read_file -> Read, ...). Old chats keep the old names,
// so both spellings, bare and bridged, must land in the same bucket.
test('classifies Amadeus tools under both their old and new names', () => {
  for (const [names, kind, label] of [
    [['read_file', 'mcp__amadeus__read_file', 'Read', 'mcp__amadeus__Read'], 'read', 'Dosya oku'],
    [['bash', 'mcp__amadeus__bash', 'Bash', 'mcp__amadeus__Bash'], 'command', 'Komut çalıştır'],
    [['grep', 'glob', 'mcp__amadeus__Grep', 'mcp__amadeus__Glob'], 'search', 'Dosyalarda ara'],
    [['write_file', 'edit_file', 'mcp__amadeus__Write', 'mcp__amadeus__Edit'], 'edit', 'Dosyayı düzenle'],
    [['web_fetch', 'mcp__amadeus__web_fetch', 'WebFetch', 'mcp__amadeus__WebFetch'], 'web', "Web'de araştır"],
  ] as const) {
    for (const tool of names) assert.deepEqual(toolActivity({ id: '1', kind: 'tool', tool }), { kind, label }, tool);
  }
  assert.equal(toolActivity({ id: '2', kind: 'tool', tool: 'mcp__docs__Read' }).label, 'İçeriği oku');
});

test('shows ReadMediaFile, native or bridged, as a read row; another server stays generic', () => {
  for (const tool of ['ReadMediaFile', 'mcp__amadeus__ReadMediaFile']) {
    assert.deepEqual(toolActivity({ id: '1', kind: 'tool', tool }), { kind: 'read', label: 'Görseli oku' }, tool);
  }
  assert.equal(toolActivity({ id: '2', kind: 'tool', tool: 'mcp__other__ReadMediaFile' }).kind, 'mcp');
});

test('labels a Skill call with the skill name; another server stays generic', () => {
  assert.deepEqual(toolActivity({ id: '1', kind: 'tool', tool: 'Skill', input: { skill: ' code  review ', args: 'x' } }),
    { kind: 'read', label: 'Skill yüklendi: code review' });
  assert.deepEqual(toolActivity({ id: '2', kind: 'tool', tool: 'Skill' }), { kind: 'read', label: 'Skill yükle' });
  assert.equal(toolActivity({ id: '3', kind: 'tool', tool: 'mcp__other__Skill', input: { skill: 'x' } }).kind, 'mcp');
});

// Ported from the desktop's task list case (H2.9f).
test('labels the task list tools; another server stays generic', () => {
  assert.deepEqual(toolActivity({ id: '1', kind: 'tool', tool: 'TaskCreate', input: { subject: ' Testleri\n yaz ', description: '' } }),
    { kind: 'other', label: 'Görev ekle: Testleri yaz' });
  assert.deepEqual(toolActivity({ id: '2', kind: 'tool', tool: 'TaskCreate' }), { kind: 'other', label: 'Görev ekle' });
  assert.deepEqual(toolActivity({ id: '3', kind: 'tool', tool: 'TaskGet', input: { taskId: '2' } }), { kind: 'other', label: 'Görevi oku: #2' });
  assert.deepEqual(toolActivity({ id: '4', kind: 'tool', tool: 'TaskList', input: {} }), { kind: 'other', label: 'Görev listesini oku' });
  for (const [status, label] of [['in_progress', 'Görevi başlat: #1'], ['completed', 'Görevi tamamla: #1'],
    ['deleted', 'Görevi sil: #1'], ['pending', 'Görevi güncelle: #1']] as const) {
    assert.deepEqual(toolActivity({ id: '5', kind: 'tool', tool: 'TaskUpdate', input: { taskId: '1', status } }), { kind: 'other', label }, status);
  }
  assert.equal(toolActivity({ id: '6', kind: 'tool', tool: 'TaskUpdate', input: { taskId: 3, owner: 'x' } }).label, 'Görevi güncelle: #3');
  assert.equal(toolActivity({ id: '7', kind: 'tool', tool: 'TaskUpdate' }).label, 'Görevi güncelle');
  // TaskStop stops a background job: not one of them.
  assert.equal(toolActivity({ id: '8', kind: 'tool', tool: 'TaskStop' }).label, 'Araç kullan');
  assert.equal(toolActivity({ id: '9', kind: 'tool', tool: 'mcp__other__TaskCreate', input: { subject: 'x' } }).kind, 'mcp');
});

// Ported from the desktop's ToolSearch / CallTool case (H2.9d).
test('labels ToolSearch with its query and CallTool with its target tool', () => {
  assert.deepEqual(toolActivity({ id: '1', kind: 'tool', tool: 'ToolSearch', input: { query: ' github\n issue ' } }),
    { kind: 'search', label: 'Araç ara: github issue' });
  assert.deepEqual(toolActivity({ id: '2', kind: 'tool', tool: 'ToolSearch' }), { kind: 'search', label: 'Araç ara' });
  const alias = 'ext_0123456789abcdef01234567_create_issue';
  assert.deepEqual(toolActivity({ id: '3', kind: 'tool', tool: 'CallTool', input: { name: alias, arguments: { title: 'x' } } }),
    { kind: 'mcp', label: 'Bağlı aracı kullan: create_issue' });
  assert.equal(toolActivity({ id: '4', kind: 'tool', tool: 'CallTool', input: { name: alias },
    target: { tool: alias, connector: 'GitHub', name: 'create_issue' } } as never).label, 'Bağlı aracı kullan: GitHub / create_issue');
  assert.deepEqual(toolActivity({ id: '5', kind: 'tool', tool: 'CallTool' }), { kind: 'mcp', label: 'Bağlı aracı kullan' });
  assert.equal(toolActivity({ id: '6', kind: 'tool', tool: 'mcp__other__CallTool', input: { name: alias } }).label, 'Bağlı aracı kullan');
});

// H6.3b: the Explore tool's row, same words as the desktop.
test('labels the Explore tool while it runs and when it ended, bare and bridged', () => {
  const output = JSON.stringify({ status: 'partial', summary: 's', findings: [
    { path: 'a.go', line: 3, quote: 'q', note: '', verified: true }, { path: 'b.go', line: 4, quote: 'q', note: '', verified: false }],
  not_found: [], searched: '', verified: 1, unverified: 1, dropped: 0, model: 'claude-sonnet-5-5', account_brand: 'claude',
  attempts: 1, exit_reason: 'timeout', duration_ms: 31_000 });
  for (const tool of ['Explore', 'mcp__amadeus__Explore']) {
    const input = { query: 'tur bütçesi nerede', depth: 'thorough' };
    assert.deepEqual(toolActivity({ id: '1', kind: 'tool', tool, input }),
      { kind: 'search', label: 'Projede aranıyor: tur bütçesi nerede', description: 'Derin' }, tool);
    assert.deepEqual(toolActivity({ id: '1', kind: 'tool', tool, input, completed: true, output }), {
      kind: 'search', label: 'Projede arandı: tur bütçesi nerede',
      description: 'Derin · Sonnet 5.5 · 31 sn · 2 bulgu, 1 doğrulanamadı · Eksik: süre doldu' }, tool);
  }
  assert.deepEqual(toolActivity({ id: '2', kind: 'tool', tool: 'Explore', input: { query: 'q' }, completed: true, output: '{' }),
    { kind: 'search', label: 'Projede arandı: q', description: 'Orta' });
  assert.deepEqual(toolActivity({ id: '3', kind: 'tool', tool: 'mcp__other__Explore', input: { query: 'q' } }),
    { kind: 'mcp', label: 'Bağlı aracı kullan' });
});

// H3.5a: an internet search, same words as the desktop.
test('labels an Explore internet search and counts its sources', () => {
  const output = JSON.stringify({ status: 'ok', where: 'web', summary: 's', sources: [
    { url: 'https://go.dev/doc/go1.24', title: 'Go 1.24', quote: 'q', note: '' }],
  not_found: [], searched: '', dropped: 0, model: 'claude-haiku-5-5', account_brand: 'claude', attempts: 1,
  exit_reason: 'completed', duration_ms: 9_000 });
  for (const tool of ['Explore', 'mcp__amadeus__Explore']) {
    const input = { query: 'go 1.24 ne zaman', where: 'web' };
    assert.deepEqual(toolActivity({ id: '1', kind: 'tool', tool, input }),
      { kind: 'search', label: 'İnternette aranıyor: go 1.24 ne zaman', description: 'Orta' }, tool);
    assert.deepEqual(toolActivity({ id: '1', kind: 'tool', tool, input, completed: true, output }),
      { kind: 'search', label: 'İnternette arandı: go 1.24 ne zaman', description: 'Orta · Haiku 5.5 · 9 sn · 1 kaynak' }, tool);
  }
});

test('labels the connector resource tools, native or bridged; another server stays generic (H8.3)', () => {
  for (const tool of ['ListMcpResourcesTool', 'mcp__amadeus__ListMcpResourcesTool']) {
    assert.deepEqual(toolActivity({ id: '1', kind: 'tool', tool }), { kind: 'search', label: 'Bağlı kaynaklara baktı' }, tool);
  }
  for (const tool of ['ReadMcpResourceTool', 'mcp__amadeus__ReadMcpResourceTool']) {
    assert.deepEqual(toolActivity({ id: '2', kind: 'tool', tool }), { kind: 'read', label: 'Bağlı kaynağı okudu' }, tool);
  }
  assert.equal(toolActivity({ id: '3', kind: 'tool', tool: 'mcp__other__ReadMcpResourceTool' }).kind, 'mcp');
});

// H8.4a: same words as the desktop.
test('labels LSP by operation and leaves another server\'s LSP generic', () => {
  for (const tool of ['LSP', 'mcp__amadeus__LSP']) {
    for (const [operation, label] of [['definition', 'Tanıma gitti'], ['references', 'Kullanımları buldu'], ['diagnostics', 'Kod hatalarına baktı']]) {
      assert.deepEqual(toolActivity({ id: '1', kind: 'tool', tool, input: { operation } }), { kind: 'search', label }, `${tool} ${operation}`);
    }
    assert.deepEqual(toolActivity({ id: '2', kind: 'tool', tool, input: { operation: 'hover' } }), { kind: 'search', label: 'Kod dilini sordu' });
    assert.deepEqual(toolActivity({ id: '3', kind: 'tool', tool }), { kind: 'search', label: 'Kod dilini sordu' });
  }
  assert.equal(toolActivity({ id: '4', kind: 'tool', tool: 'mcp__other__LSP', input: { operation: 'definition' } }).kind, 'mcp');
});

test('labels Browser by what it did, with the host only (H9.1a)', () => {
  for (const tool of ['Browser', 'mcp__amadeus__Browser']) {
    const label = (input: unknown) => toolActivity({ id: '1', kind: 'tool', tool, input }).label;
    assert.equal(label({ action: 'open', url: 'https://a.com/gizli?t=1' }), 'Siteyi açtı: a.com');
    assert.equal(label({ action: 'open', url: 'https://ad:parola@a.com/' }), 'Siteyi açtı');
    assert.equal(label({ action: 'open', link: 3 }), 'Bağlantıyı açtı');
    assert.equal(label({ action: 'constructor' }), 'Tarayıcıyı kullandı');
  }
  assert.equal(toolActivity({ id: '2', kind: 'tool', tool: 'mcp__other__Browser', input: { action: 'open' } }).kind, 'mcp');
  assert.equal(toolActivity({ id: '3', kind: 'tool', tool: 'mcp__amadeus__BrowserAct', input: { action: 'click', element: 3 } }).label, 'Sayfada tıkladı');
  assert.equal(toolActivity({ id: '5', kind: 'tool', tool: 'BrowserAct', input: { action: 'download', element: 3 } }).label, 'Siteden dosya indirdi');
  assert.equal(toolActivity({ id: '4', kind: 'tool', tool: 'mcp__other__BrowserAct', input: { action: 'click' } }).kind, 'mcp');
});
