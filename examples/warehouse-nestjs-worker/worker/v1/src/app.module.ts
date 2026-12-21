import { Module } from '@nestjs/common';
import { ConsumerService } from './consumer.service';
import { HealthController } from './health.controller';

@Module({ controllers: [HealthController], providers: [ConsumerService] })
export class AppModule {}
