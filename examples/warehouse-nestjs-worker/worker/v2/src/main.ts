// Warehouse order import worker, revision v2 (fictional sample, Apache-2.0). Consumes
// OrderCreated.v1 events from the RabbitMQ queue orders.created and writes orders.shipping_status.
// NestJS worker reference for the RolloutLab support matrix (RL-FR-12, RL-FR-16): readiness is
// served on 8081 (/healthz, 200 only while subscribed), like the Go worker.
import 'reflect-metadata';
import { NestFactory } from '@nestjs/core';
import { AppModule } from './app.module';

async function bootstrap(): Promise<void> {
  const app = await NestFactory.create(AppModule, { logger: ['error', 'warn'] });
  app.enableShutdownHooks();
  await app.listen(8081, '0.0.0.0');
}

void bootstrap();
