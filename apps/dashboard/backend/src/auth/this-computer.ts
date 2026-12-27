import {
  requestIdentity,
  type AuthenticatedRequest,
} from '../devices/auth-identity';
import { hasProxyHeaders, isLoopbackPeer } from './loopback-peer';

// The desktop app on this computer: a person's session over direct loopback.
// Paired devices and service tokens are not it.
export function fromThisComputer(req: AuthenticatedRequest): boolean {
  return (
    requestIdentity(req).kind === 'user' &&
    isLoopbackPeer(req.socket.remoteAddress) &&
    !hasProxyHeaders(req.headers)
  );
}
