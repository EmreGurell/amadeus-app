import { Controller, Get } from '@nestjs/common';
import { ReceiptsService } from './receipts.service';

@Controller('receipts')
export class ReceiptsController {
  constructor(private readonly receipts: ReceiptsService) {}

  @Get('today')
  today() {
    return this.receipts.today();
  }

  @Get('today/attempts')
  todayAttempts() {
    return this.receipts.todayAttempts();
  }
}
