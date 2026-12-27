import assert from 'node:assert/strict';
import test from 'node:test';
import { parseNdjson, readerToChunks } from './ndjson.ts';

async function* chunks(...values: (string | Uint8Array)[]) { yield* values; }
async function collect(values: AsyncIterable<unknown>) {
  const result = [];
  for await (const value of values) result.push(value);
  return result;
}

test('NDJSON supports multiple lines, CRLF, empty lines and an unterminated last line', async () => {
  assert.deepEqual(await collect(parseNdjson(chunks('1\r\n\n  \n2\n3'))), [1, 2, 3]);
});
test('NDJSON joins split lines', async () => {
  assert.deepEqual(await collect(parseNdjson(chunks('{"a":', '1}\n{"b"', ':2}\n'))), [{ a: 1 }, { b: 2 }]);
});
test('NDJSON decodes multibyte UTF-8 at every byte boundary', async () => {
  const bytes = new TextEncoder().encode('{"text":"ş🙂"}\n');
  for (let split = 1; split < bytes.length; split++) {
    assert.deepEqual(await collect(parseNdjson(chunks(bytes.slice(0, split), bytes.slice(split)))), [{ text: 'ş🙂' }]);
  }
});
test('NDJSON errors identify physical line without exposing content', async () => {
  await assert.rejects(collect(parseNdjson(chunks('1\n\nprivate-content\n'))), error => {
    assert.ok(error instanceof Error);
    assert.match(error.message, /satır 3/);
    assert.ok(!error.message.includes('private-content'));
    return true;
  });
});
test('reader releases its lock on completion and cancels on early exit', async () => {
  let cancelled = false;
  const stream = new ReadableStream<Uint8Array>({
    start(controller) { controller.enqueue(new Uint8Array([1])); },
    cancel() { cancelled = true; },
  });
  for await (const _chunk of readerToChunks(stream.getReader())) break;
  assert.equal(cancelled, true);
  assert.equal(stream.locked, false);
  const complete = new ReadableStream<Uint8Array>({ start(controller) { controller.close(); } });
  await collect(readerToChunks(complete.getReader()));
  assert.equal(complete.locked, false);
});
