#!/usr/bin/env node
import { parseArgs } from 'node:util';
import { mkdir, open } from 'node:fs/promises';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

async function main() {
  const { values } = parseArgs({ options: {
    'base-url': { type: 'string' }, prompt: { type: 'string' }, agent: { type: 'string' },
    out: { type: 'string' }, 'base-path': { type: 'string', default: '/gateway/v1' },
  } });
  const deviceCredential = process.env.AMADEUS_TOKEN;
  if (!deviceCredential) throw new Error('AMADEUS_TOKEN ortam değişkeni gerekli');
  if (!values['base-url'] || !values.prompt) throw new Error('--base-url ve --prompt gerekli');
  const baseUrl = new URL(values['base-url']);
  if (!['https:', 'http:'].includes(baseUrl.protocol) || baseUrl.username || baseUrl.password) {
    throw new Error('Geçerli bir HTTP adresi gerekli');
  }
  const prefix = values['base-path'].replace(/\/+$/, '');
  const response = await fetch(`${baseUrl.href.replace(/\/+$/, '')}${prefix}/chat/stream`, {
    method: 'POST',
    headers: { Authorization: `Bearer ${deviceCredential}`, Accept: 'application/x-ndjson', 'Content-Type': 'application/json' },
    body: JSON.stringify({ prompt: values.prompt, ...(values.agent ? { agent_id: values.agent } : {}) }),
  });
  if (!response.ok) throw new Error(`Sunucu yanıtı: ${response.status}`);
  if (!response.body) throw new Error('Sunucu akış gövdesi döndürmedi');
  const defaultDirectory = fileURLToPath(new URL('../fixtures/local/', import.meta.url));
  const output = values.out ?? resolve(defaultDirectory, `turn-${Date.now()}.ndjson`);
  await mkdir(dirname(output), { recursive: true });
  const file = await open(output, 'wx');
  let count = 0;
  const decoder = new TextDecoder();
  let pending = '';
  async function writeLine(line) {
    if (!line.trim()) return;
    try { JSON.parse(line); } catch { throw new Error('Geçersiz NDJSON yanıtı'); }
    await file.write(`${line}\n`);
    count++;
  }
  try {
    for await (const chunk of response.body) {
      pending += decoder.decode(chunk, { stream: true });
      let end;
      while ((end = pending.indexOf('\n')) !== -1) {
        await writeLine(pending.slice(0, end));
        pending = pending.slice(end + 1);
      }
    }
    pending += decoder.decode();
    if (pending.trim()) await writeLine(pending);
  } finally {
    await file.close();
  }
  console.log(`${count} olay yazıldı: ${output}`);
}

main().catch(() => {
  // Never print network/JSON/argument errors: they can contain credentials or chat text.
  console.error('Fixture kaydı başarısız; argümanları, AMADEUS_TOKEN ve yanıt biçimini kontrol edin.');
  process.exitCode = 1;
});
