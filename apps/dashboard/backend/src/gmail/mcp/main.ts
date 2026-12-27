import { createInterface } from 'node:readline';
import { GmailClient } from './gmail-client';
import { handleLine } from './server';

// Stdout carries protocol messages only; diagnostics go to stderr and never
// include mail content, tokens or addresses.
const client = new GmailClient();
const pending = new Set<Promise<void>>();

const lines = createInterface({ input: process.stdin, crlfDelay: Infinity });
lines.on('line', (line) => {
  if (line.trim() === '') return;
  const task = handleLine(line, client)
    .then((out) => {
      if (out !== null) process.stdout.write(`${out}\n`);
    })
    .catch(() => {
      process.stderr.write('gmail mcp: request failed\n');
    })
    .finally(() => pending.delete(task));
  pending.add(task);
});
lines.on('close', () => {
  void Promise.allSettled([...pending]).then(() => process.exit(0));
});
