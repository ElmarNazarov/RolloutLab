// Warehouse orders API, revision v2 (fictional sample, Apache-2.0). Uses orders.shipping_status only.
// NestJS reference app for the RolloutLab support matrix (RL-FR-04, RL-FR-12): the same domain,
// routes and status codes as the FastAPI reference in examples/warehouse.
import 'reflect-metadata';
import { NestFactory } from '@nestjs/core';
import { AppModule } from './app.module';

async function bootstrap(): Promise<void> {
  const app = await NestFactory.create(AppModule, { logger: ['error', 'warn'] });
  app.enableShutdownHooks();
  await app.listen(8000, '0.0.0.0');
}

void bootstrap();
