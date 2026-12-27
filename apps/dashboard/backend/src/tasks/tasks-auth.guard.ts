import {
  CanActivate,
  ExecutionContext,
  Injectable,
  Logger,
  UnauthorizedException,
} from '@nestjs/common';
import { Reflector } from '@nestjs/core';
import { timingSafeEqual } from 'node:crypto';
import {
  PUBLIC_ROUTE,
  REVIEWER_ROUTE,
  type AuthenticatedRequest,
} from '../devices/auth-identity';
import { DevicesService } from '../devices/devices.service';
import { AuthService } from '../auth/auth.service';

// Authentication is mandatory, including on loopback. An explicitly set
// AMADEUS_TASKS_TOKEN remains a deprecated service credential. Registered
// globally through AppModule's APP_GUARD; only PublicRoute opts out.
@Injectable()
export class TasksAuthGuard implements CanActivate {
  private readonly logger = new Logger(TasksAuthGuard.name);

  constructor(
    private readonly reflector: Reflector,
    private readonly devices: DevicesService,
    private readonly auth: AuthService,
  ) {}

  canActivate(context: ExecutionContext): boolean {
    const token = process.env.AMADEUS_TASKS_TOKEN;
    const req = context.switchToHttp().getRequest<AuthenticatedRequest>();
    const isPublic = this.reflector.getAllAndOverride<boolean>(PUBLIC_ROUTE, [
      context.getHandler(),
      context.getClass(),
    ]);
    if (isPublic) return true;

    const isReviewerRoute = this.reflector.getAllAndOverride<boolean>(
      REVIEWER_ROUTE,
      [context.getHandler(), context.getClass()],
    );

    const header = req.headers['authorization'];
    const prefix = 'Bearer ';
    if (typeof header !== 'string' || !header.startsWith(prefix)) {
      throw new UnauthorizedException('missing or invalid bearer token');
    }

    const bearer = header.slice(prefix.length);
    if (isReviewerRoute) {
      const reviewerToken = process.env.AMADEUS_REVIEWER_TOKEN;
      if (
        reviewerToken &&
        reviewerToken !== token &&
        this.matches(bearer, reviewerToken)
      ) {
        req.amadeusIdentity = {
          kind: 'reviewer',
          id: 'reviewer',
          name: 'reviewer',
        };
        return true;
      }

      // Only explicitly human device platforms may review; "other" includes
      // the desktop gateway's provisioned service credential.
      const deviceIdentity =
        this.devices.authenticateReviewerDeviceToken(bearer);
      if (deviceIdentity) {
        req.amadeusIdentity = deviceIdentity;
        return true;
      }
      const ownerIdentity = this.auth.authenticateOwnerSessionToken(bearer);
      if (ownerIdentity) {
        req.amadeusIdentity = ownerIdentity;
        return true;
      }
      throw new UnauthorizedException(
        'missing or invalid reviewer bearer token',
      );
    }

    const legacyEnabled =
      process.env.AMADEUS_LEGACY_TOKEN?.toLowerCase() !== 'off';
    if (token && legacyEnabled && this.matches(bearer, token)) {
      req.amadeusIdentity = { kind: 'legacy', id: 'legacy', name: 'legacy' };
      this.logger.warn(
        'Legacy AMADEUS_TASKS_TOKEN kullanıldı; istemciyi cihaz tokenına taşıyın.',
      );
      return true;
    }

    const identity = this.devices.authenticateDeviceToken(bearer);
    if (identity) {
      req.amadeusIdentity = identity;
      return true;
    }
    // Amadeus#27 6a-3: a person's own session (POST /auth/login). Used by
    // clients to reach the device enrollment flow; day-to-day traffic is
    // device-token traffic.
    const userIdentity = this.auth.authenticateSessionToken(bearer);
    if (userIdentity) {
      req.amadeusIdentity = userIdentity;
      return true;
    }
    throw new UnauthorizedException('missing or invalid bearer token');
  }

  private matches(givenToken: string, expectedToken: string): boolean {
    const given = Buffer.from(givenToken);
    const expected = Buffer.from(expectedToken);
    return given.length === expected.length && timingSafeEqual(given, expected);
  }
}
