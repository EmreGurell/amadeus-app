import assert from 'node:assert/strict';
import test from 'node:test';
import type { TranscriptItem } from '@amadeus/chat-core';
import { toChatRows } from './chat-view-model.ts';

const item = (id: string, kind: TranscriptItem['kind'], extra: Partial<TranscriptItem> = {}): TranscriptItem => ({ id, kind, ...extra });

test('command previews match desktop normalization while full commands remain intact in groups and single rows', () => {
  const command = `  printf 'a  b'\n\tprintf done\r\n${'x'.repeat(5000)}  `;
  for (const tool of ['Bash', 'bash', 'command_execution', 'mcp__shell__BASH', 'mcp__shell__COMMAND_EXECUTION']) {
    for (const grouped of [false, true]) {
      const items = [item('a', 'tool', { tool, input: { command } })];
      if (grouped) items.push(item('b', 'tool', { tool: 'read_file' }));
      const row = toChatRows(items, true)[0]!;
      assert.ok(row.kind === 'tool' || row.kind === 'tools');
      const entry = row.kind === 'tool' ? row.entry : row.entries[0]!;
      assert.equal(entry.command, command);
      assert.equal(entry.detail, '');
    }
  }
});

test('a notice from the model is a row of its own where it was sent, with its title and local time (H7.3a-2)', () => {
  const at = '2026-12-09T10:05:00Z';
  const local = new Date(at);
  const time = [local.getHours(), local.getMinutes()].map((part) => String(part).padStart(2, '0')).join(':');
  const rows = toChatRows([
    item('u', 'user', { text: 'derle' }), item('a', 'text', { text: 'Başlıyorum' }),
    item('n', 'user_notice', { text: 'Testler geçti', title: 'Derleme', noticeId: 'ntc_1', at }),
    item('b', 'text', { text: 'Bitti' }),
  ], false);
  assert.deepEqual(rows.map((row) => row.kind), ['user', 'text', 'notice', 'text']);
  assert.deepEqual(rows[2], { key: 'n', kind: 'notice', text: 'Testler geçti', title: 'Derleme', time });
});

test('a notice without a title, a usable time or a text leaves that part out', () => {
  assert.deepEqual(toChatRows([item('n', 'user_notice', { text: 'bitti' })], true), [{ key: 'n', kind: 'notice', text: 'bitti' }]);
  assert.deepEqual(toChatRows([item('n', 'user_notice', { text: 'bitti', at: 'bozuk' })], true), [{ key: 'n', kind: 'notice', text: 'bitti' }]);
  assert.deepEqual(toChatRows([item('n', 'user_notice', { text: ' ' })], true), []);
});

// H7.3e-3: a running automation's notice, ahead of the result the person accepts later.
test('an automation notice says which automation sent it, before the result', () => {
  const rows = toChatRows([
    item('n', 'user_notice', { text: 'Yarısı bitti', source: { kind: 'automation', id: 7, name: 'Sabah\n\u{202E}özeti' } }),
    item('r', 'text', { text: 'Sonuç' }),
  ], false);
  assert.deepEqual(rows[0], { key: 'n', kind: 'notice', text: 'Yarısı bitti', source: 'Otomasyon: Sabah özeti' });
  assert.deepEqual(rows.map((row) => row.kind), ['notice', 'text']);
});

// A row stored by another version, or a damaged one: the rest of the chat is still drawn (H7.3a-2 fix 1).
test('a notice whose text or title is not a string draws only what is one', () => {
  for (const text of [{}, 5, [], true, null]) {
    const broken = item('n', 'user_notice', { text } as never);
    assert.deepEqual(toChatRows([broken, item('b', 'text', { text: 'Bitti' })], false).map((row) => row.kind), ['text'], JSON.stringify(text));
  }
  for (const title of [[], {}, 5, ['x']]) {
    assert.deepEqual(toChatRows([item('n', 'user_notice', { text: 'bitti', title, at: 5 } as never)], true),
      [{ key: 'n', kind: 'notice', text: 'bitti' }], JSON.stringify(title));
  }
});

// H7.3c-2: files handed to the person (SendFileToUser).
const pdf = { id: 'a1', name: 'rapor.pdf', kind: 'pdf', mime: 'application/pdf', size: 2048 } as const;
const png = { id: 'a2', name: 'grafik.png', kind: 'image', mime: 'image/png', size: 3 * 1024 * 1024 } as const;

test('files from the model are a row where they were sent, with name, type, size, caption and local time', () => {
  const at = '2026-12-10T10:05:00Z';
  const local = new Date(at);
  const time = [local.getHours(), local.getMinutes()].map((part) => String(part).padStart(2, '0')).join(':');
  const rows = toChatRows([
    item('a', 'text', { text: 'Hazırlıyorum' }),
    item('f', 'user_file', { fileId: 'fil_1', caption: 'Haftalık rapor', at, attachments: [pdf, png] }),
    item('b', 'text', { text: 'Bitti' }),
  ], false);
  assert.deepEqual(rows.map((row) => row.kind), ['text', 'files', 'text']);
  assert.deepEqual(rows[1], { key: 'f', kind: 'files', caption: 'Haftalık rapor', time, files: [
    { key: 'a1', name: 'rapor.pdf', image: false, detail: 'PDF · 2 KB', hint: 'Masaüstünde açılabilir' },
    { key: 'a2', name: 'grafik.png', image: true, detail: 'Görsel · 3 MB', hint: 'Masaüstünde açılabilir' }] });
});

test('a file the desktop only downloads says so', () => {
  const text = { ...pdf, kind: 'text', mime: 'text/plain; charset=utf-8' } as const;
  const [row] = toChatRows([item('f', 'user_file', { attachments: [
    { ...text, name: 'notlar.md' }, { ...text, id: 'a2', name: 'sayfa.html' }, { ...text, id: 'a3', name: 'kur.sh' },
    { ...text, id: 'a4', name: 'main.go' }, { ...png, id: 'a5', name: 'logo.svg', mime: 'image/svg+xml' }] })], false);
  assert.ok(row?.kind === 'files');
  assert.deepEqual(row.files.map((file) => file.hint), ['Masaüstünde açılabilir', 'Masaüstünde indirilebilir',
    'Masaüstünde indirilebilir', 'Masaüstünde indirilebilir', 'Masaüstünde indirilebilir']);
});

test('a file row cleans names and captions of invisible characters and cuts a long name in the middle', () => {
  const [row] = toChatRows([item('f', 'user_file', { caption: 'son\u{202E}tser', attachments: [
    { ...pdf, name: 'fatura\u{202E}fdp.sh' }, { ...pdf, id: 'a3', name: `${'uzun'.repeat(80)}.pdf` }] })], true);
  assert.ok(row?.kind === 'files');
  assert.equal(row.caption, 'sontser');
  assert.equal(row.files[0]!.name, 'faturafdp.sh');
  assert.ok(row.files[1]!.name.length <= 48 && row.files[1]!.name.endsWith('.pdf'));
});

test('a damaged file row draws what it can; without a file there is no row', () => {
  for (const attachments of [undefined, null, [], {}, 'x', [null], [{ id: 5, name: 'a' }], [{ id: 'a' }]]) {
    const rows = toChatRows([item('f', 'user_file', { attachments } as never), item('b', 'text', { text: 'Bitti' })], false);
    assert.deepEqual(rows.map((row) => row.kind), ['text'], JSON.stringify(attachments));
  }
  assert.deepEqual(toChatRows([item('f', 'user_file', { caption: {}, at: 5, attachments: [null, { id: 'a1', name: 'a.txt' }] } as never)], true),
    [{ key: 'f', kind: 'files', files: [{ key: 'a1', name: 'a.txt', image: false, detail: 'Metin', hint: 'Masaüstünde indirilebilir' }] }]);
});

// H7.3d-2: a page the model shows (Artifact).
const page = { id: 'a1', name: 'Rapor.html', kind: 'text', mime: 'text/html', size: 2048 } as const;

test('a page from the model is a row where it was sent, with title, version, size and local time', () => {
  const at = '2026-12-10T10:05:00Z';
  const local = new Date(at);
  const time = [local.getHours(), local.getMinutes()].map((part) => String(part).padStart(2, '0')).join(':');
  const rows = toChatRows([
    item('a', 'text', { text: 'Hazırlıyorum' }),
    item('p', 'user_artifact', { artifactId: 'art_1', version: 2, title: '**Satış** ra\u{202E}poru', at, attachments: [page] }),
    item('b', 'text', { text: 'Bitti' }),
  ], false);
  assert.deepEqual(rows.map((row) => row.kind), ['text', 'page', 'text']);
  assert.deepEqual(rows[1], { key: 'p', kind: 'page', title: '**Satış** raporu', time, detail: 'sürüm 2 · 2 KB', hint: 'Masaüstünde görüntülenebilir' });
});

test('a stored page row without its page keeps its title; one without either is no row', () => {
  assert.deepEqual(toChatRows([item('p', 'user_artifact', { title: 'Rapor', attachments: [] })], false),
    [{ key: 'p', kind: 'page', title: 'Rapor', detail: '', hint: 'Açılacak sayfa yok' }]);
  for (const fields of [{}, { title: {}, attachments: null }, { title: 5, attachments: [null, { id: 5 }], version: 'x', at: 5 }]) {
    assert.deepEqual(toChatRows([item('p', 'user_artifact', fields as never), item('b', 'text', { text: 'Bitti' })], false).map((row) => row.kind), ['text']);
  }
});

test('missing or malformed command input has no preview and other tools do not gain command previews', () => {
  for (const input of [undefined, null, 'ls', ['ls'], [{ command: 'ls' }], {}, { command: 42 }, { command: '' }, { cmd: 42 }]) {
    const row = toChatRows([item('a', 'tool', { tool: 'bash', input })], false)[0]!;
    assert.ok(row.kind === 'tool');
    assert.equal(row.entry.command, undefined);
  }
  const row = toChatRows([item('a', 'tool', { tool: 'read_file', input: { command: 'ls' } })], false)[0]!;
  assert.ok(row.kind === 'tool');
  assert.equal(row.entry.command, undefined);
});

test('exec_command follows desktop name matching and command fallback in single and grouped rows', () => {
  const cases = [
    { command: '  npm test\n', output: 'ℹ pass 3\nℹ fail 1\n', code: '1',
      result: { kind: 'test', runner: 'node', passed: 3, failed: 1, skipped: 0 } },
    { command: 'git commit -m x', output: '[main abc1234] x\n', code: '0',
      result: { kind: 'commit', sha: 'abc1234', files: null, insertions: null, deletions: null } },
  ];
  for (const tool of ['exec_command', 'EXEC_COMMAND', 'mcp__shell__Exec_Command', 'functions__exec_command', 'bash', 'command_execution']) {
    for (const { command, output, code, result } of cases) {
      for (const input of [{ cmd: command }, { command }, { command, cmd: 'ignored' }, { command: 42, cmd: command }]) {
        for (const grouped of [false, true]) {
          const items = [item('a', 'tool', { tool, input, output, code, completed: true })];
          if (grouped) items.push(item('b', 'tool', { tool: 'read_file' }));
          const row = toChatRows(items, false)[0]!;
          assert.ok(row.kind === 'tool' || row.kind === 'tools');
          const entry = row.kind === 'tool' ? row.entry : row.entries[0]!;
          assert.equal(entry.command, command);
          assert.deepEqual(entry.commandResult, result);
        }
      }
    }
  }
});

test('unknown names and empty command strings do not fall through to cmd previews or results', () => {
  for (const tool of ['unknown', 'mcp__shell__unknown', 'functions.exec_command', 'exec_command_extra', 'exec_command__unknown', ' exec_command', 'exec_command ']) {
    const row = toChatRows([item('a', 'tool', { tool, completed: true,
      input: { command: 'npm test', cmd: 'npm test' }, output: 'ℹ pass 5\nℹ fail 0\n' })], false)[0]!;
    assert.ok(row.kind === 'tool');
    assert.equal(row.entry.command, undefined);
    assert.equal(row.entry.commandResult, undefined);
  }
  const row = toChatRows([item('a', 'tool', { tool: 'exec_command', completed: true,
    input: { command: '', cmd: 'npm test' }, output: 'ℹ pass 5\nℹ fail 0\n' })], false)[0]!;
  assert.ok(row.kind === 'tool');
  assert.equal(row.entry.command, undefined);
  assert.equal(row.entry.commandResult, undefined);
});

test('tool entries carry the desktop activity classification and the full parameters', () => {
  const input = { command: 'npm test', description: 'Testleri koş' };
  const row = toChatRows([item('a', 'tool', { tool: 'Bash', input })], true)[0]!;
  assert.ok(row.kind === 'tool');
  assert.equal(row.entry.kind, 'command');
  assert.equal(row.entry.label, 'Komut çalıştır');
  assert.equal(row.entry.description, 'Testleri koş');
  assert.equal(row.entry.params, JSON.stringify(input, null, 2));
  assert.equal(row.entry.statusText, 'Çalışıyor');
  const grouped = toChatRows([item('a', 'tool', { tool: 'mcp__docs__read', input: { id: 1 }, completed: true }),
    item('b', 'tool', { tool: 'Grep' })], false)[0]!;
  assert.ok(grouped.kind === 'tools');
  assert.deepEqual([grouped.entries[0]!.kind, grouped.entries[0]!.label, grouped.entries[0]!.statusText],
    ['read', 'İçeriği oku', undefined]);
  assert.equal(grouped.entries[1]!.statusText, 'Durduruldu');
  const bare = toChatRows([item('c', 'tool', { tool: 'Read' })], false)[0]!;
  assert.ok(bare.kind === 'tool');
  assert.equal(bare.entry.params, undefined);
});

test('status text follows desktop: exit code for failed commands, Hata otherwise', () => {
  const entry = (extra: Partial<TranscriptItem>) => {
    const row = toChatRows([item('a', 'tool', { completed: true, ...extra })], false)[0]!;
    assert.ok(row.kind === 'tool');
    return row.entry;
  };
  assert.equal(entry({ tool: 'Bash', code: '2', input: { command: 'x' } }).statusText, 'çıkış kodu 2');
  assert.equal(entry({ tool: 'Bash', isError: true, input: { command: 'x' } }).statusText, 'Hata');
  assert.equal(entry({ tool: 'Read', isError: true }).statusText, 'Hata');
  assert.equal(entry({ tool: 'Bash', code: '0', input: { command: 'x' } }).statusText, undefined);
});

test('bookkeeping items are hidden and empty text rows are dropped', () => {
  const rows = toChatRows([
    item('1', 'user', { text: 'selam' }), item('2', 'text', { text: '  ' }), item('3', 'text', { text: 'merhaba' }),
    item('4', 'approval'), item('5', 'waiting_account'), item('6', 'done'), item('7', 'image'),
  ], false);
  assert.deepEqual(rows.map(r => [r.kind, r.key]), [['user', '1'], ['text', '3']]);
});
test('a lone tool is one row; two or more consecutive tools fold into a labelled group', () => {
  const single = toChatRows([item('a', 'tool', { tool: 'grep', completed: true, output: 'x' })], false);
  assert.equal(single[0]?.kind, 'tool');
  const group = toChatRows([
    item('a', 'tool', { tool: 'grep', completed: true }), item('b', 'tool', { tool: 'grep', completed: true }),
    item('c', 'tool', { tool: 'read_file', completed: true, isError: true }), item('d', 'text', { text: 'bitti' }),
  ], false);
  assert.equal(group.length, 2);
  const first = group[0]!;
  assert.ok(first.kind === 'tools');
  assert.equal(first.label, '3 araç · 1 hata');
  assert.equal(first.entries[2]?.status, 'error');
});
test('an unfinished tool is running while streaming and stopped in a loaded history', () => {
  const items = [item('a', 'tool', { tool: 'bash' })];
  const live = toChatRows(items, true)[0]!;
  const old = toChatRows(items, false)[0]!;
  assert.ok(live.kind === 'tool' && old.kind === 'tool');
  assert.equal(live.entry.status, 'running');
  assert.equal(old.entry.status, 'stopped');
});

test('tool errors take precedence over completion in single and grouped rows, live and in history', () => {
  for (const active of [true, false]) {
    for (const completed of [undefined, false, true]) {
      for (const tool of ['read_file', 'bash']) {
        for (const grouped of [false, true]) {
          const items = [item('failed', 'tool', { tool, completed, isError: true })];
          if (grouped) items.push(item('done', 'tool', { tool: 'grep', completed: true }));
          const before = structuredClone(items);
          const row = toChatRows(items, active)[0]!;
          assert.ok(row.kind === 'tool' || row.kind === 'tools');
          assert.equal((row.kind === 'tool' ? row.entry : row.entries[0]!).status, 'error');
          if (row.kind === 'tools') assert.equal(row.label, '2 araç · 1 hata');
          assert.deepEqual(items, before);
        }
      }
    }
  }
});

test('command exit codes mark failures without requiring command input or an error flag', () => {
  for (const tool of ['Bash', 'command_execution', 'exec_command', 'mcp__shell__EXEC_COMMAND']) {
    for (const code of ['1', ' -2 ', '0', undefined, '', 'invalid', '1.5', '9007199254740992']) {
      for (const active of [true, false]) {
        for (const completed of [true, false]) {
          const failed = code === '1' || code === ' -2 ';
          const expected = failed ? 'error' : completed ? 'done' : active ? 'running' : 'stopped';
          const items = [item('command', 'tool', { tool, code, completed })];
          const single = toChatRows(items, active)[0]!;
          assert.ok(single.kind === 'tool');
          assert.equal(single.entry.status, expected);
          items.push(item('done', 'tool', { tool: 'read_file', completed: true }));
          const group = toChatRows(items, active)[0]!;
          assert.ok(group.kind === 'tools');
          assert.equal(group.entries[0]!.status, expected);
          assert.equal(group.label, failed ? '2 araç · 1 hata' : completed
            ? '2 araç tamamlandı' : active ? '1 araç tamamlandı · 1 çalışıyor' : '2 araç · 1 durduruldu');
        }
      }
    }
  }
});

test('mixed group statistics count unfinished failures once and retain genuine running calls', () => {
  const items = [
    item('flag', 'tool', { tool: 'read_file', isError: true }),
    item('exit', 'tool', { tool: 'exec_command', completed: true, code: '1', isError: true }),
    item('pending', 'tool', { tool: 'grep' }),
    item('done', 'tool', { tool: 'grep', completed: true, code: '1' }),
  ];
  for (const active of [true, false]) {
    const row = toChatRows(items, active)[0]!;
    assert.ok(row.kind === 'tools');
    assert.equal(row.label, active ? '4 araç · 2 hata · 1 çalışıyor' : '4 araç · 2 hata');
    assert.deepEqual(row.entries.map(entry => entry.status), ['error', 'error', active ? 'running' : 'stopped', 'done']);
  }
});
test('long tool output is truncated for the expanded view', () => {
  const row = toChatRows([item('a', 'tool', { tool: 'cat', completed: true, output: 'x'.repeat(5000) })], false)[0]!;
  assert.ok(row.kind === 'tool');
  assert.equal(row.entry.detail.length, 4001);
});
// H6.3b: an Explore call's expanded view lists path:line, not the raw result; a result that is not one stays plain text.
test('an Explore result expands to its summary and path:line list, and an unreadable one to the plain text', () => {
  const output = JSON.stringify({ status: 'ok', summary: 's', findings: [
    { path: 'a.go', line: 3, quote: 'secret quote', note: 'n', verified: true }, { path: 'b.go', line: 0, quote: '', note: '', verified: false }],
  not_found: [], searched: '', verified: 1, unverified: 1, dropped: 0, model: 'm', account_brand: 'claude', attempts: 1,
  exit_reason: 'completed', duration_ms: 1000 });
  const entry = (extra: object) => {
    const row = toChatRows([item('a', 'tool', { tool: 'mcp__amadeus__Explore', completed: true, ...extra })], false)[0]!;
    assert.ok(row.kind === 'tool');
    return row.entry;
  };
  assert.equal(entry({ output }).detail, 's\na.go:3\nb.go');
  assert.equal(entry({ output: 'not json' }).detail, 'not json');
  assert.equal(entry({ output: JSON.stringify({ status: 'ok', findings: [] }) }).detail, 'Bulgu yok');
  assert.equal(entry({ output: JSON.stringify({ findings: [] }) }).detail, JSON.stringify({ findings: [] }));
});
// H3.5a: an internet search's opened row shows its summary and its sources as text, never an address to open.
test('an Explore internet search expands to its summary and sources, and an old project result stays as it was', () => {
  const web = JSON.stringify({ status: 'ok', where: 'web', summary: 'Go 1.24 şubatta çıktı.', sources: [
    { url: 'https://go.dev/doc/go1.24', title: 'Go 1.24 Release Notes', quote: 'secret quote', note: 'n' },
    { url: 'http://[bozuk', title: 'Bozuk', quote: '', note: '' }],
  not_found: [], searched: '', dropped: 0, model: 'm', account_brand: 'claude', attempts: 1, exit_reason: 'completed', duration_ms: 1000 });
  const entry = (extra: object) => {
    const row = toChatRows([item('a', 'tool', { tool: 'mcp__amadeus__Explore', completed: true, ...extra })], false)[0]!;
    assert.ok(row.kind === 'tool');
    return row.entry;
  };
  assert.equal(entry({ output: web }).detail,
    'Go 1.24 şubatta çıktı.\nGo 1.24 Release Notes · go.dev\nhttps://go.dev/doc/go1.24\nBozuk\nhttp://[bozuk');
  assert.ok(!entry({ output: web }).detail.includes('secret quote'));
  const project = JSON.stringify({ status: 'ok', summary: 's', findings: [{ path: 'a.go', line: 3, quote: 'q', note: 'n', verified: true }],
    not_found: [], searched: '', verified: 1, unverified: 0, dropped: 0, model: 'm', account_brand: 'claude', attempts: 1,
    exit_reason: 'completed', duration_ms: 1000 });
  assert.equal(entry({ output: project }).detail, 's\na.go:3');
});
test('an approval is a card row carrying its model; a pending one reads as unanswered', () => {
  const rows = toChatRows([item('a', 'approval', { approvalId: 'ap1', tool: 'bash', risk: 'exec', input: { command: 'ls' } })], true);
  const row = rows[0]!;
  assert.ok(row.kind === 'approval');
  assert.equal(row.card.approvalId, 'ap1');
  assert.equal(row.card.target, 'ls');
  assert.equal(row.card.decision, null);
});
test('a refused call shows its reason as a note; other errors do not', () => {
  const denied = toChatRows([item('a', 'tool', { tool: 'read_file', completed: true, isError: true, code: 'amadeus_approval_denied',
    output: '/home/x/.env: gizli dosya: erişim verilmez\nikinci satır' })], false)[0]!;
  assert.ok(denied.kind === 'tool');
  assert.equal(denied.entry.note, '/home/x/.env: gizli dosya: erişim verilmez');
  assert.equal(denied.entry.status, 'error');
  const failed = toChatRows([item('b', 'tool', { tool: 'bash', completed: true, isError: true, code: '1', output: 'hata' })], false)[0]!;
  assert.ok(failed.kind === 'tool');
  assert.equal(failed.entry.note, undefined);
});

test('a user message keeps the files it was sent with', () => {
  const file = { id: 'att-1', name: 'özet.txt', kind: 'text' as const, mime: 'text/plain', size: 7 };
  const rows = toChatRows([item('1', 'user', { text: 'bak', attachments: [file] }), item('2', 'user', { text: 'düz' })], false);
  assert.deepEqual((rows[0] as { attachments?: unknown }).attachments, [file]);
  assert.equal('attachments' in rows[1]!, false);
});

test('a stopped marker stays distinct from a real error in live and loaded transcripts', () => {
  const items = [item('stop', 'stopped', { text: 'Durduruldu' }), item('error', 'error', { text: 'hata' })];
  for (const active of [true, false]) {
    assert.deepEqual(toChatRows(items, active), [
      { key: 'stop', kind: 'stopped', text: 'Durduruldu' },
      { key: 'error', kind: 'error', text: 'hata' },
    ]);
  }
});

test('completed command results use the full output in single and grouped rows', () => {
  for (const tool of ['Bash', 'command_execution', 'mcp__shell__BASH']) {
    for (const grouped of [false, true]) {
      const items = [item('a', 'tool', { tool, completed: true, input: { command: 'npm test' },
        output: `${'x'.repeat(5000)}\nℹ pass 3\nℹ fail 1\n`, code: ' 1 ' })];
      if (grouped) items.push(item('b', 'tool', { tool: 'read_file' }));
      const row = toChatRows(items, false)[0]!;
      assert.ok(row.kind === 'tool' || row.kind === 'tools');
      const entry = row.kind === 'tool' ? row.entry : row.entries[0]!;
      assert.deepEqual(entry.commandResult, { kind: 'test', runner: 'node', passed: 3, failed: 1, skipped: 0 });
      assert.equal(entry.detail.length, 4001);
    }
  }
});

test('unfinished, unknown and non-command tools have no result summary', () => {
  for (const extra of [
    { completed: false }, { output: 'unknown' }, { tool: 'read_file' }, { input: {} },
  ]) {
    for (const active of [true, false]) {
      const row = toChatRows([item('a', 'tool', { tool: 'Bash', completed: true,
        input: { command: 'npm test' }, output: 'ℹ pass 5\nℹ fail 0\n', ...extra })], active)[0]!;
      assert.ok(row.kind === 'tool');
      assert.equal(row.entry.commandResult, undefined);
    }
  }
});

test('commit results respect desktop exit-code parsing and the tool error flag', () => {
  for (const code of [undefined, ' 0 ', 'invalid', '9007199254740992', '1', '-1']) {
    for (const isError of [true, false]) {
      const row = toChatRows([item('a', 'tool', { tool: 'Bash', completed: true,
        input: { command: 'git commit -m x' }, output: '[main abc1234] x\n', code, isError })], false)[0]!;
      assert.ok(row.kind === 'tool');
      const expected = code === ' 0 ' || (!isError && code !== '1' && code !== '-1');
      assert.equal(Boolean(row.entry.commandResult), expected);
    }
  }
});

test('a message the model read mid-turn (N41) is an ordinary user row in its place, and the turn report stays', async () => {
  const { emptyTranscript, transcriptReducer } = await import('@amadeus/chat-core');
  const event = (state: typeof emptyTranscript, id: string, e: Parameters<typeof transcriptReducer>[1] extends infer A
    ? A extends { type: 'event'; event: infer E } ? E : never : never) => transcriptReducer(state, { type: 'event', id, event: e });
  let state = transcriptReducer(emptyTranscript, { type: 'user', id: 'm1', text: 'ilk iş' });
  state = event(state, 'turn:t1:1', { type: 'text', delta: 'önce' });
  state = event(state, 'turn:t1:2', { type: 'user_message', delta: 'ek', input_id: 'q1' });
  state = event(state, 'turn:t1:3', { type: 'text', delta: 'sonra' });
  state = event(state, 'turn:t1:4', { type: 'done', context_tokens: 1000, context_window: 200000 });
  const rows = toChatRows(state.items, false);
  assert.deepEqual(rows.filter((row) => row.kind !== 'context').map((row) => [row.key, row.kind]),
    [['m1', 'user'], ['turn:t1:1', 'text'], ['q1', 'user'], ['turn:t1:3', 'text']]);
  assert.equal(rows.at(-1)?.kind, 'context');
});

// H7.2e: a result written to the chat that made the automation is a text row with that automation as its source.
test('an automation result in its chat names the automation; any other text row has no source', () => {
  const rows = toChatRows([
    item('routine-result:7', 'text', { text: 'Dün 3 işlem bitti', source: { kind: 'automation', id: 7, name: 'Sabah\n\u{202E}özeti' } }),
    item('a', 'text', { text: 'Tamam' }),
  ], false);
  assert.deepEqual(rows[0], { key: 'routine-result:7', kind: 'text', text: 'Dün 3 işlem bitti', source: 'Otomasyon: Sabah özeti' });
  assert.deepEqual(rows[1], { key: 'a', kind: 'text', text: 'Tamam' });
});
