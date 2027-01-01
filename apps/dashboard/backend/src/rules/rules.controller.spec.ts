import type { AuthenticatedRequest } from '../devices/auth-identity';
import { RulesController } from './rules.controller';

describe('PUT /rules/:id/enabled', () => {
  const patch = jest.fn(() => ({ id: 3 }));
  const controller = new RulesController({ patch } as never, {} as never);
  const request = {} as AuthenticatedRequest;
  beforeEach(() => patch.mockClear());

  it('passes on the switch and nothing else of the body', () => {
    const body = { enabled: false, prompt: 'başka bir iş' };
    controller.setEnabled('3', body, request);
    expect(patch).toHaveBeenCalledWith(
      3,
      { enabled: false },
      expect.any(Date),
      expect.anything(),
    );
  });

  it.each([null, {}, { enabled: 'true' }, { enabled: 1 }])(
    'refuses %j',
    (body) => {
      expect(() => controller.setEnabled('3', body, request)).toThrow();
      expect(patch).not.toHaveBeenCalled();
    },
  );
});
