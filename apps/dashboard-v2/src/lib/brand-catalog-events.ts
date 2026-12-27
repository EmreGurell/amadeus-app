// A brand's model list went stale (its CLI was updated). The model picker owns the cache and listens here, so
// the settings page does not import the picker (which already imports the settings page).
const listeners = new Set<(brand: string) => void>();

export function onBrandCatalogStale(listener: (brand: string) => void): () => void {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

export function markBrandCatalogStale(brand: string): void {
  for (const listener of listeners) listener(brand);
}
