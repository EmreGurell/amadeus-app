// Versions of a release: vX.Y.Z is stable, vX.Y.Z-beta.N is beta. Nothing else is published.
export function parseTag(tag) {
  const match = /^v((0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-beta\.([1-9]\d*))?)$/.exec(tag);
  if (!match) throw new Error(`Geçersiz etiket: ${tag} (v1.2.3 ya da v1.2.3-beta.1)`);
  const [, version, major, minor, patch, beta] = match;
  return { version, beta: beta !== undefined, order: [+major, +minor, +patch, beta === undefined ? Infinity : +beta] };
}

/** Above zero when `a` is the newer version. */
export function compare(a, b) {
  const [left, right] = [parseTag(`v${a}`).order, parseTag(`v${b}`).order];
  for (const [index, value] of left.entries()) if (value !== right[index]) return value > right[index] ? 1 : -1;
  return 0;
}
