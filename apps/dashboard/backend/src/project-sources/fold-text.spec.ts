import { foldForSearch } from './fold-text';

describe('foldForSearch', () => {
  it('folds Turkish letters to the search forms while preserving code-point length', () => {
    const input = 'İstanbul ı I i ç Ç ğ Ğ ö Ö ş Ş ü Ü';
    const folded = foldForSearch(input);

    expect(folded).toBe('istanbul i i i c c g g o o s s u u');
    expect(Array.from(folded)).toHaveLength(Array.from(input).length);
  });

  it('does not expand lower-case results that contain multiple code points', () => {
    expect(foldForSearch('İstanbul')).toBe('istanbul');
    expect(foldForSearch('ı')).toBe('i');
    expect(foldForSearch('İ')).toBe('i');
    expect(foldForSearch('😀İ')).toBe('😀i');
  });
});
