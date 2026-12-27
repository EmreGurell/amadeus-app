import type { NestExpressApplication } from '@nestjs/platform-express';

// Express/Nest parse request bodies up to 100 KB by default. A chat session is
// saved as one PUT of the whole transcript (PUT /chat/sessions/:id/messages), so
// a long conversation crossed that line and every later save failed with
// "request entity too large": the live chat kept working but its tail was never
// stored. The control plane listens on loopback only, so the limit is generous
// rather than tight; attachments go to the gateway, not through this body.
export const JSON_BODY_LIMIT = '32mb';

export function configureApp(app: NestExpressApplication, bodyLimit: string = JSON_BODY_LIMIT): void {
  // Local-only control plane (loopback), so reflecting any origin is fine -
  // the desktop app (Tauri, or its Vite dev server) is the only
  // realistic caller. See SCOPE.md "Teknik Detaylar" for the trust model.
  app.enableCors({ origin: true });
  // Nest's built-in parsers are disabled in main.ts (bodyParser: false) so the
  // limit can be set; json and urlencoded are registered again here, as Nest does.
  app.useBodyParser('json', { limit: bodyLimit });
  app.useBodyParser('urlencoded', { limit: bodyLimit, extended: true });
}
