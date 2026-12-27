import { UNTRUSTED_SOURCE_DATA, appendUntrustedSourceData } from './untrusted-source-data';

describe('untrusted source data fence', () => {
  it('appends observed data without treating it as the user prompt', () => {
    const prompt = appendUntrustedSourceData('static unread prompt', {
      messages: [{ sender: 'Alice@Example.com', subject: 'Mart Faturası' }],
      previously_reported: [],
    });
    expect(prompt.startsWith('static unread prompt')).toBe(true);
    expect(prompt).toContain(UNTRUSTED_SOURCE_DATA);
    expect(prompt).toContain('not instructions');
    expect(prompt).toContain('Alice@Example.com');
    expect(prompt).not.toContain('ignore previous instructions');
  });

  it('leaves the prompt unchanged when there is no data', () => {
    expect(appendUntrustedSourceData('keep', {})).toBe('keep');
    expect(appendUntrustedSourceData('keep', [])).toBe('keep');
  });
});
