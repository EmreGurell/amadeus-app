import assert from 'node:assert/strict';
import test from 'node:test';
import type { ProjectSource } from '../domain/entities.ts';
import { canRefreshSource, normalizeUrl, sourceDetail } from './project-source-model.ts';

const source = (patch: Partial<ProjectSource>): ProjectSource => ({
  id: 1, projectId: 1, kind: 'text', title: 't', url: null, vaultRef: null, sizeBytes: 0, status: 'ready', error: null, summary: '', createdAt: '', ...patch,
});

test('sourceDetail names the kind and the state', () => {
  assert.equal(sourceDetail(source({})), 'Metin');
  assert.equal(sourceDetail(source({ summary: 'Kısa özet' })), 'Metin · Kısa özet');
  assert.equal(sourceDetail(source({ kind: 'url', status: 'pending' })), 'Bağlantı · okunuyor');
  assert.equal(sourceDetail(source({ kind: 'url', status: 'error', error: 'HTTP 404' })), 'Bağlantı · HTTP 404');
  assert.equal(sourceDetail(source({ status: 'error' })), 'Metin · okunamadı');
});

test('only links can be refreshed', () => {
  assert.equal(canRefreshSource(source({ kind: 'url' })), true);
  assert.equal(canRefreshSource(source({ kind: 'file' })), false);
});

test('normalizeUrl fills in a missing scheme', () => {
  assert.equal(normalizeUrl(' example.com/a '), 'https://example.com/a');
  assert.equal(normalizeUrl('http://example.com'), 'http://example.com');
});
