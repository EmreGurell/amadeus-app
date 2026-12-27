import {
  Body,
  Controller,
  Delete,
  ForbiddenException,
  Get,
  HttpCode,
  HttpStatus,
  Param,
  Patch,
  PayloadTooLargeException,
  Post,
  Put,
  Req,
} from '@nestjs/common';
import {
  PublicRoute,
  requestIdentity,
  type AuthenticatedRequest,
} from './auth-identity';
import {
  DevicesService,
  PUSH_BODY_MAX_BYTES,
  type EnrollDeviceInput,
  type PatchDeviceInput,
} from './devices.service';
import { phoneHost } from '../host-validation';

// PUSH-2: only a paired device speaks for its own push token. An owner
// session or a legacy credential has no "self" row, and naming a device id
// in the path is not offered at all - a device can never touch another's.
function selfDeviceId(req: AuthenticatedRequest): string {
  const identity = requestIdentity(req);
  if (identity.kind !== 'device') {
    throw new ForbiddenException(
      'Bu uç yalnız eşleşmiş cihaz kimliğiyle çağrılır',
    );
  }
  return identity.id;
}

@Controller('devices')
export class DevicesController {
  constructor(private readonly devices: DevicesService) {}

  // list/rename/revoke are deliberately open to a device identity (Amadeus
  // is single-user: every paired device already belongs to the one Amadeus
  // account, there is no second tenant to protect one device's view from).
  // This is also the whole point of the device-list screen (Amadeus#27 6b,
  // DeviceSettings.tsx): in centre mode the desktop itself authenticates as
  // its OWN paired device (main.js's enterCentreMode sets AMADEUS_TASKS_TOKEN
  // to the device's own token before registerTasksIpc reads it) - it has to
  // be able to list and revoke OTHER devices (e.g. a lost phone) from here,
  // which a "no device identity" rule would block for the one client that
  // needs this most. A first pass restricted these to non-device identities,
  // mirroring createEnrollment below, but that broke exactly this screen in
  // centre mode and was reverted - createEnrollment's restriction is narrower
  // in spirit than it looks (permanent, silent escalation via a NEW identity)
  // and does not generalize to managing already-paired devices.
  // Declared before the ':id' routes for readability; the paths differ in
  // depth, so neither shadows the other.
  @Put('self/push-token')
  @HttpCode(HttpStatus.OK)
  setPushToken(@Req() req: AuthenticatedRequest, @Body() body: unknown) {
    const id = selfDeviceId(req);
    // The global JSON parser allows large bodies (chat transcripts); this
    // endpoint's real body is under 300 bytes.
    const declared = Number(req.headers['content-length'] ?? 0);
    if (
      declared > PUSH_BODY_MAX_BYTES ||
      Buffer.byteLength(JSON.stringify(body ?? null)) > PUSH_BODY_MAX_BYTES
    ) {
      throw new PayloadTooLargeException('Gövde çok büyük');
    }
    return this.devices.setOwnPushToken(id, body);
  }

  @Delete('self/push-token')
  @HttpCode(HttpStatus.OK)
  clearPushToken(@Req() req: AuthenticatedRequest) {
    return this.devices.clearOwnPushToken(selfDeviceId(req));
  }

  // Where a phone reaches this computer, for the pairing screen; null when it
  // has no way in.
  @Get('phone-address')
  phoneAddress() {
    const host = phoneHost(process.env.AMADEUS_PHONE_HOST);
    return { url: host && `https://${host}` };
  }

  @Get()
  list() {
    return this.devices.list();
  }

  @Patch(':id')
  rename(@Param('id') id: string, @Body() body: PatchDeviceInput) {
    return this.devices.rename(id, body);
  }

  @Delete(':id')
  revoke(@Param('id') id: string) {
    return this.devices.revoke(id);
  }

  // Amadeus#27 6a-3: minting a code that lets a NEW device in is a
  // person's decision - a paired device must not be able to enrol others
  // (a stolen phone token would otherwise mint itself a second, quieter
  // identity). User sessions and explicit legacy service credentials
  // can create enrollment codes.
  @Post('enrollments')
  createEnrollment(@Req() req: AuthenticatedRequest) {
    const identity = requestIdentity(req);
    if (identity.kind === 'device') {
      throw new ForbiddenException(
        'Eşleştirme kodu için Amadeus kullanıcı girişi gerekli',
      );
    }
    return this.devices.createEnrollment();
  }

  @PublicRoute()
  @Post('enroll')
  @HttpCode(HttpStatus.OK)
  enroll(@Body() body: EnrollDeviceInput) {
    return this.devices.enroll(body);
  }
}
