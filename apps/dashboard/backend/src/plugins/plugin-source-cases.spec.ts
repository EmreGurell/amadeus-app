import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { parsePluginSource } from './plugin-source';

// The same examples the gateway tests (internal/harness/tools,
// ParsePluginInstallSource): the two parsers must not drift apart (H8.2-4).
interface Case {
  name: string;
  input: string | null;
  ok_go: boolean;
  ok_ts: boolean;
  url?: string | null;
  ref?: string | null;
  subdir?: string | null;
}

const file = join(__dirname, '..', '..', '..', '..', '..', 'internal', 'harness', 'tools', 'testdata', 'plugin_source_cases.json');
const { cases } = JSON.parse(readFileSync(file, 'utf8')) as { cases: Case[] };

describe('parsePluginSource shared examples', () => {
  it('has the table', () => {
    expect(cases.length).toBeGreaterThan(30);
  });

  it.each(cases.map((c) => [c.name, c] as const))('%s', (_name, c) => {
    const run = () => parsePluginSource(c.input);
    if (!c.ok_ts) {
      expect(run).toThrow();
      return;
    }
    const got = run();
    if (got.kind === 'folder') {
      // Only the backend takes a folder; the gateway's tool never does.
      expect(c.ok_go).toBe(false);
      return;
    }
    expect([got.url, got.ref, got.subdir]).toEqual([c.url, c.ref ?? null, c.subdir ?? null]);
  });

  it('refuses without repeating the input', () => {
    for (const c of cases.filter((x) => !x.ok_ts && typeof x.input === 'string' && x.input.trim().length > 3)) {
      try {
        parsePluginSource(c.input);
      } catch (error) {
        expect(String((error as Error).message)).not.toContain(c.input!.trim());
      }
    }
  });
});
