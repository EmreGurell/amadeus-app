import { BadRequestException, ConflictException, Inject, Injectable } from '@nestjs/common';
import { DB } from '../db/database.module';
import type { DrizzleDb } from '../db/client';
import { assertModelKey, encodeVector, normalizeVector } from './embedding-vector';

export const MAX_EMBEDDING_BATCH = 64;
const MILLISECONDS_PER_SECOND = 1_000;

interface EmbeddingItem { chunk_id: number; vector: number[] }
export interface PendingEmbedding { chunk_id: number; text: string }

const READY_CHUNKS = `FROM project_source_chunks c
  JOIN project_sources s ON s.id = c.source_id
  WHERE s.status = 'ready' AND s.kind IN ('file', 'text', 'url')`;

@Injectable()
export class ProjectSourceEmbeddingsService {
  constructor(@Inject(DB) private readonly db: DrizzleDb) {}

  pending(modelKey: string, limit = MAX_EMBEDDING_BATCH): PendingEmbedding[] {
    assertModelKey(modelKey);
    if (!Number.isSafeInteger(limit) || limit < 1) throw new BadRequestException('limit pozitif tam sayı olmalı');
    return this.db.$client.prepare(`SELECT c.id AS chunk_id, c.text ${READY_CHUNKS}
      AND NOT EXISTS (SELECT 1 FROM project_source_chunk_embeddings e WHERE e.chunk_id = c.id AND e.model_key = ?)
      ORDER BY c.id LIMIT ?`).all(modelKey, Math.min(limit, MAX_EMBEDDING_BATCH)) as PendingEmbedding[];
  }

  put(modelKey: string, items: unknown): void {
    assertModelKey(modelKey);
    if (!Array.isArray(items) || items.length > MAX_EMBEDDING_BATCH) {
      throw new BadRequestException('items en çok 64 vektör içeren dizi olmalı');
    }
    const validated: EmbeddingItem[] = items.map((item: unknown) => {
      const candidate = item as Partial<EmbeddingItem> | null;
      if (!candidate || !Number.isSafeInteger(candidate.chunk_id) || (candidate.chunk_id as number) < 1) {
        throw new BadRequestException('chunk_id pozitif tam sayı olmalı');
      }
      return { chunk_id: candidate.chunk_id as number, vector: normalizeVector(candidate.vector) };
    });
    this.db.transaction(() => this.writeBatch(modelKey, validated));
  }

  stats(modelKey: string): { indexed: number; total: number } {
    assertModelKey(modelKey);
    return this.db.$client.prepare(`SELECT COUNT(*) AS total,
      COUNT(e.chunk_id) AS indexed FROM project_source_chunks c
      JOIN project_sources s ON s.id = c.source_id
      LEFT JOIN project_source_chunk_embeddings e ON e.chunk_id = c.id AND e.model_key = ?
      WHERE s.status = 'ready' AND s.kind IN ('file', 'text', 'url')`).get(modelKey) as { indexed: number; total: number };
  }

  delete(exceptModelKey = ''): void {
    if (exceptModelKey) this.db.$client.prepare('DELETE FROM project_source_chunk_embeddings WHERE model_key <> ?').run(exceptModelKey);
    else this.db.$client.prepare('DELETE FROM project_source_chunk_embeddings').run();
  }

  private writeBatch(modelKey: string, items: EmbeddingItem[]): void {
    const sqlite = this.db.$client;
    let dim = (sqlite.prepare('SELECT dim FROM project_source_chunk_embeddings WHERE model_key = ? LIMIT 1').get(modelKey) as { dim: number } | undefined)?.dim;
    const exists = sqlite.prepare(`SELECT c.id ${READY_CHUNKS} AND c.id = ?`);
    const insert = sqlite.prepare(`INSERT OR REPLACE INTO project_source_chunk_embeddings
      (chunk_id, model_key, dim, vector, created_at) VALUES (?, ?, ?, ?, ?)`);
    for (const item of items) {
      if (!exists.get(item.chunk_id)) continue;
      dim ??= item.vector.length;
      if (dim !== item.vector.length) throw new ConflictException('Bu model_key için vektör boyutu uyuşmuyor');
      insert.run(item.chunk_id, modelKey, dim, encodeVector(item.vector), Math.floor(Date.now() / MILLISECONDS_PER_SECOND));
    }
  }
}
