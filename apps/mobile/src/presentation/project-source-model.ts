import type { ProjectSource } from '../domain/entities.ts';

const KIND_LABEL: Record<ProjectSource['kind'], string> = { file: 'Dosya', text: 'Metin', url: 'Bağlantı', vault: 'Vault' };

export function sourceKindLabel(kind: ProjectSource['kind']): string {
  return KIND_LABEL[kind];
}

// The muted line under a source's title: what it is and how reading it went.
export function sourceDetail(source: ProjectSource): string {
  const kind = sourceKindLabel(source.kind);
  if (source.status === 'pending') return `${kind} · okunuyor`;
  if (source.status === 'error') return `${kind} · ${source.error || 'okunamadı'}`;
  return source.summary ? `${kind} · ${source.summary}` : kind;
}

// Only a link can be read again; the others have nothing to re-fetch.
export function canRefreshSource(source: ProjectSource): boolean {
  return source.kind === 'url';
}

// A link is added as typed; a missing scheme is filled in so "example.com/a" is not rejected.
export function normalizeUrl(input: string): string {
  const text = input.trim();
  return /^[a-z][a-z0-9+.-]*:\/\//i.test(text) ? text : `https://${text}`;
}
