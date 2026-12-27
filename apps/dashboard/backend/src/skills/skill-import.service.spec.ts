import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import { mkdtemp, mkdir, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { BadRequestException } from '@nestjs/common';
import { AgentsService } from '../agents/agents.service';
import { createDb, type DrizzleDb } from '../db/client';
import { EventsService } from '../events/events.service';
import { SkillSecretsService } from './skill-secrets.service';
import { SkillsService } from './skills.service';
import { SkillImportService } from './skill-import.service';

const execFileAsync = promisify(execFile);

// makeGitRepo builds a real, throwaway local git repo with the given files
// and returns its path - detect() clones with real `git clone`, so these
// tests exercise the actual heuristic against actual git behavior instead
// of mocking the filesystem (per the vault's "gerçek doğrulama" standard).
async function makeGitRepo(files: Record<string, string>): Promise<string> {
  const dir = await mkdtemp(join(tmpdir(), 'amadeus-skill-import-fixture-'));
  await execFileAsync('git', ['init', '--quiet'], { cwd: dir });
  await execFileAsync('git', ['config', 'user.email', 'test@example.com'], { cwd: dir });
  await execFileAsync('git', ['config', 'user.name', 'Test'], { cwd: dir });
  for (const [relPath, content] of Object.entries(files)) {
    const full = join(dir, relPath);
    await mkdir(join(full, '..'), { recursive: true });
    await writeFile(full, content, 'utf8');
  }
  await execFileAsync('git', ['add', '-A'], { cwd: dir });
  await execFileAsync('git', ['commit', '--quiet', '-m', 'init'], { cwd: dir });
  return dir;
}

// mockAiRoute stubs global.fetch so classifyWithAi's POST to the gateway's
// /v1/route returns a canned classification - the AI call itself is never
// real in tests (no quota, no flakiness), only the git operations are real.
function mockAiRoute(classification: unknown): jest.Mock {
  const fetchMock = jest.fn().mockResolvedValue({
    ok: true,
    json: async () => ({ output: JSON.stringify(classification) }),
  });
  global.fetch = fetchMock as unknown as typeof fetch;
  return fetchMock;
}

describe('SkillImportService', () => {
  let db: DrizzleDb;
  let skillsService: SkillsService;
  let importService: SkillImportService;
  const fixtures: string[] = [];

  beforeEach(() => {
    db = createDb(':memory:');
    const events = new EventsService(db);
    skillsService = new SkillsService(db, new SkillSecretsService(), new AgentsService(db, events), events);
    importService = new SkillImportService(db);
  });

  afterEach(async () => {
    await Promise.all(fixtures.splice(0).map((d) => rm(d, { recursive: true, force: true })));
  });

  it('classifies a root SKILL.md as prompt and reads its real content verbatim', async () => {
    const repo = await makeGitRepo({ 'SKILL.md': '# hello\nSKILL_E2E_MARKER_abc' });
    fixtures.push(repo);
    mockAiRoute([
      { file_path: 'SKILL.md', type: 'prompt', name: 'Hello', description: 'a test skill' },
    ]);

    const result = await importService.detect(repo);

    expect(result.ref).toMatch(/^[0-9a-f]{40}$/);
    expect(result.candidates).toHaveLength(1);
    expect(result.candidates[0]).toMatchObject({
      type: 'prompt',
      name: 'Hello',
      description: 'a test skill',
      source_path: 'SKILL.md',
      connection: null,
    });
    expect(result.candidates[0].content).toContain('SKILL_E2E_MARKER_abc');
  });

  it('classifies multiple nested skills/*/SKILL.md files into separate candidates', async () => {
    const repo = await makeGitRepo({
      'skills/accessibility/SKILL.md': '# accessibility\nWCAG content',
      'skills/security/SKILL.md': '# security\nOWASP content',
    });
    fixtures.push(repo);
    mockAiRoute([
      {
        file_path: 'skills/accessibility/SKILL.md',
        type: 'prompt',
        name: 'Accessibility',
        description: 'WCAG audits',
      },
      { file_path: 'skills/security/SKILL.md', type: 'prompt', name: 'Security', description: 'OWASP audits' },
    ]);

    const result = await importService.detect(repo);

    expect(result.candidates).toHaveLength(2);
    const byName = Object.fromEntries(result.candidates.map((c) => [c.name, c]));
    expect(byName.Accessibility.content).toContain('WCAG content');
    expect(byName.Security.content).toContain('OWASP content');
  });

  it('classifies .claude-plugin/plugin.json as prompt with null content (real clone materializes the full plugin)', async () => {
    const repo = await makeGitRepo({
      '.claude-plugin/plugin.json': '{"name":"x"}',
      'README.md': 'not a skill file',
    });
    fixtures.push(repo);
    mockAiRoute([
      {
        file_path: '.claude-plugin/plugin.json',
        type: 'prompt',
        name: 'X Plugin',
        description: 'a real plugin structure',
      },
    ]);

    const result = await importService.detect(repo);

    expect(result.candidates).toHaveLength(1);
    expect(result.candidates[0].content).toBeNull();
    expect(result.candidates[0].source_path).toBe('.claude-plugin/plugin.json');
  });

  it('classifies .mcp.json as mcp and parses the real connection from its own content, not from AI', async () => {
    const repo = await makeGitRepo({
      '.mcp.json': JSON.stringify({
        mcpServers: { myserver: { command: 'npx', args: ['-y', 'my-pkg'] } },
      }),
    });
    fixtures.push(repo);
    mockAiRoute([
      { file_path: '.mcp.json', type: 'mcp', name: 'My Server', description: 'an mcp tool server' },
    ]);

    const result = await importService.detect(repo);

    expect(result.candidates).toHaveLength(1);
    expect(result.candidates[0].connection).toEqual({
      transport: 'stdio',
      command: 'npx',
      args: ['-y', 'my-pkg'],
      env: undefined,
    });
  });

  it('includes a repo-level mcp package signal candidate when the AI classifies file_path=""', async () => {
    const repo = await makeGitRepo({
      'package.json': JSON.stringify({
        name: 'my-mcp-server',
        bin: 'dist/index.js',
        dependencies: { '@modelcontextprotocol/sdk': '^1.0.0' },
      }),
    });
    fixtures.push(repo);
    mockAiRoute([
      { file_path: '', type: 'mcp', name: 'My MCP Server', description: 'whole-repo mcp package' },
    ]);

    const result = await importService.detect(repo);

    expect(result.candidates).toHaveLength(1);
    expect(result.candidates[0].source_path).toBe('');
    expect(result.candidates[0].connection).toEqual({
      transport: 'stdio',
      command: 'npx',
      args: ['-y', 'my-mcp-server'],
    });
  });

  it('drops a classification whose file_path was never offered as a candidate (hallucination guard)', async () => {
    const repo = await makeGitRepo({ 'SKILL.md': '# real' });
    fixtures.push(repo);
    mockAiRoute([
      { file_path: 'SKILL.md', type: 'prompt', name: 'Real', description: 'real' },
      { file_path: 'made/up/path/SKILL.md', type: 'prompt', name: 'Fake', description: 'never offered' },
    ]);

    const result = await importService.detect(repo);

    expect(result.candidates).toHaveLength(1);
    expect(result.candidates[0].name).toBe('Real');
  });

  it('returns no candidates without ever calling the AI when nothing matches (no wasted quota)', async () => {
    const repo = await makeGitRepo({ 'README.md': 'just a readme' });
    fixtures.push(repo);
    const fetchMock = mockAiRoute([]);

    const result = await importService.detect(repo);

    expect(result.candidates).toEqual([]);
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it('returns empty candidates (not an error) when the AI call fails', async () => {
    const repo = await makeGitRepo({ 'SKILL.md': '# x' });
    fixtures.push(repo);
    global.fetch = jest.fn().mockRejectedValue(new Error('gateway unreachable')) as unknown as typeof fetch;

    const result = await importService.detect(repo);

    expect(result.candidates).toEqual([]);
  });

  it('returns empty candidates (not an error) when the AI response is not valid JSON', async () => {
    const repo = await makeGitRepo({ 'SKILL.md': '# x' });
    fixtures.push(repo);
    global.fetch = jest.fn().mockResolvedValue({
      ok: true,
      json: async () => ({ output: 'I looked at the repo and it has one skill.' }),
    }) as unknown as typeof fetch;

    const result = await importService.detect(repo);

    expect(result.candidates).toEqual([]);
  });

  it('parses AI output wrapped in a markdown code fence', async () => {
    const repo = await makeGitRepo({ 'SKILL.md': '# x' });
    fixtures.push(repo);
    global.fetch = jest.fn().mockResolvedValue({
      ok: true,
      json: async () => ({
        output:
          'Here is my analysis:\n```json\n' +
          JSON.stringify([{ file_path: 'SKILL.md', type: 'prompt', name: 'X', description: 'd' }]) +
          '\n```',
      }),
    }) as unknown as typeof fetch;

    const result = await importService.detect(repo);

    expect(result.candidates).toHaveLength(1);
    expect(result.candidates[0].name).toBe('X');
  });

  it('flags existing_skill_id per (repo_url, source_path) - not per repo_url alone', async () => {
    const repo = await makeGitRepo({
      'skills/a/SKILL.md': '# a',
      'skills/b/SKILL.md': '# b',
    });
    fixtures.push(repo);

    const createdA = await skillsService.create({
      name: 'A',
      description: 'd',
      type: 'prompt',
      source: 'github',
      repo_url: repo,
      source_path: 'skills/a/SKILL.md',
      content: '# a',
    });

    mockAiRoute([
      { file_path: 'skills/a/SKILL.md', type: 'prompt', name: 'A', description: 'd' },
      { file_path: 'skills/b/SKILL.md', type: 'prompt', name: 'B', description: 'd' },
    ]);

    const result = await importService.detect(repo);
    const byPath = Object.fromEntries(result.candidates.map((c) => [c.source_path, c]));
    expect(byPath['skills/a/SKILL.md'].existing_skill_id).toBe(createdA.id);
    expect(byPath['skills/b/SKILL.md'].existing_skill_id).toBeNull();
  });

  it('throws BadRequestException for an unreachable/nonexistent repo', async () => {
    await expect(importService.detect('/tmp/amadeus-does-not-exist-xyz')).rejects.toThrow(
      BadRequestException,
    );
  });

  it('throws BadRequestException for a blank repo_url', async () => {
    await expect(importService.detect('')).rejects.toThrow(BadRequestException);
  });

  describe('draftFromText (M3 spec 3e)', () => {
    it('returns the AI draft parsed from a real /v1/route call', async () => {
      const fetchMock = mockAiRoute({
        name: 'Haftalık rapor',
        description: 'Haftalık ilerleme raporu yazar',
        content: '## Amaç\n\n{{PROJE_ADI}} için haftalık rapor yaz.',
      });

      const draft = await importService.draftFromText('Her hafta X projesi için rapor yazıyorum...');

      expect(draft.name).toBe('Haftalık rapor');
      expect(draft.content).toContain('{{PROJE_ADI}}');
      const call = fetchMock.mock.calls[0];
      expect(call[0]).toContain('/v1/route');
      const body = JSON.parse((call[1] as RequestInit).body as string);
      expect(body.brand).toBe('claude');
      expect(body.prompt).toContain('Her hafta X projesi için rapor yazıyorum');
      // H8.2-0: the turn that reads unvetted text has no tools, hooks or plugins.
      const toolsAt = body.args.indexOf('--tools');
      expect(body.args[toolsAt + 1]).toBe('');
      expect(body.args).toContain('{"disableAllHooks":true,"enabledPlugins":{}}');
    });

    it('parses AI output wrapped in a markdown code fence', async () => {
      const fetchMock = jest.fn().mockResolvedValue({
        ok: true,
        json: async () => ({
          output: '```json\n{"name":"X","description":"Y","content":"Z"}\n```',
        }),
      });
      global.fetch = fetchMock as unknown as typeof fetch;

      const draft = await importService.draftFromText('bir şey');
      expect(draft).toEqual({ name: 'X', description: 'Y', content: 'Z' });
    });

    it('returns an explicit failure draft (not a throw) when the AI call fails', async () => {
      global.fetch = jest.fn().mockRejectedValue(new Error('network')) as unknown as typeof fetch;

      const draft = await importService.draftFromText('bir şey');
      expect(draft.content).toBe('');
      expect(draft.description).toMatch(/ulaşılamadı/);
    });

    it('returns an explicit failure draft when the AI response is not valid JSON', async () => {
      const fetchMock = jest.fn().mockResolvedValue({ ok: true, json: async () => ({ output: 'not json' }) });
      global.fetch = fetchMock as unknown as typeof fetch;

      const draft = await importService.draftFromText('bir şey');
      expect(draft.content).toBe('');
      expect(draft.description).toMatch(/ayrıştırılamadı/);
    });

    it('throws BadRequestException for blank text', async () => {
      await expect(importService.draftFromText('')).rejects.toThrow(BadRequestException);
      await expect(importService.draftFromText('   ')).rejects.toThrow(BadRequestException);
    });
  });
});
