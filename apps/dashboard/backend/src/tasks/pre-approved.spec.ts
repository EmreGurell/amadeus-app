import { preApprovalWarnings } from './pre-approved';

describe('preApprovalWarnings', () => {
  it('warns about a non-simple shell grant in both tool-name spellings', () => {
    expect(preApprovalWarnings(['Bash:a && b'])).toHaveLength(1);
    expect(preApprovalWarnings(['bash:a && b'])).toHaveLength(1);
  });

  it('stays quiet for simple commands and other tools', () => {
    expect(
      preApprovalWarnings(['Bash:go test', 'bash:go test', 'Write:docs/*']),
    ).toEqual([]);
  });
});
