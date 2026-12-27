const SEARCH_FOLD_MAP: Readonly<Record<string, string>> = {
  İ: 'i',
  ı: 'i',
  I: 'i',
  i: 'i',
  ç: 'c',
  Ç: 'c',
  ğ: 'g',
  Ğ: 'g',
  ö: 'o',
  Ö: 'o',
  ş: 's',
  Ş: 's',
  ü: 'u',
  Ü: 'u',
};

export function foldForSearch(value: string): string {
  return Array.from(value, (character) => {
    const mapped = SEARCH_FOLD_MAP[character];
    if (mapped !== undefined) return mapped;

    const lowered = character.toLowerCase();
    return Array.from(lowered).length === 1 ? lowered : character;
  }).join('');
}
