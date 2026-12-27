import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import { mkdtemp, mkdir, writeFile, symlink, rm, access } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';
import { createDb } from '../db/client';
import { SkillImportService } from './skill-import.service';

const run = promisify(execFile);

describe('SkillImportService real partial-clone discovery', () => {
  it('leaves unrelated blobs missing and never materializes a symlink tree entry', async () => {
    const dir = await mkdtemp(join(tmpdir(), 'amadeus-discovery-repo-'));
    const repo = join(dir, 'repo');
    const outside = join(dir, 'outside');
    const service = new SkillImportService(createDb(':memory:'));
    try {
      await mkdir(join(repo, 'skills', 'normal'), { recursive: true });
      await writeFile(outside, 'OUTSIDE_TREE_SENTINEL');
      await writeFile(join(repo, 'skills', 'normal', 'SKILL.md'), '# Normal skill');
      await writeFile(join(repo, 'unrelated.bin'), 'UNRELATED_LARGE_BLOB'.repeat(100_000));
      await symlink(outside, join(repo, 'SKILL.md'));
      await run('git', ['init', '--quiet', repo]);
      await run('git', ['config', 'uploadpack.allowFilter', 'true'], { cwd: repo });
      await run('git', ['add', '-A'], { cwd: repo });
      await run('git', ['-c', 'user.name=Test', '-c', 'user.email=test@example.com', 'commit', '--quiet', '-m', 'fixture'], { cwd: repo });
      const { stdout: unrelatedOid } = await run('git', ['rev-parse', 'HEAD:unrelated.bin'], { cwd: repo });
      const walk = service['walkCandidates'].bind(service);
      const spy = jest.spyOn(service as any, 'walkCandidates').mockImplementation(async (...args: unknown[]) => {
        const clone = args[0] as string;
        await expect(access(join(clone, 'unrelated.bin'))).rejects.toThrow();
        await expect(access(join(clone, 'SKILL.md'))).rejects.toThrow();
        const { stdout } = await run('git', ['rev-list', '--objects', '--all', '--missing=print'], { cwd: clone });
        expect(stdout).toContain(`?${unrelatedOid.trim()}`);
        return walk(clone);
      });
      const fetch = jest.spyOn(global, 'fetch').mockResolvedValue({
        ok: true,
        json: async () => ({ output: JSON.stringify([{ file_path: 'skills/normal/SKILL.md', type: 'prompt', name: 'Normal', description: 'd' }]) }),
      } as Response);
      const result = await service.detect(pathToFileURL(repo).href);
      expect(result).toEqual({ ref: expect.stringMatching(/^[0-9a-f]{40}$/), candidates: [expect.objectContaining({ source_path: 'skills/normal/SKILL.md', content: '# Normal skill' })] });
      expect(JSON.stringify(fetch.mock.calls)).not.toContain('OUTSIDE_TREE_SENTINEL');
      expect(spy).toHaveBeenCalledTimes(1);
    } finally {
      jest.restoreAllMocks();
      await rm(dir, { recursive: true, force: true });
    }
  });
});
