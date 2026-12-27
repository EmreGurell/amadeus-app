import { SetMetadata } from '@nestjs/common';
import type { Request } from 'express';

export const PUBLIC_ROUTE = 'amadeus_public_route';
export const PublicRoute = () => SetMetadata(PUBLIC_ROUTE, true);
export const REVIEWER_ROUTE = 'amadeus_reviewer_route';
export const ReviewerOnly = () => SetMetadata(REVIEWER_ROUTE, true);

export type RequestIdentity =
  | { kind: 'device'; id: string; name: string }
  | { kind: 'user'; id: string; name: string }
  | { kind: 'reviewer'; id: 'reviewer'; name: 'reviewer' }
  | { kind: 'legacy'; id: 'legacy'; name: 'legacy' }
  | { kind: 'local'; id: 'local'; name: 'local' };

export interface AuthenticatedRequest extends Request {
  amadeusIdentity?: RequestIdentity;
}

export function requestIdentity(
  request: AuthenticatedRequest,
): RequestIdentity {
  return (
    request.amadeusIdentity ?? { kind: 'local', id: 'local', name: 'local' }
  );
}
