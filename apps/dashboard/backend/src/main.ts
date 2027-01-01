// First import, on purpose: moves the credentials out of the startup
// environment before anything else loads (see secret-env.ts).
import './secret-env-boot';
import { Logger } from '@nestjs/common';
import { NestFactory } from '@nestjs/core';
import type { NestExpressApplication } from '@nestjs/platform-express';
import { AppModule } from './app.module';
import { configureApp } from './app.config';
import { resolveListenHost } from './listen-host';
import { AuthService } from './auth/auth.service';
import { DevicesService } from './devices/devices.service';
import { ChatService } from './chat/chat.service';
import { bootstrapOwnerFromEnv } from './auth/owner-bootstrap';
import {
  allowedHostnames,
  hostIsAllowed,
  hostValidationMiddleware,
  phoneHost,
} from './host-validation';
import { PhoneLinkService } from './phone-link/phone-link.service';
import { attachRelay } from './phone-link/relay';
import { auditContextMiddleware } from './auth/audit.service';
import { gatewayProxyMiddleware } from './gateway-proxy';

// 3100, not NestJS's usual 3000 default - another local service's health endpoint
// already defaults to localhost:3000 (the retired Electron frontend's
// config.ts pointed there), and both ran locally alongside it in dev.
const DEFAULT_PORT = 3100;

export async function bootstrap() {
  const port = process.env.PORT ?? DEFAULT_PORT;
  const app = await NestFactory.create<NestExpressApplication>(AppModule, {
    bodyParser: false,
  });
  let host: string;
  try {
    const auth = app.get(AuthService);
    bootstrapOwnerFromEnv(auth, process.env);
    host = resolveListenHost(process.env, !auth.setupRequired());
    // Register before CORS, body parsing, routes and authentication guards.
    app.use(
      hostValidationMiddleware(
        host,
        process.env.AMADEUS_PUBLIC_HOSTS,
        phoneHost(process.env.AMADEUS_PHONE_HOST),
      ),
    );
    // Where a request came from, for the sign-in audit log.
    app.use(auditContextMiddleware());
    // Still before body parsing: the gateway's bodies stream through.
    const devices = app.get(DevicesService);
    const chats = app.get(ChatService);
    const link = app.get(PhoneLinkService);
    app.use(
      gatewayProxyMiddleware(
        {
          authenticateSessionToken: (token) =>
            devices.authenticateDeviceToken(token) ??
            auth.authenticateSessionToken(token),
        },
        process.env,
        { chatSessionExists: (id) => chats.chatSessionExists(id) },
        () => link.enabled(),
      ),
    );
    // A server hands phones on to the owner's computer (src/phone-link).
    if (process.env.AMADEUS_GATEWAY_PROXY?.toLowerCase() === 'on') {
      const names = allowedHostnames(host, process.env.AMADEUS_PUBLIC_HOSTS);
      attachRelay(app.getHttpServer(), {
        hostAllowed: (name) => hostIsAllowed(name, names),
        authenticate: (token) => {
          const device = devices.authenticateDeviceToken(token);
          const platform = device && devices.platformOf(device.id);
          return platform ? { id: device.id, platform } : undefined;
        },
      });
    }
  } catch (error) {
    await app.close();
    throw error;
  }
  configureApp(app);
  // Longer than any reverse proxy keeps an idle connection (Traefik: 90 s). Node's
  // own 5 s closes one just as the proxy sends a message on it: a 502, and a POST
  // is not sent again.
  app.getHttpServer().keepAliveTimeout = 125_000;
  await app.listen(port, host);
  Logger.log(`Backend listening on ${host}:${port}`, 'Bootstrap');
}
if (require.main === module) void bootstrap();
