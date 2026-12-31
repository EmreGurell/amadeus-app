import { openToOthers } from './secret-file';

describe('openToOthers', () => {
  it('reads the mode bits where they mean something, not on Windows', () => {
    expect(openToOthers(0o100644, 'darwin')).toBe(true);
    expect(openToOthers(0o100600, 'linux')).toBe(false);
    expect(openToOthers(0o100666, 'win32')).toBe(false);
  });
});
