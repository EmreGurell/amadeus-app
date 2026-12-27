import type {
  AuthenticatedRequest,
  RequestIdentity,
} from '../devices/auth-identity';
import { fromThisComputer } from './this-computer';

const request = (
  identity: RequestIdentity | undefined,
  address: string,
  headers: Record<string, string> = {},
) =>
  ({
    amadeusIdentity: identity,
    socket: { remoteAddress: address },
    headers,
  }) as unknown as AuthenticatedRequest;

describe('fromThisComputer', () => {
  const user: RequestIdentity = { kind: 'user', id: 'u', name: 'u' };
  it('is a person over direct loopback only', () => {
    expect(fromThisComputer(request(user, '127.0.0.1'))).toBe(true);
    expect(fromThisComputer(request(user, '::1'))).toBe(true);
    expect(fromThisComputer(request(user, '192.168.1.5'))).toBe(false);
    expect(
      fromThisComputer(
        request(user, '127.0.0.1', { 'x-forwarded-for': '1.2.3.4' }),
      ),
    ).toBe(false);
    expect(
      fromThisComputer(
        request({ kind: 'device', id: 'd', name: 'd' }, '127.0.0.1'),
      ),
    ).toBe(false);
    expect(fromThisComputer(request(undefined, '127.0.0.1'))).toBe(false);
  });
});
