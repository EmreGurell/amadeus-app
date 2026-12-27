export function selectIfChanged<Key>(current: Key, next: Key, select: () => void): void {
  if (!Object.is(current, next)) select();
}
