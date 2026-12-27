import { Logger } from '@nestjs/common';
import type { DrizzleDb } from '../db/client';
import type { ProjectSourceSearchResult } from './project-sources.service';
import { normalizeVector, vectorDot } from './embedding-vector';

export const HYBRID_CANDIDATES = 30;
export const VECTOR_SCAN_LIMIT = 50_000;
export const VECTOR_YIELD_THRESHOLD = 5_000;
const VECTOR_BATCH_SIZE = 250;
const MAX_SNIPPET_CHARS = 240;
const RRF_OFFSET = 60;
const logger = new Logger('ProjectSourceSearch');

export interface EmbeddingSearchOptions { vector?: number[]; model_key?: string }
export interface ProjectSourceSearchResponse {
  results: ProjectSourceSearchResult[];
  mode: 'hybrid' | 'keyword';
}
interface VectorRow { id: number; source_id: number; title: string; seq: number; text: string; vector: Buffer }

export function fuseRanks(keyword: ProjectSourceSearchResult[], vector: ProjectSourceSearchResult[], limit: number): ProjectSourceSearchResult[] {
  const fused = new Map<string, ProjectSourceSearchResult>();
  for (const ranking of [keyword, vector]) {
    ranking.forEach((hit, index) => {
      const key = `${hit.source_id}:${hit.seq}`;
      const previous = fused.get(key);
      const score = 1 / (RRF_OFFSET + index + 1);
      fused.set(key, { ...(previous ?? hit), score: (previous?.score ?? 0) + score });
    });
  }
  return [...fused.values()].sort((a, b) => b.score - a.score || a.source_id - b.source_id || a.seq - b.seq).slice(0, limit);
}

export async function searchVectors(db: DrizzleDb, projectId: number, options: EmbeddingSearchOptions): Promise<ProjectSourceSearchResult[] | null> {
  if (!options.vector || !options.model_key) return null;
  const sqlite = db.$client;
  const dim = (sqlite.prepare(`SELECT e.dim FROM project_sources s
    CROSS JOIN project_source_chunks c ON c.source_id = s.id
    CROSS JOIN project_source_chunk_embeddings e ON e.chunk_id = c.id
    WHERE s.project_id = ? AND s.status = 'ready' AND s.kind IN ('file', 'text', 'url') AND e.model_key = ? LIMIT 1`).get(projectId, options.model_key) as { dim: number } | undefined)?.dim;
  if (dim === undefined || options.vector.length !== dim) return null;
  const count = (sqlite.prepare(`SELECT COUNT(*) AS n FROM project_source_chunks c
    JOIN project_sources s ON s.id = c.source_id WHERE s.project_id = ?`).get(projectId) as { n: number }).n;
  if (count > VECTOR_SCAN_LIMIT) {
    logger.warn('Vektör tarama sınırı aşıldı; kelime araması kullanılıyor');
    return null;
  }
  return scanVectors(db, projectId, options.model_key, normalizeVector(options.vector), count);
}

async function scanVectors(db: DrizzleDb, projectId: number, modelKey: string, vector: number[], count: number): Promise<ProjectSourceSearchResult[] | null> {
  // Resolve eligible chunk IDs first so paging never walks another project's vectors.
  const page = db.$client.prepare(`SELECT e.chunk_id AS id, c.source_id, s.title, c.seq, c.text, e.vector
    FROM project_source_chunk_embeddings e JOIN project_source_chunks c ON c.id = e.chunk_id
    JOIN project_sources s ON s.id = c.source_id
    WHERE e.model_key = @modelKey AND e.chunk_id > @cursor AND e.chunk_id IN (
      SELECT pc.id FROM project_sources ps JOIN project_source_chunks pc ON pc.source_id = ps.id
      WHERE ps.project_id = @projectId AND ps.status = 'ready' AND ps.kind IN ('file', 'text', 'url') AND pc.id > @cursor
    ) ORDER BY e.chunk_id LIMIT @batchSize`);
  const best: ProjectSourceSearchResult[] = [];
  let cursor = 0;
  let scanned = 0;
  for (;;) {
    const rows = page.all({ modelKey, projectId, cursor, batchSize: VECTOR_BATCH_SIZE }) as VectorRow[];
    if (rows.length === 0) return best.length ? best : null;
    scanned += rows.length;
    if (scanned > VECTOR_SCAN_LIMIT) {
      logger.warn('Vektör tarama sınırı aşıldı; kelime araması kullanılıyor');
      return null;
    }
    for (const row of rows) retainVectorHit(best, row, vector);
    cursor = rows[rows.length - 1].id;
    if (count >= VECTOR_YIELD_THRESHOLD) await new Promise<void>((resolve) => setImmediate(resolve));
  }
}

function retainVectorHit(best: ProjectSourceSearchResult[], row: VectorRow, vector: number[]): void {
  const score = vectorDot(row.vector, vector);
  if (!Number.isFinite(score)) return;
  if (best.length === HYBRID_CANDIDATES && score < best[best.length - 1].score) return;
  best.push({ source_id: row.source_id, title: row.title, seq: row.seq, snippet: Array.from(row.text).slice(0, MAX_SNIPPET_CHARS).join(''), score });
  best.sort((a, b) => b.score - a.score || a.source_id - b.source_id || a.seq - b.seq);
  if (best.length > HYBRID_CANDIDATES) best.pop();
}
