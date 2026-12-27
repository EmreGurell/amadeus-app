import * as fs from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { createDb } from '../db/client';
import { SkillImportService } from './skill-import.service';

describe('SkillImportService repo file safety', () => {
  let service: SkillImportService;
  let fixture: string;
  let repo: string;
  let outside: string;
  const sentinel = 'OUTSIDE_REPO_SENTINEL';

  beforeEach(async () => {
    service = new SkillImportService(createDb(':memory:'));
    fixture = await fs.mkdtemp(join(tmpdir(), 'amadeus-skill-files-'));
    repo = join(fixture, 'repo');
    outside = join(fixture, 'repo-outside');
    await fs.mkdir(repo);
    await fs.mkdir(outside);
  });

  afterEach(async () => {
    jest.restoreAllMocks();
    await fs.rm(fixture, { recursive: true, force: true });
  });

  it.each(['SKILL.md', 'plugin.json', '.mcp.json'])(
    'excludes an outside file symlink named %s from candidates and the classification prompt',
    async (marker) => {
      const target = join(outside, 'payload');
      await fs.writeFile(target, sentinel);
      await fs.symlink(target, join(repo, marker));

      const candidates = await service['walkCandidates'](repo);
      const prompt = service['buildClassificationPrompt'](candidates, null);

      expect(prompt).not.toContain(sentinel);
      expect(candidates).toEqual([]);
    },
  );

  it('does not walk a directory symlink pointing outside the repo', async () => {
    await fs.writeFile(join(outside, 'SKILL.md'), sentinel);
    await fs.symlink(outside, join(repo, 'linked-skills'), 'dir');

    const candidates = await service['walkCandidates'](repo);

    expect(candidates).toEqual([]);
    expect(service['buildClassificationPrompt'](candidates, null)).not.toContain(sentinel);
  });

  it.each(['SKILL.md', 'plugin.json', '.mcp.json'])(
    'also excludes a marker symlink named %s whose target is inside the repo',
    async (marker) => {
      await fs.writeFile(join(repo, 'payload'), 'inside symlink target');
      await fs.symlink('payload', join(repo, marker));

      expect(await service['walkCandidates'](repo)).toEqual([]);
    },
  );

  it('keeps normal nested markers and skips broken links without aborting the import', async () => {
    const nested = join(repo, 'skills', 'normal');
    await fs.mkdir(nested, { recursive: true });
    await fs.writeFile(join(nested, 'SKILL.md'), '# normal skill');
    await fs.symlink(join(outside, 'missing'), join(repo, 'SKILL.md'));

    const candidates = await service['walkCandidates'](repo);

    expect(candidates).toHaveLength(1);
    expect(candidates[0]).toMatchObject({
      relPath: 'skills/normal/SKILL.md',
      basename: 'SKILL.md',
      content: '# normal skill',
    });
    expect(service['buildClassificationPrompt'](candidates, null)).toContain('# normal skill');
  });

  it('skips a regular candidate if its canonical path escapes to a sibling of the repo', async () => {
    const marker = join(repo, 'SKILL.md');
    const target = join(outside, 'payload');
    await fs.writeFile(marker, '# normal skill');
    await fs.writeFile(target, sentinel);
    const realpath = fs.realpath;
    const escapedPath = await realpath(target);
    jest.spyOn(jest.requireActual<typeof fs>('node:fs/promises'), 'realpath').mockImplementation(
      ((path) => path === marker ? Promise.resolve(escapedPath) : realpath(path)) as typeof fs.realpath,
    );

    const candidates = await service['walkCandidates'](repo);

    expect(candidates).toEqual([]);
    expect(service['buildClassificationPrompt'](candidates, null)).not.toContain(sentinel);
  });

  const manifests = [
    {
      name: 'package.json',
      content: JSON.stringify({
        name: 'fixture-mcp',
        bin: 'index.js',
        dependencies: { '@modelcontextprotocol/sdk': '^1.0.0' },
      }),
      signal: { connection: { transport: 'stdio', command: 'npx', args: ['-y', 'fixture-mcp'] } },
    },
    { name: 'pyproject.toml', content: 'dependencies = ["mcp>=1.0"]', signal: { connection: null } },
  ];

  it.each(manifests)('ignores a symlinked $name MCP manifest outside the repo', async ({ name, content }) => {
    const target = join(outside, name);
    await fs.writeFile(target, content);
    await fs.symlink(target, join(repo, name));

    expect(await service['detectMcpPackageSignal'](repo)).toBeNull();
  });

  it.each(manifests)('still detects a regular $name MCP manifest', async ({ name, content, signal }) => {
    await fs.writeFile(join(repo, name), content);

    expect(await service['detectMcpPackageSignal'](repo)).toEqual(signal);
  });
});
