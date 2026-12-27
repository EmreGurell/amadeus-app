import {
  BadGatewayException,
  BadRequestException,
  ConflictException,
  Logger,
  NotFoundException,
  PayloadTooLargeException,
} from '@nestjs/common';
import { eq } from 'drizzle-orm';
import Database from 'better-sqlite3';
import {
  existsSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from 'node:fs';
import { basename, join, relative, resolve } from 'node:path';
import { tmpdir } from 'node:os';
import { createDb, type DrizzleDb } from '../db/client';
import {
  chatProjects,
  projectSourceChunks,
  projectSources,
} from '../db/schema';
import { chunkText } from './chunk-text';
import { ProjectSourcesService } from './project-sources.service';
import { UrlFetchError } from './url-fetch';
import type { UrlFetcher, UrlFetchResult } from './url-fetch';
import { VaultGatewayError } from './vault-gateway';
import type {
  VaultGatewayClient,
  VaultResolveResult,
} from './vault-gateway';

class FakeUrlFetcher implements UrlFetcher {
  result: UrlFetchResult | undefined;
  error: unknown;
  urls: string[] = [];

  async fetch(url: string): Promise<UrlFetchResult> {
    this.urls.push(url);
    if (this.error) throw this.error;
    if (!this.result) throw new Error('Fake URL response is not configured');
    return this.result;
  }
}

class FakeVaultGateway implements VaultGatewayClient {
  result: VaultResolveResult | undefined;
  error: unknown;

  async resolve(): Promise<VaultResolveResult> {
    if (this.error) throw this.error;
    if (!this.result) throw new Error('Fake vault response is not configured');
    return this.result;
  }
}

function urlResponse(statusCode: number, mime: string, body: string): UrlFetchResult {
  return {
    statusCode,
    headers: { 'content-type': mime },
    body: Buffer.from(body, 'utf8'),
  };
}

describe('ProjectSourcesService', () => {
  let db: DrizzleDb;
  let service: ProjectSourcesService;
  let projectId: number;
  let sourceRoot: string;
  let urlFetcher: FakeUrlFetcher;
  let vaultGateway: FakeVaultGateway;
  let previousSourceRoot: string | undefined;

  beforeEach(() => {
    previousSourceRoot = process.env.AMADEUS_PROJECT_SOURCES_DIR;
    sourceRoot = mkdtempSync(join(tmpdir(), 'amadeus-project-sources-test-'));
    process.env.AMADEUS_PROJECT_SOURCES_DIR = sourceRoot;
    db = createDb(':memory:');
    urlFetcher = new FakeUrlFetcher();
    vaultGateway = new FakeVaultGateway();
    service = new ProjectSourcesService(db, urlFetcher, vaultGateway);
    projectId = db
      .insert(chatProjects)
      .values({
        name: 'Test project',
        icon: 'book',
        color: 'blue',
        instructions: '',
        created_at: new Date(),
        updated_at: new Date(),
      })
      .returning()
      .get().id;
  });

  afterEach(() => {
    db.$client.close();
    if (previousSourceRoot === undefined)
      delete process.env.AMADEUS_PROJECT_SOURCES_DIR;
    else process.env.AMADEUS_PROJECT_SOURCES_DIR = previousSourceRoot;
    rmSync(sourceRoot, { recursive: true, force: true });
  });

  it('stores text and finds it with FTS5 trigram search', () => {
    const source = service.addText(projectId, {
      title: 'Notlar',
      text: '# Plan\n\nAjan kaynak dosyalarını arayabilir.',
    });

    expect(source).toMatchObject({
      kind: 'text',
      status: 'ready',
      summary_status: 'pending',
      has_file: false,
      summary: 'Plan Ajan kaynak dosyalarını arayabilir.',
    });
    expect(service.search(projectId, 'kaynak dosyaları')).toEqual(
      expect.arrayContaining([
        expect.objectContaining({
          source_id: source.id,
          title: 'Notlar',
          seq: 0,
        }),
      ]),
    );
    expect(service.list(projectId)[0]).not.toHaveProperty('content');
    expect(service.list(projectId)[0]).not.toHaveProperty('file_path');
    expect(service.get(projectId, source.id)).not.toHaveProperty('file_path');
    expect(() => service.list(999)).toThrow(NotFoundException);
  });

  it('accepts allowed file extensions and stores their raw bytes without case sensitivity', async () => {
    const bytes = Buffer.from('\uFEFF# Başlık\r\n\r\nMetin satırı');
    const saved = await service.addFile(projectId, {
      name: 'NOTES.MD',
      content_base64: bytes.toString('base64'),
    });
    const stored = db
      .select({ file_path: projectSources.file_path })
      .from(projectSources)
      .where(eq(projectSources.id, saved.id))
      .get();

    expect(saved).toMatchObject({
      kind: 'file',
      status: 'ready',
      content: '# Başlık\n\nMetin satırı',
      size_bytes: bytes.byteLength,
      summary_status: 'pending',
      has_file: true,
    });
    expect(service.search(projectId, 'Metin')).toHaveLength(1);
    expect(stored?.file_path).toBeTruthy();
    expect(readFileSync(stored!.file_path!)).toEqual(bytes);
    expect(service.get(projectId, saved.id)).not.toHaveProperty('file_path');
    expect(service.list(projectId)[0]).not.toHaveProperty('file_path');
  });

  it('stores unsupported extensions as error rows and keeps the raw file', async () => {
    const bytes = Buffer.from('rapor içeriği');
    const source = service.addFile(projectId, {
      name: 'rapor.xlsx',
      content_base64: bytes.toString('base64'),
    });
    const saved = await source;

    expect(saved).toMatchObject({
      status: 'error',
      summary_status: 'failed',
      has_file: true,
      error: 'Desteklenmeyen biçim',
      content: '',
    });
    expect(
      db
        .select()
        .from(projectSourceChunks)
        .where(eq(projectSourceChunks.source_id, saved.id))
        .all(),
    ).toEqual([]);
    expect(service.search(projectId, 'rapor')).toEqual([]);
    const stored = db
      .select({ file_path: projectSources.file_path })
      .from(projectSources)
      .where(eq(projectSources.id, saved.id))
      .get();
    expect(readFileSync(stored!.file_path!)).toEqual(bytes);
  });

  it('stores NUL-containing files as unsupported while retaining raw bytes', async () => {
    const source = service.addFile(projectId, {
      name: 'nul.txt',
      content_base64: Buffer.from([65, 0, 66]).toString('base64'),
    });

    expect(await source).toMatchObject({
      status: 'error',
      error: 'Desteklenmeyen biçim',
      has_file: true,
      content: '',
    });
  });

  it('rejects files larger than 10 MB before creating a source', async () => {
    const content = Buffer.alloc(10 * 1024 * 1024 + 1).toString('base64');

    await expect(
      service.addFile(projectId, {
        name: 'large.txt',
        content_base64: content,
      }),
    ).rejects.toThrow(PayloadTooLargeException);
    expect(service.list(projectId)).toEqual([]);
  });

  it('marks extracted file text over 2 MB as an error, keeps the raw file and stores no chunks', async () => {
    const content = Buffer.alloc(2 * 1024 * 1024 + 1, 97).toString('base64');
    const source = await service.addFile(projectId, {
      name: 'large.txt',
      content_base64: content,
    });

    expect(source).toMatchObject({
      status: 'error',
      summary_status: 'failed',
      has_file: true,
      error: 'Metin çok büyük',
      content: '',
    });
    expect(
      db
        .select()
        .from(projectSourceChunks)
        .where(eq(projectSourceChunks.source_id, source.id))
        .all(),
    ).toEqual([]);
  });

  it('keeps a textless PDF as a failed source and preserves its raw bytes', async () => {
    const bytes = readFileSync(join(__dirname, '__fixtures__', 'empty-page.pdf'));
    const source = await service.addFile(projectId, {
      name: 'empty-page.pdf',
      content_base64: bytes.toString('base64'),
    });
    const stored = db
      .select({ file_path: projectSources.file_path })
      .from(projectSources)
      .where(eq(projectSources.id, source.id))
      .get();

    expect(source).toMatchObject({
      status: 'error',
      summary_status: 'failed',
      error: 'PDF içinde metin bulunamadı',
      content: '',
      has_file: true,
    });
    expect(readFileSync(stored!.file_path!)).toEqual(bytes);
  });

  it('stores a broken PDF parse as an error source instead of rejecting the request', async () => {
    Logger.overrideLogger(false);
    try {
      const bytes = Buffer.from('not a PDF');
      const source = await service.addFile(projectId, {
        name: 'broken.pdf',
        content_base64: bytes.toString('base64'),
      });

      expect(source).toMatchObject({
        status: 'error',
        summary_status: 'failed',
        error: 'PDF okunamadı',
        has_file: true,
      });
    } finally {
      Logger.overrideLogger(new Logger());
    }
  });

  it('rejects text whose UTF-8 representation exceeds 200 KB', () => {
    expect(() =>
      service.addText(projectId, { title: 'Uzun', text: 'ı'.repeat(102_401) }),
    ).toThrow(PayloadTooLargeException);
    expect(service.list(projectId)).toEqual([]);
  });

  it('sanitizes stored names and keeps every source path inside its project directory', async () => {
    const source = await service.addFile(projectId, {
      name: '../../outside/Çalışma adı.txt',
      content_base64: Buffer.from('safe content').toString('base64'),
    });
    const stored = db
      .select({ file_path: projectSources.file_path })
      .from(projectSources)
      .where(eq(projectSources.id, source.id))
      .get();
    const projectDirectory = resolve(sourceRoot, String(projectId));
    const filePath = resolve(stored!.file_path!);
    const relativePath = relative(projectDirectory, filePath);
    const storedName = basename(filePath);

    expect(relativePath).not.toMatch(/^\.\./u);
    expect(relativePath).not.toContain('/');
    expect(storedName).toMatch(
      new RegExp(`^${source.id}-[A-Za-z0-9._-]{1,80}$`, 'u'),
    );
    expect(storedName).not.toContain('..');
    expect(readFileSync(filePath, 'utf8')).toBe('safe content');
  });

  it('removes a stored file only after deleting its source row and chunks', async () => {
    const source = await service.addFile(projectId, {
      name: 'remove-me.txt',
      content_base64: Buffer.from('benzersiz aranabilir içerik').toString(
        'base64',
      ),
    });
    const filePath = db
      .select({ file_path: projectSources.file_path })
      .from(projectSources)
      .where(eq(projectSources.id, source.id))
      .get()!.file_path!;
    expect(service.search(projectId, 'benzersiz')).toHaveLength(1);

    await service.remove(projectId, source.id);

    expect(existsSync(filePath)).toBe(false);
    expect(service.search(projectId, 'benzersiz')).toEqual([]);
    expect(
      db
        .select()
        .from(projectSourceChunks)
        .where(eq(projectSourceChunks.source_id, source.id))
        .all(),
    ).toEqual([]);
    expect(() => service.get(projectId, source.id)).toThrow(NotFoundException);
  });

  it('removes source rows if storing their raw file fails', async () => {
    const blockedRoot = join(sourceRoot, 'not-a-directory');
    writeFileSync(blockedRoot, 'file');
    process.env.AMADEUS_PROJECT_SOURCES_DIR = blockedRoot;

    await expect(
      service.addFile(projectId, {
        name: 'failure.txt',
        content_base64: Buffer.from('content').toString('base64'),
      }),
    ).rejects.toThrow();
    process.env.AMADEUS_PROJECT_SOURCES_DIR = sourceRoot;

    expect(service.list(projectId)).toEqual([]);
  });

  it('removes the project source directory after project deletion commits', async () => {
    await service.addFile(projectId, {
      name: 'project-file.txt',
      content_base64: Buffer.from('project content').toString('base64'),
    });
    const projectDirectory = join(sourceRoot, String(projectId));
    expect(existsSync(projectDirectory)).toBe(true);

    db.transaction((tx) => {
      service.removeAllForProject(projectId, tx);
      tx.delete(chatProjects).where(eq(chatProjects.id, projectId)).run();
    });
    for (
      let attempt = 0;
      attempt < 20 && existsSync(projectDirectory);
      attempt += 1
    ) {
      await new Promise<void>((done) => setTimeout(done, 5));
    }

    expect(existsSync(projectDirectory)).toBe(false);
  });

  it('applies the latest schema and FTS triggers to an empty database', () => {
    const sourceColumns = db.$client
      .prepare('PRAGMA table_info(project_sources)')
      .all() as Array<{ name: string }>;
    const chunkColumns = db.$client
      .prepare('PRAGMA table_info(project_source_chunks)')
      .all() as Array<{ name: string }>;
    const triggers = db.$client
      .prepare(
        `
      SELECT name FROM sqlite_master WHERE type = 'trigger'
        AND (name LIKE 'project_source_chunks_%' OR name = 'project_source_chunk_embeddings_delete')
    `,
      )
      .all() as Array<{ name: string }>;

    expect(sourceColumns.map(({ name }) => name)).toEqual(
      expect.arrayContaining([
        'file_path',
        'summary_status',
        'ref_kind',
        'ref_count',
        'content_version',
      ]),
    );
    expect(chunkColumns.map(({ name }) => name)).toContain('search_text');
    expect(triggers.map(({ name }) => name)).toEqual(
      expect.arrayContaining([
        'project_source_chunks_ai',
        'project_source_chunks_ad',
        'project_source_chunks_au',
        'project_source_chunk_embeddings_delete',
      ]),
    );

    const journalPath = join(__dirname, '../../drizzle/meta/_journal.json');
    const journal = JSON.parse(readFileSync(journalPath, 'utf8')) as {
      entries: Array<{ idx: number; tag: string }>;
    };
    // Later migrations may follow; this test only needs the range-index one present.
    expect(journal.entries).toContainEqual(
      expect.objectContaining({
        idx: 45,
        tag: '0045_project_source_embedding_range_indexes',
      }),
    );
    expect(journal.entries.map(({ idx }) => idx)).toEqual(
      journal.entries.map((_, index) => index),
    );
    expect(
      journal.entries.every(({ tag }) =>
        existsSync(join(__dirname, '../../drizzle', `${tag}.sql`)),
      ),
    ).toBe(true);
  });

  it('migrates existing source content, summaries, chunks, and search results without loss', () => {
    const legacy = new Database(':memory:');
    legacy.function('tr_lower', (value: string) => value.toLowerCase());
    try {
      const migrations = join(__dirname, '../../drizzle');
      const journal = JSON.parse(
        readFileSync(join(migrations, 'meta/_journal.json'), 'utf8'),
      ) as {
        entries: Array<{ idx: number; tag: string }>;
      };
      for (const entry of journal.entries.filter(({ idx }) => idx <= 42)) {
        legacy.exec(readFileSync(join(migrations, `${entry.tag}.sql`), 'utf8'));
      }
      legacy
        .prepare(
          `INSERT INTO chat_projects (id, name, icon, color, instructions, created_at, updated_at)
        VALUES (1, 'Legacy', 'book', 'blue', '', 1, 1)`,
        )
        .run();
      legacy
        .prepare(
          `INSERT INTO project_sources (id, project_id, kind, title, size_bytes, status, summary_status, summary, content, created_at, updated_at)
        VALUES (1, 1, 'text', 'Existing', 15, 'ready', 'ready', 'Existing summary', 'searchable text', 1, 1)`,
        )
        .run();
      legacy
        .prepare(
          `INSERT INTO project_source_chunks (source_id, seq, text, search_text)
        VALUES (1, 0, 'searchable text', 'searchable text')`,
        )
        .run();
      const before = legacy
        .prepare('SELECT * FROM project_sources')
        .get() as Record<string, unknown>;
      const chunks = legacy
        .prepare('SELECT * FROM project_source_chunks')
        .all();

      legacy.exec(
        readFileSync(
          join(migrations, '0043_project_source_content_version.sql'),
          'utf8',
        ),
      );

      expect(legacy.prepare('SELECT * FROM project_sources').get()).toEqual({
        ...before,
        content_version: 1,
      });
      expect(
        legacy.prepare('SELECT * FROM project_source_chunks').all(),
      ).toEqual(chunks);
      expect(
        legacy
          .prepare(
            "SELECT rowid FROM project_source_fts WHERE project_source_fts MATCH 'searchable'",
          )
          .all(),
      ).toHaveLength(1);
    } finally {
      legacy.close();
    }
  });

  it('returns initial content versions for text, file, and URL summary work', async () => {
    const text = service.addText(projectId, {
      title: 'Text',
      text: 'text content',
    });
    const file = await service.addFile(projectId, {
      name: 'file.txt',
      content_base64: Buffer.from('file content').toString('base64'),
    });
    urlFetcher.result = urlResponse(200, 'text/plain', 'URL content');
    const url = await service.addUrl(projectId, {
      url: 'https://example.com/version',
    });
    for (const source of [text, file, url]) {
      expect(source).toMatchObject({ content_version: 1 });
      expect(service.listPendingSummaries()).toContainEqual(
        expect.objectContaining({
          id: source.id,
          content_version: 1,
          updated_at: source.updated_at,
        }),
      );
      expect(service.list(projectId)).toContainEqual(
        expect.objectContaining({ id: source.id, content_version: 1 }),
      );
    }
  });

  it('rejects stale summary and failure writes after a refresh within the same second', async () => {
    jest.useFakeTimers({ now: new Date('2026-10-12T00:00:00.000Z') });
    try {
      urlFetcher.result = urlResponse(200, 'text/plain', 'Old URL content');
      const source = await service.addUrl(projectId, {
        url: 'https://example.com/refresh-version',
      });
      urlFetcher.result = urlResponse(200, 'text/plain', 'New URL content');
      const refreshed = await service.refreshUrl(projectId, source.id);
      expect(refreshed.updated_at).toEqual(source.updated_at);
      expect(refreshed).toMatchObject({
        content_version: 2,
        content: 'New URL content',
        summary_status: 'pending',
      });

      for (const result of [{ summary: 'Old summary' }, { failed: true }]) {
        expect(() =>
          service.setSummary(projectId, source.id, {
            ...result,
            if_content_version: 1,
          }),
        ).toThrow(new ConflictException('Kaynak özet yazılırken değişti'));
        expect(service.get(projectId, source.id)).toEqual(refreshed);
      }
      expect(service.listPendingSummaries()).toContainEqual(
        expect.objectContaining({
          id: source.id,
          content_head: 'New URL content',
          content_version: 2,
        }),
      );
      service.setSummary(projectId, source.id, {
        summary: 'New summary',
        if_content_version: 2,
      });
      expect(service.get(projectId, source.id)).toMatchObject({
        summary: 'New summary',
        summary_status: 'ready',
        content_version: 2,
      });
    } finally {
      jest.useRealTimers();
    }
  });

  it('supports optional timestamp guards and preserves unconditional summary writes', () => {
    const source = service.addText(projectId, {
      title: 'Versioned',
      text: 'current content',
    });
    for (const result of [{ summary: 'Stale' }, { failed: true }]) {
      expect(() =>
        service.setSummary(projectId, source.id, {
          ...result,
          if_updated_at: new Date(
            source.updated_at.getTime() + 500,
          ).toISOString(),
        }),
      ).toThrow(new ConflictException('Kaynak özet yazılırken değişti'));
      expect(service.get(projectId, source.id)).toEqual(source);
    }
    service.setSummary(projectId, source.id, {
      summary: 'Current',
      if_updated_at: source.updated_at.toISOString(),
    });
    expect(service.get(projectId, source.id)).toMatchObject({
      summary: 'Current',
      summary_status: 'ready',
      content_version: 1,
    });
    service.setSummary(projectId, source.id, { failed: true });
    expect(service.get(projectId, source.id)).toMatchObject({
      summary: 'Current',
      summary_status: 'failed',
      content_version: 1,
    });
    service.setSummary(projectId, source.id, { summary: 'Legacy write' });
    expect(service.get(projectId, source.id)).toMatchObject({
      summary: 'Legacy write',
      summary_status: 'ready',
      content_version: 1,
    });
  });

  it('checks the version atomically when content changes between reading and writing', () => {
    const source = service.addText(projectId, { title: 'Concurrent', text: 'Old content' });
    const originalUpdate = db.update.bind(db);
    const update = jest.spyOn(db, 'update').mockImplementationOnce((table) => {
      db.$client.prepare(`UPDATE project_sources SET content_version = content_version + 1,
        content = 'New content', summary = 'New content', summary_status = 'pending' WHERE id = ?`).run(source.id);
      return originalUpdate(table);
    });
    try {
      expect(() => service.setSummary(projectId, source.id, {
        summary: 'Old summary', if_content_version: 1,
      })).toThrow(new ConflictException('Kaynak özet yazılırken değişti'));
      expect(service.get(projectId, source.id)).toMatchObject({
        content: 'New content', summary: 'New content', summary_status: 'pending', content_version: 2,
      });
    } finally {
      update.mockRestore();
    }
  });

  it('sets summary state and lists ready pending summaries in id order with 6000 character heads', () => {
    const firstContent = '😀'.repeat(6_100);
    const first = service.addText(projectId, {
      title: 'First',
      text: firstContent,
    });
    const otherProjectId = db
      .insert(chatProjects)
      .values({
        name: 'Other project',
        icon: 'book',
        color: 'gray',
        instructions: '',
        created_at: new Date(),
        updated_at: new Date(),
      })
      .returning()
      .get().id;
    const second = service.addText(otherProjectId, {
      title: 'Second',
      text: 'second source',
    });
    const failed = service.addText(projectId, {
      title: 'Failed summary',
      text: 'temporary summary remains',
    });
    const pending = service.listPendingSummaries(2);
    const olderDate = new Date(0);
    db.update(projectSources)
      .set({ updated_at: olderDate })
      .where(eq(projectSources.id, first.id))
      .run();

    expect(pending.map(({ id }) => id)).toEqual([first.id, second.id]);
    const contentHead = Array.from(pending[0].content_head);
    expect(contentHead).toHaveLength(6_000);
    expect(contentHead[0]).toBe('😀');
    expect(contentHead.at(-1)).toBe('😀');
    expect(pending[1]).toMatchObject({
      id: second.id,
      project_id: otherProjectId,
      title: 'Second',
      kind: 'text',
    });

    service.setSummary(projectId, first.id, { summary: 'ö'.repeat(1_001) });
    service.setSummary(projectId, failed.id, { failed: true });

    expect(service.get(projectId, first.id)).toMatchObject({
      summary: 'ö'.repeat(1_000),
      summary_status: 'ready',
    });
    expect(
      service.get(projectId, first.id).updated_at.getTime(),
    ).toBeGreaterThan(olderDate.getTime());
    expect(service.get(projectId, failed.id)).toMatchObject({
      summary: 'temporary summary remains',
      summary_status: 'failed',
    });
    expect(service.listPendingSummaries()).toEqual([
      expect.objectContaining({ id: second.id }),
    ]);
  });

  it('deletes chunks and FTS matches when removing a text source', async () => {
    const source = service.addText(projectId, {
      title: 'Aranabilir',
      text: 'benzersiz aranabilir içerik',
    });
    expect(service.search(projectId, 'benzersiz')).toHaveLength(1);

    await service.remove(projectId, source.id);

    expect(
      db
        .select()
        .from(projectSourceChunks)
        .where(eq(projectSourceChunks.source_id, source.id))
        .all(),
    ).toEqual([]);
    expect(service.search(projectId, 'benzersiz')).toEqual([]);
    expect(() => service.get(projectId, source.id)).toThrow(NotFoundException);
  });

  it('hides a source owned by another project', async () => {
    const otherProjectId = db
      .insert(chatProjects)
      .values({
        name: 'Other project',
        icon: 'book',
        color: 'gray',
        instructions: '',
        created_at: new Date(),
        updated_at: new Date(),
      })
      .returning()
      .get().id;
    const source = service.addText(projectId, {
      title: 'Private',
      text: 'private content',
    });

    expect(() => service.get(otherProjectId, source.id)).toThrow(
      NotFoundException,
    );
    await expect(service.remove(otherProjectId, source.id)).rejects.toThrow(
      NotFoundException,
    );
  });

  it('finds substrings, and documents the kitabi inflection boundary', () => {
    const suffix = service.addText(projectId, {
      title: 'Ek',
      text: 'kitapçı dükkânı',
    });
    service.addText(projectId, { title: 'Çekim', text: 'kitabı okudum' });

    expect(
      service.search(projectId, 'kitap').map((row) => row.source_id),
    ).toContain(suffix.id);
    // Known trigram boundary: kitap is not a substring of kitabı, so no match is expected.
    expect(
      service
        .search(projectId, 'kitap')
        .every((row) => !row.snippet.includes('kitabı')),
    ).toBe(true);
    expect(
      service.search(projectId, 'kitap').map((row) => row.source_id),
    ).toEqual([suffix.id]);
  });

  it('finds Turkish dotted and dotless I and folded Turkish accents', () => {
    const light = service.addText(projectId, {
      title: 'Işık',
      text: 'Işık yanıyor',
    });
    const city = service.addText(projectId, {
      title: 'İstanbul',
      text: 'İstanbul güzel',
    });
    const child = service.addText(projectId, {
      title: 'Çocuk',
      text: 'çocuk kitap okuyor',
    });

    expect(
      service.search(projectId, 'ışık').map((row) => row.source_id),
    ).toContain(light.id);
    expect(
      service.search(projectId, 'istanbul').map((row) => row.source_id),
    ).toContain(city.id);
    expect(
      service.search(projectId, 'cocuk').map((row) => row.source_id),
    ).toContain(child.id);
    expect(
      service
        .search(projectId, 'cocuk')
        .find((row) => row.source_id === child.id)?.snippet,
    ).toContain('çocuk');
  });

  it('fetches the request URL and rejects equivalent URLs using a separate duplicate key', async () => {
    urlFetcher.result = urlResponse(200, 'text/plain; charset=utf-8', 'benzersiz web içeriği');
    const source = await service.addUrl(projectId, {
      url: 'https://docs.example/guide/?view=full#section',
    });

    expect(source).toMatchObject({
      kind: 'url',
      url: 'https://docs.example/guide/?view=full',
      title: 'docs.example/guide',
      mime: 'text/plain',
      size_bytes: Buffer.byteLength('benzersiz web içeriği'),
      content: 'benzersiz web içeriği',
      status: 'ready',
      summary_status: 'pending',
      has_file: false,
    });
    expect(urlFetcher.urls).toEqual(['https://docs.example/guide/?view=full']);
    expect(service.search(projectId, 'benzersiz')).toEqual(
      expect.arrayContaining([expect.objectContaining({ source_id: source.id })]),
    );
    await expect(
      service.addUrl(projectId, { url: 'https://docs.example/guide/?view=full#another' }),
    ).rejects.toThrow(new ConflictException('Bu adres zaten ekli'));
    await expect(
      service.addUrl(projectId, { url: 'https://DOCS.EXAMPLE/guide?view=full' }),
    ).rejects.toThrow(new ConflictException('Bu adres zaten ekli'));
  });

  it('blocks private and malformed URL targets before creating source rows', async () => {
    await expect(service.addUrl(projectId, { url: 'http://127.1/admin' })).rejects.toThrow(
      new BadRequestException('Bu adres engellendi'),
    );
    await expect(service.addUrl(projectId, { url: 'file:///etc/passwd' })).rejects.toThrow(
      new BadRequestException('Geçersiz adres'),
    );
    expect(urlFetcher).toBeDefined();
    expect(service.list(projectId)).toEqual([]);
  });

  it('stores fetch failures and unsupported content types as error sources', async () => {
    urlFetcher.error = new UrlFetchError('timeout', 'timeout');
    const timedOut = await service.addUrl(projectId, { url: 'https://slow.example/page' });
    expect(timedOut).toMatchObject({
      status: 'error',
      summary_status: 'failed',
      error: 'Zaman aşımı',
      content: '',
      size_bytes: 0,
    });

    urlFetcher.error = undefined;
    urlFetcher.result = urlResponse(404, 'text/html', '');
    const missing = await service.addUrl(projectId, { url: 'https://docs.example/missing' });
    expect(missing).toMatchObject({ status: 'error', error: 'Sayfa bulunamadı (404)' });

    urlFetcher.result = urlResponse(200, 'image/png', 'not extracted');
    const unsupported = await service.addUrl(projectId, { url: 'https://docs.example/image' });
    expect(unsupported).toMatchObject({
      status: 'error',
      error: 'Bu içerik türü desteklenmiyor',
      mime: 'image/png',
    });
    expect(service.list(projectId)).toHaveLength(3);
  });

  it('refreshes URL content and chunks, and resets summaries to pending', async () => {
    urlFetcher.result = urlResponse(200, 'text/html', '<title>Eski</title><main>eski içerik</main>');
    const source = await service.addUrl(projectId, { url: 'https://docs.example/guide' });
    service.setSummary(projectId, source.id, { summary: 'Önceki özet' });
    const oldDate = new Date(0);
    db.update(projectSources).set({ updated_at: oldDate }).where(eq(projectSources.id, source.id)).run();

    urlFetcher.result = urlResponse(200, 'text/html', '<title>Yeni başlık</title><article>yeni benzersiz içerik</article>');
    const refreshed = await service.refreshUrl(projectId, source.id);

    expect(refreshed).toMatchObject({
      title: 'Yeni başlık',
      content: 'yeni benzersiz içerik',
      status: 'ready',
      summary_status: 'pending',
      summary: 'yeni benzersiz içerik',
    });
    expect(refreshed.updated_at.getTime()).toBeGreaterThan(oldDate.getTime());
    expect(service.search(projectId, 'benzersiz').map(({ source_id }) => source_id)).toContain(source.id);
    expect(service.search(projectId, 'eski')).toEqual([]);
  });

  it('keeps the prior URL source unchanged when refresh fails and rejects non-URL refresh', async () => {
    urlFetcher.result = urlResponse(200, 'text/plain', 'önceki içerik');
    const source = await service.addUrl(projectId, { url: 'https://docs.example/stable' });
    const before = service.get(projectId, source.id);
    urlFetcher.error = new UrlFetchError('timeout', 'timeout');

    await expect(service.refreshUrl(projectId, source.id)).rejects.toThrow(
      new BadGatewayException('Zaman aşımı'),
    );
    expect(service.get(projectId, source.id)).toEqual(before);

    const text = service.addText(projectId, { title: 'Text', text: 'a text source' });
    await expect(service.refreshUrl(projectId, text.id)).rejects.toThrow(BadRequestException);
  });

  it('keeps vault summaries ready and excludes even legacy pending vaults', async () => {
    vaultGateway.result = { ref: 'Notes/Example', type: 'note', name: 'Example' };
    const note = await service.addVault(projectId, { ref: 'Notes/Example' });
    expect(note).toMatchObject({ summary: 'Obsidian notu', summary_status: 'ready' });
    const text = service.addText(projectId, { title: 'Text', text: 'Content' });
    db.update(projectSources)
      .set({ summary_status: 'pending' })
      .where(eq(projectSources.id, note.id))
      .run();
    expect(service.listPendingSummaries()).toEqual([
      expect.objectContaining({ id: text.id, kind: 'text', content_head: 'Content' }),
    ]);
  });

  it('creates live vault references, rejects duplicate refs, and maps gateway failures', async () => {
    vaultGateway.result = {
      ref: 'Projects/Amadeus',
      type: 'folder',
      name: 'Amadeus',
      notes: 7,
    };
    const folder = await service.addVault(projectId, { ref: 'Projects/Amadeus' });
    expect(folder).toMatchObject({
      kind: 'vault',
      title: 'Amadeus',
      vault_ref: 'Projects/Amadeus',
      ref_kind: 'folder',
      ref_count: 7,
      size_bytes: 0,
      content: '',
      summary: 'Obsidian klasörü · 7 not',
      summary_status: 'ready',
      status: 'ready',
    });
    await expect(service.addVault(projectId, { ref: 'Projects/Amadeus' })).rejects.toThrow(
      new ConflictException('Bu vault yolu zaten ekli'),
    );

    vaultGateway.error = new VaultGatewayError('Vault yolu geçersiz', 404);
    await expect(service.addVault(projectId, { ref: 'Missing' })).rejects.toThrow(
      new BadRequestException('Vault yolu geçersiz'),
    );
    vaultGateway.error = new Error('offline');
    await expect(service.addVault(projectId, { ref: 'Daily' })).rejects.toThrow(
      new BadGatewayException("Vault'a ulaşılamıyor"),
    );
    expect(service.list(projectId)).toHaveLength(1);
  });

  it('safely accepts quoted and FTS-special search text', () => {
    expect(() => service.search(projectId, 'foo" OR bar*')).not.toThrow();
    expect(service.search(projectId, 'foo" OR bar*')).toEqual([]);
    expect(service.search(projectId, 'a 12 !')).toEqual([]);
  });

  it('reads bounded character ranges and reports whether more content remains', () => {
    const source = service.addText(projectId, {
      title: 'Parçalı',
      text: 'Ağaçta kitap var',
    });

    expect(service.read(projectId, source.id, { offset: 7, limit: 5 })).toEqual(
      {
        source_id: source.id,
        title: 'Parçalı',
        offset: 7,
        text: 'kitap',
        total_chars: 16,
        truncated: true,
      },
    );
    expect(
      service.read(projectId, source.id, { offset: 12, limit: 8 }),
    ).toMatchObject({
      text: ' var',
      total_chars: 16,
      truncated: false,
    });
    expect(
      service.read(projectId, source.id, { offset: 0, limit: 50_000 }).text,
    ).toBe('Ağaçta kitap var');
  });

  it('counts emoji as one character when reporting truncated paged reads', () => {
    const source = service.addText(projectId, { title: 'Emoji', text: '😀ab' });

    const firstPage = service.read(projectId, source.id, { limit: 2 });
    const lastPage = service.read(projectId, source.id, {
      offset: Array.from(firstPage.text).length,
      limit: 2,
    });

    expect(firstPage).toMatchObject({
      text: '😀a',
      total_chars: 3,
      truncated: true,
    });
    expect(lastPage).toMatchObject({
      text: 'b',
      total_chars: 3,
      truncated: false,
    });
    expect(firstPage.text + lastPage.text).toBe('😀ab');
  });

  it('rejects additions after the project reaches 200 sources', () => {
    for (let index = 0; index < 200; index += 1) {
      service.addText(projectId, {
        title: `Source ${index}`,
        text: `content ${index}`,
      });
    }

    expect(() =>
      service.addText(projectId, { title: 'Too many', text: 'content' }),
    ).toThrow(ConflictException);
    expect(service.list(projectId)).toHaveLength(200);
  });

  describe('chunk writes larger than one SQL statement can bind', () => {
    const VARIABLE_BUDGET = 900;
    // 4 bound columns per chunk row: floor(900 / 4).
    const ROWS_PER_STATEMENT = 225;
    // One statement could bind 8,191 chunk rows at most (32,766 / 4).
    const SINGLE_STATEMENT_ROWS = 8_191;

    // 526-character lines in a page just over 5 MB (the URL body limit).
    const longPage = (label: string) =>
      Array.from(
        { length: 9_949 },
        (_, index) => `${label}${String(index).padStart(6, '0')} `.padEnd(526, 'x'),
      ).join('\n');
    // Text without natural breaks that chunkText() splits into exactly `count`.
    const textOfChunks = (count: number) =>
      count === 0 ? '' : 'a'.repeat(1_200 + (count - 1) * 1_050);
    const respondWith = (body: string) => {
      urlFetcher.result = urlResponse(200, 'text/plain', body);
    };
    const storedChunks = () =>
      db
        .select({ seq: projectSourceChunks.seq, text: projectSourceChunks.text })
        .from(projectSourceChunks)
        .orderBy(projectSourceChunks.id)
        .all();
    const expectedChunks = (content: string) =>
      chunkText(content).map((text, seq) => ({ seq, text }));
    // The number of variables each chunk insert binds.
    const spyOnChunkInserts = () => {
      const prepare = jest.spyOn(db.$client, 'prepare');
      return () =>
        prepare.mock.calls
          .map(([statement]) => statement)
          .filter((statement) => /^insert into "project_source_chunks"/.test(statement))
          .map((statement) => statement.split('?').length - 1);
    };
    const failOnThirdStatement = () =>
      db.$client.exec(`
        CREATE TRIGGER fail_chunk BEFORE INSERT ON project_source_chunks
        WHEN NEW.seq = ${ROWS_PER_STATEMENT * 2}
        BEGIN SELECT RAISE(ABORT, 'forced chunk failure'); END
      `);

    afterEach(() => jest.restoreAllMocks());

    it('adds and refreshes a source with more chunks than one statement can bind', async () => {
      const first = longPage('ilk');
      const second = longPage('yeni');
      expect(chunkText(first).length).toBeGreaterThan(SINGLE_STATEMENT_ROWS);

      respondWith(first);
      const source = await service.addUrl(projectId, { url: 'https://docs.example/huge' });
      expect(storedChunks()).toEqual(expectedChunks(first));
      expect(service.search(projectId, 'ilk009948')).not.toEqual([]);

      respondWith(second);
      await service.refreshUrl(projectId, source.id);
      expect(storedChunks()).toEqual(expectedChunks(second));
      expect(service.search(projectId, 'yeni009948')).not.toEqual([]);
      expect(service.search(projectId, 'ilk009948')).toEqual([]);
    }, 60_000);

    it.each([
      [0, []],
      [1, [1]],
      [ROWS_PER_STATEMENT - 1, [ROWS_PER_STATEMENT - 1]],
      [ROWS_PER_STATEMENT, [ROWS_PER_STATEMENT]],
      [ROWS_PER_STATEMENT + 1, [ROWS_PER_STATEMENT, 1]],
      [ROWS_PER_STATEMENT * 2, [ROWS_PER_STATEMENT, ROWS_PER_STATEMENT]],
      [ROWS_PER_STATEMENT * 2 + 1, [ROWS_PER_STATEMENT, ROWS_PER_STATEMENT, 1]],
    ])('writes %i chunks in statements of %j rows', async (count, rowsPerStatement) => {
      const content = textOfChunks(count);
      respondWith(content);
      const variables = spyOnChunkInserts();

      await service.addUrl(projectId, { url: 'https://docs.example/edge' });

      expect(variables()).toEqual(rowsPerStatement.map((rows) => rows * 4));
      expect(Math.max(0, ...variables())).toBeLessThanOrEqual(VARIABLE_BUDGET);
      expect(storedChunks()).toHaveLength(count);
      expect(storedChunks()).toEqual(expectedChunks(content));
    });

    it('leaves no source behind when a later statement of an add fails', async () => {
      respondWith(textOfChunks(ROWS_PER_STATEMENT * 3));
      failOnThirdStatement();

      await expect(
        service.addUrl(projectId, { url: 'https://docs.example/broken' }),
      ).rejects.toThrow('forced chunk failure');

      expect(service.list(projectId)).toEqual([]);
      expect(storedChunks()).toEqual([]);
    });

    it('keeps the old source and chunks whole when a later statement of a refresh fails', async () => {
      respondWith('önceki içerik');
      const source = await service.addUrl(projectId, { url: 'https://docs.example/keep' });
      const before = service.get(projectId, source.id);
      respondWith(textOfChunks(ROWS_PER_STATEMENT * 3));
      failOnThirdStatement();

      await expect(service.refreshUrl(projectId, source.id)).rejects.toThrow(
        'forced chunk failure',
      );

      expect(service.get(projectId, source.id)).toEqual(before);
      expect(storedChunks()).toEqual([{ seq: 0, text: 'önceki içerik' }]);
    });
  });
});
