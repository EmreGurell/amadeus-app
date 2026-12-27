const SESSION_TARGET_STORAGE_PREFIX = "amadeus.v2.sessionTarget.";

export function sessionTargetStorageKey(sessionId: number): string {
  return `${SESSION_TARGET_STORAGE_PREFIX}${sessionId}`;
}

export function clearSessionStorageArtifacts(sessionId: number, storage?: Pick<Storage, "removeItem">): void {
  try {
    (storage ?? window.localStorage).removeItem(sessionTargetStorageKey(sessionId));
  } catch {
    // Storage can be unavailable in restricted webviews; deletion still proceeds.
  }
}
