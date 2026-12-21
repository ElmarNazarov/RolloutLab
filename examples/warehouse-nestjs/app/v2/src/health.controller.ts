import { Controller, Get, ServiceUnavailableException } from '@nestjs/common';
import { VERSION, withClient } from './db';

@Controller()
export class HealthController {
  @Get('healthz')
  async healthz(): Promise<{ ok: boolean; version: string }> {
    try {
      await withClient((c) => c.query("SELECT 1"));
    } catch {
      throw new ServiceUnavailableException('database unavailable');
    }
    return { ok: true, version: VERSION };
  }
}
