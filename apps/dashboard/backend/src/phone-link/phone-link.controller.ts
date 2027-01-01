import {
  Body,
  Controller,
  Delete,
  ForbiddenException,
  Get,
  HttpCode,
  HttpStatus,
  Post,
  Put,
  Req,
} from '@nestjs/common';
import {
  requestIdentity,
  type AuthenticatedRequest,
} from '../devices/auth-identity';
import { PhoneLinkService, type TurnOnInput } from './phone-link.service';

// Opening this computer to a phone is its owner's decision: a paired device
// cannot switch the link, see its state or let another phone in.
function ownerOnly(req: AuthenticatedRequest) {
  const { kind } = requestIdentity(req);
  if (kind !== 'user' && kind !== 'local') {
    throw new ForbiddenException(
      'Bu işlem için Amadeus kullanıcı girişi gerekli',
    );
  }
}

@Controller('phone-link')
export class PhoneLinkController {
  constructor(private readonly link: PhoneLinkService) {}

  @Get()
  status(@Req() req: AuthenticatedRequest) {
    ownerOnly(req);
    return this.link.status();
  }

  @Put()
  turnOn(@Req() req: AuthenticatedRequest, @Body() body: TurnOnInput) {
    ownerOnly(req);
    return this.link.turnOn(body);
  }

  @Delete()
  turnOff(@Req() req: AuthenticatedRequest) {
    ownerOnly(req);
    return this.link.turnOff();
  }

  @Post('pairings')
  @HttpCode(HttpStatus.OK)
  createPairing(@Req() req: AuthenticatedRequest) {
    ownerOnly(req);
    return this.link.createPairing();
  }
}
