import { Controller, Get, ServiceUnavailableException } from '@nestjs/common';
import { ConsumerService } from './consumer.service';
import { VERSION } from './db';

@Controller()
export class HealthController {
  constructor(private readonly consumer: ConsumerService) {}

  // Ready only while the queue consumer is subscribed (RL-FR-11).
  @Get('healthz')
  healthz(): { ok: boolean; version: string } {
    if (!this.consumer.consuming) {
      throw new ServiceUnavailableException('not consuming');
    }
    return { ok: true, version: VERSION };
  }
}
