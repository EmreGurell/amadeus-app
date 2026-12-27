import {
  BadGatewayException,
  BadRequestException,
  ConflictException,
  Inject,
  Injectable,
  NotFoundException,
  Optional,
  PayloadTooLargeException,
} from '@nestjs/common';
import { and, asc, eq, inArray, sql } from 'drizzle-orm';
import { mkdir, open, rm } from 'node:fs/promises';
import { dirname, join, resolve } from 'node:path';
import { chunkForBinding } from '../db/bound-variables';
import { DB } from '../db/database.module';
import { resolveDbPath, type DrizzleDb } from '../db/client';
import {
  chatProjects,
  projectSourceChunks,
  projectSources,
  type ProjectSourceKind,
  type ProjectSourceRow,
  type ProjectSourceStatus,
} from '../db/schema';
import { chunkText } from './chunk-text';
import { extractText } from './extract-text';
import { foldForSearch } from './fold-text';
import { htmlToText } from './html-to-text';
import { fuseRanks, HYBRID_CANDIDATES, searchVectors, type EmbeddingSearchOptions, type ProjectSourceSearchResponse } from './hybrid-search';
import {
  BlockedAddressError,
  InvalidUrlError,
  HttpUrlFetcher,
  normalizeSourceUrl,
  sourceRequestUrl,
  URL_FETCHER,
  SUPPORTED_URL_MIMES,
  UrlFetchError,
  type UrlFetcher,
  type UrlFetchResult,
} from './url-fetch';
import {
  VAULT_GATEWAY_CLIENT,
  HttpVaultGatewayClient,
  VaultGatewayError,
  type VaultGatewayClient,
  type VaultResolveResult,
} from './vault-gateway';

const MAX_PROJECT_SOURCES = 200;
const MAX_FILE_BYTES = 10 * 1024 * 1024;
const MAX_TEXT_BYTES = 200 * 1024;
const MAX_SEARCH_LIMIT = 20;
const DEFAULT_SEARCH_LIMIT = 8;
const MAX_READ_LIMIT = 20_000;
const DEFAULT_READ_LIMIT = 8_000;
const MAX_SNIPPET_CHARS = 240;
const SUMMARY_CHARS = 200;
const MAX_SUMMARY_CHARS = 1_000;
const SUMMARY_CONTENT_HEAD_CHARS = 6_000;
const BASE64_PATTERN = /^[A-Za-z0-9+/]*={0,2}$/u;
const MAX_URL_TITLE_CHARS = 200;
const MILLISECONDS_PER_SECOND = 1_000;

export type ProjectSourceTransaction = Parameters<
  Parameters<DrizzleDb['transaction']>[0]
>[0];

export interface AddFileInput {
  name: string;
  content_base64: string;
}

export interface AddTextInput {
  title: string;
  text: string;
}

export interface AddUrlInput {
  url: unknown;
}

export interface AddVaultInput {
  ref: unknown;
}

interface UrlSourceResult {
  title: string;
  mime: string | null;
  size_bytes: number;
  status: ProjectSourceStatus;
  error: string | null;
  content: string;
}

export interface ProjectSourceReadOptions {
  offset?: number;
  limit?: number;
}

export interface ProjectSourceReadResult {
  source_id: number;
  title: string;
  offset: number;
  text: string;
  total_chars: number;
  truncated: boolean;
}

export interface ProjectSourceSearchResult {
  source_id: number;
  title: string;
  seq: number;
  snippet: string;
  score: number;
}

interface KeywordSearchRow extends Omit<ProjectSourceSearchResult, 'snippet'> {
  text: string;
}

export type ProjectSourceView = Omit<ProjectSourceRow, 'file_path'> & {
  has_file: boolean;
};

export interface PendingProjectSourceSummary {
  id: number;
  project_id: number;
  title: string;
  kind: ProjectSourceRow['kind'];
  content_head: string;
  updated_at: Date;
  content_version: number;
}

export interface ProjectSourceSummaryUpdate {
  summary?: string;
  failed?: boolean;
  if_updated_at?: string;
  if_content_version?: number;
}

export function assertSummaryVersionConditions(input: {
  if_updated_at?: unknown;
  if_content_version?: unknown;
}): void {
  if (
    input.if_content_version !== undefined &&
    (typeof input.if_content_version !== 'number' ||
      !Number.isSafeInteger(input.if_content_version) ||
      input.if_content_version < 1)
  ) {
    throw new BadRequestException(
      'if_content_version geçerli bir kaynak sürümü olmalı',
    );
  }
  if (
    input.if_updated_at !== undefined &&
    (typeof input.if_updated_at !== 'string' ||
      !Number.isFinite(new Date(input.if_updated_at).getTime()))
  ) {
    throw new BadRequestException('if_updated_at geçerli bir tarih olmalı');
  }
}

function summaryVersionCondition(input: ProjectSourceSummaryUpdate) {
  return and(
    input.if_content_version === undefined
      ? undefined
      : eq(projectSources.content_version, input.if_content_version),
    input.if_updated_at === undefined
      ? undefined
      : sql`${projectSources.updated_at} * ${MILLISECONDS_PER_SECOND} = ${new Date(input.if_updated_at).getTime()}`,
  );
}

function assertNonEmptyString(
  value: unknown,
  field: string,
): asserts value is string {
  if (typeof value !== 'string' || value.trim().length === 0) {
    throw new BadRequestException(`${field} boş olamaz`);
  }
}

function decodeBase64File(encoded: unknown): Buffer {
  const maxEncodedLength = 4 * Math.ceil(MAX_FILE_BYTES / 3);
  if (typeof encoded !== 'string') {
    throw new BadRequestException('content_base64 geçerli Base64 olmalı');
  }
  if (encoded.length > maxEncodedLength) throw new PayloadTooLargeException();
  if (encoded.length % 4 !== 0 || !BASE64_PATTERN.test(encoded)) {
    throw new BadRequestException('content_base64 geçerli Base64 olmalı');
  }
  const bytes = Buffer.from(encoded, 'base64');
  if (bytes.toString('base64') !== encoded) {
    throw new BadRequestException('content_base64 geçerli Base64 olmalı');
  }
  if (bytes.byteLength > MAX_FILE_BYTES) throw new PayloadTooLargeException();
  return bytes;
}

function makeSummary(content: string): string {
  const meaningful = content
    .split('\n')
    .map((line) => line.replace(/^\s*#{1,6}\s*/u, '').trim())
    .filter((line) => line.length > 0)
    .join(' ');
  return Array.from(meaningful).slice(0, SUMMARY_CHARS).join('');
}

function buildMatchExpression(query: string): string {
  return (foldForSearch(query).match(/[\p{L}\p{N}_]+/gu) ?? [])
    .filter((term) => Array.from(term).length >= 3)
    .map((term) => `"${term.replace(/"/gu, '""')}"`)
    .join(' OR ');
}

function clampLimit(value: number, fallback: number, maximum: number): number {
  if (!Number.isFinite(value)) return fallback;
  return Math.max(0, Math.min(Math.floor(value), maximum));
}

function createSnippet(text: string, terms: string[]): string {
  const chars = Array.from(text);
  if (chars.length <= MAX_SNIPPET_CHARS) return text;

  const folded = foldForSearch(text);
  const matchIndex = terms
    .map((term) => folded.indexOf(foldForSearch(term)))
    .find((index) => index >= 0);
  const matchOffset =
    matchIndex === undefined
      ? 0
      : Array.from(folded.slice(0, matchIndex)).length;
  const start = Math.max(
    0,
    Math.min(
      matchOffset - Math.floor(MAX_SNIPPET_CHARS / 2),
      chars.length - MAX_SNIPPET_CHARS,
    ),
  );
  return chars.slice(start, start + MAX_SNIPPET_CHARS).join('');
}

function safeFileName(name: string): string {
  const safe = name
    .replace(/[^A-Za-z0-9._-]/gu, '_')
    .replace(/\.{2,}/gu, '_')
    .slice(0, 80);
  return safe || 'file';
}

function projectSourcesRoot(): string {
  const configured = process.env.AMADEUS_PROJECT_SOURCES_DIR;
  const root =
    configured && configured.length > 0
      ? configured
      : join(dirname(resolveDbPath()), 'project-sources');
  return resolve(root);
}

function sourceFilePath(
  projectId: number,
  sourceId: number,
  name: string,
): string {
  return join(
    projectSourcesRoot(),
    String(projectId),
    `${sourceId}-${safeFileName(name)}`,
  );
}

function assertPaginationValue(
  value: number,
  field: string,
  allowZero: boolean,
): void {
  if (!Number.isSafeInteger(value) || value < (allowZero ? 0 : 1)) {
    throw new BadRequestException(`${field} geçerli bir tam sayı olmalı`);
  }
}

@Injectable()
export class ProjectSourcesService {
  constructor(
    @Inject(DB) private readonly db: DrizzleDb,
    @Optional()
    @Inject(URL_FETCHER)
    private readonly urlFetcher: UrlFetcher = new HttpUrlFetcher(),
    @Optional()
    @Inject(VAULT_GATEWAY_CLIENT)
    private readonly vaultGateway: VaultGatewayClient =
      new HttpVaultGatewayClient(),
  ) {}

  list(projectId: number) {
    this.assertProjectExists(projectId);
    const rows = this.db
      .select({
        id: projectSources.id,
        project_id: projectSources.project_id,
        kind: projectSources.kind,
        title: projectSources.title,
        mime: projectSources.mime,
        size_bytes: projectSources.size_bytes,
        status: projectSources.status,
        summary_status: projectSources.summary_status,
        error: projectSources.error,
        summary: projectSources.summary,
        content_version: projectSources.content_version,
        url: projectSources.url,
        vault_ref: projectSources.vault_ref,
        ref_kind: projectSources.ref_kind,
        ref_count: projectSources.ref_count,
        file_path: projectSources.file_path,
        created_at: projectSources.created_at,
        updated_at: projectSources.updated_at,
      })
      .from(projectSources)
      .where(eq(projectSources.project_id, projectId))
      .orderBy(asc(projectSources.created_at), asc(projectSources.id))
      .all();
    return rows.map(({ file_path, ...row }) => ({
      ...row,
      has_file: file_path !== null,
    }));
  }

  get(projectId: number, sourceId: number): ProjectSourceView {
    return this.toView(this.getSourceRow(projectId, sourceId));
  }

  async addFile(
    projectId: number,
    input: AddFileInput,
  ): Promise<ProjectSourceView> {
    assertNonEmptyString(input?.name, 'name');
    const bytes = decodeBase64File(input.content_base64);
    const extraction = await extractText({ name: input.name, bytes });
    const source = this.insertSource(projectId, {
      kind: 'file',
      title: input.name,
      mime: null,
      size_bytes: bytes.byteLength,
      status: extraction.ok ? 'ready' : 'error',
      error: extraction.ok ? null : extraction.error,
      content: extraction.ok ? extraction.text : '',
      file_path: null,
    });
    return this.storeSourceFile(source, projectId, input.name, bytes);
  }

  addText(projectId: number, input: AddTextInput): ProjectSourceView {
    assertNonEmptyString(input?.title, 'title');
    if (typeof input.text !== 'string')
      throw new BadRequestException('text metin olmalı');
    const sizeBytes = Buffer.byteLength(input.text, 'utf8');
    if (sizeBytes > MAX_TEXT_BYTES) throw new PayloadTooLargeException();
    return this.toView(
      this.insertSource(projectId, {
        kind: 'text',
        title: input.title,
        mime: null,
        size_bytes: sizeBytes,
        status: 'ready',
        error: null,
        content: input.text,
        file_path: null,
      }),
    );
  }

  async addUrl(
    projectId: number,
    input: AddUrlInput,
  ): Promise<ProjectSourceView> {
    let url: string;
    let urlKey: string;
    try {
      url = sourceRequestUrl(input?.url);
      urlKey = normalizeSourceUrl(url);
    } catch (error) {
      if (error instanceof BlockedAddressError) {
        throw new BadRequestException('Bu adres engellendi');
      }
      throw new BadRequestException('Geçersiz adres');
    }
    this.assertProjectExists(projectId);
    this.assertUrlNotAdded(projectId, urlKey);
    let fetched: UrlSourceResult;
    try {
      fetched = await this.fetchUrlSource(url);
    } catch (error) {
      if (error instanceof BlockedAddressError) {
        throw new BadRequestException('Bu adres engellendi');
      }
      if (error instanceof InvalidUrlError) {
        throw new BadRequestException('Geçersiz adres');
      }
      fetched = {
        title: url,
        mime: null,
        size_bytes: error instanceof UrlFetchError ? error.sizeBytes : 0,
        status: 'error',
        error:
          error instanceof UrlFetchError && error.reason === 'timeout'
            ? 'Zaman aşımı'
            : error instanceof UrlFetchError && error.reason === 'too_large'
              ? 'Sayfa çok büyük'
              : 'Adres alınamadı',
        content: '',
      };
    }
    return this.toView(
      this.insertSource(projectId, {
        kind: 'url',
        title: fetched.title,
        mime: fetched.mime,
        size_bytes: fetched.size_bytes,
        status: fetched.status,
        error: fetched.error,
        content: fetched.content,
        file_path: null,
        url,
      }),
    );
  }

  async addVault(
    projectId: number,
    input: AddVaultInput,
  ): Promise<ProjectSourceView> {
    assertNonEmptyString(input?.ref, 'ref');
    this.assertProjectExists(projectId);
    const ref = input.ref.trim();
    let resolved: VaultResolveResult;
    try {
      resolved = await this.vaultGateway.resolve(ref);
    } catch (error) {
      if (error instanceof VaultGatewayError && [400, 404].includes(error.statusCode)) {
        throw new BadRequestException(error.message);
      }
      throw new BadGatewayException("Vault'a ulaşılamıyor");
    }
    if (resolved.ref.trim().length === 0) {
      throw new BadGatewayException('Gateway yanıtı geçersiz');
    }
    const summary =
      resolved.type === 'folder'
        ? `Obsidian klasörü · ${resolved.notes ?? 0} not`
        : 'Obsidian notu';
    return this.toView(
      this.insertSource(projectId, {
        kind: 'vault',
        title: resolved.name,
        mime: null,
        size_bytes: 0,
        status: 'ready',
        error: null,
        content: '',
        file_path: null,
        vault_ref: resolved.ref,
        ref_kind: resolved.type,
        ref_count: resolved.type === 'folder' ? (resolved.notes ?? null) : null,
        summary,
      }),
    );
  }

  async refreshUrl(projectId: number, sourceId: number): Promise<ProjectSourceView> {
    const source = this.getSourceRow(projectId, sourceId);
    if (source.kind !== 'url' || source.url === null) {
      throw new BadRequestException('Yalnız URL kaynakları yenilenebilir');
    }
    let fetched: UrlSourceResult;
    try {
      fetched = await this.fetchUrlSource(source.url);
    } catch (error) {
      throw new BadGatewayException(shortUrlFetchError(error));
    }
    if (fetched.status !== 'ready') {
      throw new BadGatewayException(fetched.error ?? 'Adres alınamadı');
    }

    const now = new Date();
    const saved = this.db.transaction((tx) => {
      tx.delete(projectSourceChunks)
        .where(eq(projectSourceChunks.source_id, source.id))
        .run();
      const updated = tx
        .update(projectSources)
        .set({
          title: fetched.title,
          mime: fetched.mime,
          size_bytes: fetched.size_bytes,
          status: 'ready',
          summary_status: 'pending',
          error: null,
          summary: makeSummary(fetched.content),
          content: fetched.content,
          content_version: sql`${projectSources.content_version} + 1`,
          updated_at: now,
        })
        .where(eq(projectSources.id, source.id))
        .returning()
        .get();
      if (!updated) throw new NotFoundException(`Kaynak bulunamadı: ${sourceId}`);
      this.insertChunks(tx, source.id, fetched.content);
      return updated;
    });
    return this.toView(saved);
  }

  async remove(projectId: number, sourceId: number): Promise<void> {
    const source = this.getSourceRow(projectId, sourceId);
    this.db.transaction((tx) => {
      tx.delete(projectSourceChunks)
        .where(eq(projectSourceChunks.source_id, sourceId))
        .run();
      tx.delete(projectSources).where(eq(projectSources.id, sourceId)).run();
    });
    if (source.file_path)
      await this.removeFileBestEffort(source.file_path, projectId);
  }

  removeAllForProject(projectId: number, tx?: ProjectSourceTransaction): void {
    if (!tx) {
      this.db.transaction((transaction) =>
        this.deleteAllForProject(projectId, transaction),
      );
      this.scheduleProjectDirectoryRemoval(projectId);
      return;
    }
    this.deleteAllForProject(projectId, tx);
    this.scheduleProjectDirectoryRemoval(projectId);
  }

  search(projectId: number, query: string, limit?: number): ProjectSourceSearchResult[];
  search(projectId: number, query: string, limit: number | undefined, options: EmbeddingSearchOptions): Promise<ProjectSourceSearchResponse>;
  search(projectId: number, query: string, limit = DEFAULT_SEARCH_LIMIT, options?: EmbeddingSearchOptions): ProjectSourceSearchResult[] | Promise<ProjectSourceSearchResponse> {
    return options === undefined
      ? this.keywordSearch(projectId, query, limit)
      : this.hybridSearch(projectId, query, limit, options);
  }

  private async hybridSearch(projectId: number, query: string, limit: number, options: EmbeddingSearchOptions): Promise<ProjectSourceSearchResponse> {
    const resultLimit = clampLimit(limit, DEFAULT_SEARCH_LIMIT, MAX_SEARCH_LIMIT);
    const keyword = this.keywordSearch(projectId, query, HYBRID_CANDIDATES, HYBRID_CANDIDATES);
    if (resultLimit === 0) return { results: [], mode: 'keyword' };
    const vector = await searchVectors(this.db, projectId, options);
    if (vector === null) return { results: keyword.slice(0, resultLimit), mode: 'keyword' };
    return { results: fuseRanks(keyword, vector, resultLimit), mode: 'hybrid' };
  }

  private keywordSearch(
    projectId: number,
    query: string,
    limit = DEFAULT_SEARCH_LIMIT,
    maximum = MAX_SEARCH_LIMIT,
  ): ProjectSourceSearchResult[] {
    this.assertProjectExists(projectId);
    const foldedQuery = foldForSearch(typeof query === 'string' ? query : '');
    const expression = buildMatchExpression(foldedQuery);
    const resultLimit = clampLimit(
      limit,
      DEFAULT_SEARCH_LIMIT,
      maximum,
    );
    if (expression.length === 0 || resultLimit === 0) return [];
    const terms = (foldedQuery.match(/[\p{L}\p{N}_]+/gu) ?? []).filter(
      (term) => Array.from(term).length >= 3,
    );
    return this.keywordRows(projectId, expression, resultLimit)
      .map(({ source_id, title, seq, text, score }) => ({
        source_id,
        title,
        seq,
        snippet: createSnippet(text, terms),
        score,
      }));
  }

  private keywordRows(projectId: number, expression: string, limit: number): KeywordSearchRow[] {
    return this.db.$client
      .prepare(
        `
      SELECT c.source_id, s.title, c.seq, c.text,
        bm25(project_source_fts) AS score
      FROM project_source_fts
      JOIN project_source_chunks c ON c.id = project_source_fts.rowid
      JOIN project_sources s ON s.id = c.source_id
      WHERE project_source_fts MATCH ? AND s.project_id = ?
      ORDER BY bm25(project_source_fts), c.source_id, c.seq
      LIMIT ?
    `,
      )
      .all(expression, projectId, limit) as KeywordSearchRow[];
  }

  read(
    projectId: number,
    sourceId: number,
    options: ProjectSourceReadOptions = {},
  ): ProjectSourceReadResult {
    const source = this.getSourceRow(projectId, sourceId);
    if (source.kind === 'vault') {
      throw new ConflictException('Vault kaynağı gateway üzerinden okunur');
    }
    const offset = options.offset ?? 0;
    const requestedLimit = options.limit ?? DEFAULT_READ_LIMIT;
    assertPaginationValue(offset, 'offset', true);
    assertPaginationValue(requestedLimit, 'limit', false);
    const limit = Math.min(requestedLimit, MAX_READ_LIMIT);
    const chars = Array.from(source.content);
    const text = chars.slice(offset, offset + limit).join('');
    return {
      source_id: source.id,
      title: source.title,
      offset,
      text,
      total_chars: chars.length,
      truncated: offset + Array.from(text).length < chars.length,
    };
  }

  setSummary(
    projectId: number,
    sourceId: number,
    input: ProjectSourceSummaryUpdate,
  ): void {
    this.getSourceRow(projectId, sourceId);
    assertSummaryVersionConditions(input);
    if (input.failed !== true && typeof input.summary !== 'string') {
      throw new BadRequestException('summary veya failed gerekli');
    }
    const updated = this.db
      .update(projectSources)
      .set({
        summary_status: input.failed === true ? 'failed' : 'ready',
        updated_at: new Date(),
        ...(input.failed === true
          ? {}
          : {
              summary: Array.from(input.summary as string)
                .slice(0, MAX_SUMMARY_CHARS)
                .join(''),
            }),
      })
      .where(
        and(
          eq(projectSources.id, sourceId),
          eq(projectSources.project_id, projectId),
          summaryVersionCondition(input),
        ),
      )
      .returning({ id: projectSources.id })
      .get();
    if (!updated) throw new ConflictException('Kaynak özet yazılırken değişti');
  }

  listPendingSummaries(limit = 20): PendingProjectSourceSummary[] {
    assertPaginationValue(limit, 'limit', true);
    const rows = this.db
      .select({
        id: projectSources.id,
        project_id: projectSources.project_id,
        title: projectSources.title,
        content_head: sql<string>`substr(${projectSources.content}, 1, ${SUMMARY_CONTENT_HEAD_CHARS})`,
        kind: projectSources.kind,
        updated_at: projectSources.updated_at,
        content_version: projectSources.content_version,
      })
      .from(projectSources)
      .where(
        sql`${projectSources.status} = 'ready' AND ${projectSources.summary_status} = 'pending' AND ${projectSources.kind} <> 'vault'`,
      )
      .orderBy(asc(projectSources.id))
      .limit(limit)
      .all();
    return rows;
  }

  private getSourceRow(projectId: number, sourceId: number): ProjectSourceRow {
    this.assertProjectExists(projectId);
    const row = this.db
      .select()
      .from(projectSources)
      .where(eq(projectSources.id, sourceId))
      .get();
    if (!row || row.project_id !== projectId) {
      throw new NotFoundException(`Kaynak bulunamadı: ${sourceId}`);
    }
    return row;
  }

  private insertSource(
    projectId: number,
    input: {
      kind: ProjectSourceKind;
      title: string;
      mime: string | null;
      size_bytes: number;
      status: ProjectSourceStatus;
      error: string | null;
      content: string;
      file_path: string | null;
      url?: string | null;
      vault_ref?: string | null;
      ref_kind?: 'note' | 'folder' | null;
      ref_count?: number | null;
      summary?: string;
    },
  ): ProjectSourceRow {
    return this.db.transaction((tx) => {
      this.assertProjectExists(projectId, tx);
      const count =
        tx
          .select({ count: sql<number>`count(*)` })
          .from(projectSources)
          .where(eq(projectSources.project_id, projectId))
          .get()?.count ?? 0;
      if (count >= MAX_PROJECT_SOURCES) {
        throw new ConflictException('Bir projede en çok 200 kaynak olabilir');
      }
      if (input.kind === 'url' && input.url && this.sourceExistsByUrl(tx, projectId, input.url)) {
        throw new ConflictException('Bu adres zaten ekli');
      }
      if (
        input.kind === 'vault' &&
        input.vault_ref &&
        this.sourceExistsByVaultRef(tx, projectId, input.vault_ref)
      ) {
        throw new ConflictException('Bu vault yolu zaten ekli');
      }
      const now = new Date();
      const row = tx
        .insert(projectSources)
        .values({
          project_id: projectId,
          kind: input.kind,
          title: input.title,
          mime: input.mime,
          size_bytes: input.size_bytes,
          status: input.status,
          summary_status:
            input.kind === 'vault'
              ? 'ready'
              : input.status === 'error'
                ? 'failed'
                : 'pending',
          error: input.error,
          summary: input.summary ?? makeSummary(input.content),
          content: input.content,
          content_version: 1,
          file_path: input.file_path,
          url: input.url ?? null,
          vault_ref: input.vault_ref ?? null,
          ref_kind: input.ref_kind ?? null,
          ref_count: input.ref_count ?? null,
          created_at: now,
          updated_at: now,
        })
        .returning()
        .get();
      const chunks = chunkText(input.content);
      this.insertChunks(tx, row.id, input.content, chunks);
      return row;
    });
  }

  private insertChunks(
    tx: ProjectSourceTransaction,
    sourceId: number,
    content: string,
    chunks = chunkText(content),
  ): void {
    if (chunks.length === 0) return;
    const rows = chunks.map((text, seq) => ({
      source_id: sourceId,
      seq,
      text,
      search_text: foldForSearch(text),
    }));
    for (const group of chunkForBinding(rows, Object.keys(rows[0]).length)) {
      tx.insert(projectSourceChunks).values(group).run();
    }
  }

  private sourceExistsByUrl(
    tx: ProjectSourceTransaction,
    projectId: number,
    url: string,
  ): boolean {
    const urlKey = normalizeSourceUrl(url);
    return tx
      .select({ url: projectSources.url })
      .from(projectSources)
      .where(
        sql`${projectSources.project_id} = ${projectId} AND ${projectSources.kind} = 'url'`,
      )
      .all()
      .some((source) => source.url !== null && normalizeSourceUrl(source.url) === urlKey);
  }

  private sourceExistsByVaultRef(
    tx: ProjectSourceTransaction,
    projectId: number,
    ref: string,
  ): boolean {
    return (
      tx
        .select({ id: projectSources.id })
        .from(projectSources)
        .where(
          sql`${projectSources.project_id} = ${projectId} AND ${projectSources.kind} = 'vault' AND ${projectSources.vault_ref} = ${ref}`,
        )
        .limit(1)
        .get() !== undefined
    );
  }

  private assertUrlNotAdded(projectId: number, url: string): void {
    const urlKey = normalizeSourceUrl(url);
    const existingUrls = this.db
      .select({ url: projectSources.url })
      .from(projectSources)
      .where(
        sql`${projectSources.project_id} = ${projectId} AND ${projectSources.kind} = 'url'`,
      )
      .all();
    if (
      existingUrls.some(
        (source) => source.url !== null && normalizeSourceUrl(source.url) === urlKey,
      )
    ) {
      throw new ConflictException('Bu adres zaten ekli');
    }
  }

  private async fetchUrlSource(url: string): Promise<UrlSourceResult> {
    const response = await this.urlFetcher.fetch(url);
    return this.urlResponseToSource(url, response);
  }

  private async urlResponseToSource(
    url: string,
    response: UrlFetchResult,
  ): Promise<UrlSourceResult> {
    const mime = responseMime(response);
    const titleFallback = urlTitleFallback(normalizeSourceUrl(url));
    const sizeBytes = response.body.byteLength;
    if (response.statusCode < 200 || response.statusCode >= 300) {
      return {
        title: titleFallback,
        mime: mime || null,
        size_bytes: sizeBytes,
        status: 'error',
        error: httpStatusError(response.statusCode),
        content: '',
      };
    }
    if (!SUPPORTED_URL_MIMES.has(mime)) {
      return {
        title: titleFallback,
        mime: mime || null,
        size_bytes: sizeBytes,
        status: 'error',
        error: 'Bu içerik türü desteklenmiyor',
        content: '',
      };
    }

    let content = '';
    let title = titleFallback;
    if (mime === 'application/pdf') {
      const extracted = await extractText({ name: 'source.pdf', bytes: response.body });
      if (!extracted.ok) {
        return {
          title,
          mime,
          size_bytes: sizeBytes,
          status: 'error',
          error: extracted.error,
          content: '',
        };
      }
      content = extracted.text;
    } else {
      const decoded = decodeUrlBody(response.body, mime, response.headers['content-type']);
      if (mime === 'text/html' || mime === 'application/xhtml+xml') {
        const extracted = htmlToText(decoded);
        content = extracted.text;
        title = truncateTitle(extracted.title || titleFallback);
      } else {
        content = decoded;
      }
    }
    return {
      title: truncateTitle(title),
      mime,
      size_bytes: sizeBytes,
      status: 'ready',
      error: null,
      content,
    };
  }


  private toView(row: ProjectSourceRow): ProjectSourceView {
    const { file_path, ...source } = row;
    return { ...source, has_file: file_path !== null };
  }

  private async storeSourceFile(
    source: ProjectSourceRow,
    projectId: number,
    name: string,
    bytes: Buffer,
  ): Promise<ProjectSourceView> {
    const filePath = sourceFilePath(projectId, source.id, name);
    let fileHandle: Awaited<ReturnType<typeof open>> | null = null;
    let fileCreated = false;
    try {
      await mkdir(dirname(filePath), { recursive: true });
      fileHandle = await open(filePath, 'wx');
      fileCreated = true;
      await fileHandle.writeFile(bytes);
      await fileHandle.close();
      fileHandle = null;

      const saved = this.db
        .update(projectSources)
        .set({ file_path: filePath })
        .where(eq(projectSources.id, source.id))
        .returning()
        .get();
      if (!saved) throw new Error('Kaynak dosyası kaydedilemedi');
      return this.toView(saved);
    } catch (error) {
      if (fileHandle) await fileHandle.close().catch(() => undefined);
      if (fileCreated)
        await rm(filePath, { force: true }).catch(() => undefined);
      this.deleteSourceAndChunks(source.id);
      throw error;
    }
  }

  private deleteSourceAndChunks(sourceId: number): void {
    this.db.transaction((tx) => {
      tx.delete(projectSourceChunks)
        .where(eq(projectSourceChunks.source_id, sourceId))
        .run();
      tx.delete(projectSources).where(eq(projectSources.id, sourceId)).run();
    });
  }

  private deleteAllForProject(
    projectId: number,
    tx: ProjectSourceTransaction,
  ): void {
    const sourceRows = tx
      .select({ id: projectSources.id })
      .from(projectSources)
      .where(eq(projectSources.project_id, projectId))
      .all();
    const sourceIds = sourceRows.map(({ id }) => id);
    if (sourceIds.length > 0) {
      tx.delete(projectSourceChunks)
        .where(inArray(projectSourceChunks.source_id, sourceIds))
        .run();
    }
    tx.delete(projectSources)
      .where(eq(projectSources.project_id, projectId))
      .run();
  }

  private async removeFileBestEffort(
    filePath: string,
    projectId: number,
  ): Promise<void> {
    try {
      await rm(filePath, { force: true });
    } catch {
      console.error('[ProjectSourcesService] Kaynak dosyası silinemedi', {
        projectId,
      });
    }
  }

  private scheduleProjectDirectoryRemoval(projectId: number): void {
    const directory = join(projectSourcesRoot(), String(projectId));
    queueMicrotask(() => {
      try {
        const remainingSource = this.db
          .select({ id: projectSources.id })
          .from(projectSources)
          .where(eq(projectSources.project_id, projectId))
          .limit(1)
          .get();
        if (remainingSource) return;
        void rm(directory, { recursive: true, force: true }).catch(() => {
          console.error(
            '[ProjectSourcesService] Proje kaynak dizini silinemedi',
            { projectId },
          );
        });
      } catch {
        console.error(
          '[ProjectSourcesService] Proje kaynak dizini silinemedi',
          { projectId },
        );
      }
    });
  }

  private assertProjectExists(
    projectId: number,
    tx?: ProjectSourceTransaction,
  ): void {
    const executor = tx ?? this.db;
    const project = executor
      .select({ id: chatProjects.id })
      .from(chatProjects)
      .where(eq(chatProjects.id, projectId))
      .get();
    if (!project)
      throw new NotFoundException(`Sohbet projesi bulunamadı: ${projectId}`);
  }
}

function responseMime(response: UrlFetchResult): string {
  const raw = response.headers['content-type'];
  const header = Array.isArray(raw) ? (raw[0] ?? '') : (raw ?? '');
  return header.split(';', 1)[0].trim().toLowerCase();
}

function decodeUrlBody(
  bytes: Uint8Array,
  mime: string,
  rawContentType: string | string[] | undefined,
): string {
  const header = Array.isArray(rawContentType)
    ? (rawContentType[0] ?? '')
    : (rawContentType ?? '');
  const charset = /(?:^|;)\s*charset\s*=\s*["']?([^;"'\s]+)/iu.exec(header)?.[1];
  try {
    return new TextDecoder(charset || 'utf-8').decode(bytes);
  } catch {
    if (mime === 'application/json' || mime.startsWith('text/')) {
      return new TextDecoder('utf-8').decode(bytes);
    }
    return new TextDecoder('utf-8').decode(bytes);
  }
}

function urlTitleFallback(value: string): string {
  try {
    const url = new URL(value);
    return `${url.host}${url.pathname === '/' ? '' : url.pathname}` || value;
  } catch {
    return value;
  }
}

function truncateTitle(value: string): string {
  const normalized = value.trim();
  return Array.from(normalized).slice(0, MAX_URL_TITLE_CHARS).join('');
}

function httpStatusError(statusCode: number): string {
  if (statusCode === 404) return 'Sayfa bulunamadı (404)';
  if (statusCode === 401 || statusCode === 403) {
    return `Erişim engelli (${statusCode})`;
  }
  if (statusCode >= 400 && statusCode < 500) {
    return `Adres alınamadı (${statusCode})`;
  }
  return statusCode >= 500 ? `Sunucu yanıt vermedi (${statusCode})` : 'Adres alınamadı';
}

function shortUrlFetchError(error: unknown): string {
  if (error instanceof BlockedAddressError) return 'Bu adres engellendi';
  if (error instanceof InvalidUrlError) return 'Geçersiz adres';
  if (error instanceof UrlFetchError && error.reason === 'timeout') {
    return 'Zaman aşımı';
  }
  if (error instanceof UrlFetchError && error.reason === 'too_large') {
    return 'Sayfa çok büyük';
  }
  return 'Adres alınamadı';
}
