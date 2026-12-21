import { Injectable, Logger, OnApplicationBootstrap, OnApplicationShutdown } from '@nestjs/common';
import * as amqp from 'amqplib';
import { VERSION, withClient } from './db';

const QUEUE = 'orders.created';

class Malformed extends Error {}

interface OrderCreated {
  id: number;
  sku: string;
  qty: number;
}

// parse validates an OrderCreated.v1 payload; anything else is malformed and never retried.
function parse(body: Buffer): OrderCreated {
  let ev: { id?: unknown; sku?: unknown; qty?: unknown };
  try {
    ev = JSON.parse(body.toString('utf8')) as typeof ev;
  } catch {
    throw new Malformed('not JSON');
  }
  if (ev === null || typeof ev !== 'object' || typeof ev.sku !== 'string' || ev.sku === '' || !Number.isSafeInteger(ev.id)) {
    throw new Malformed('id and sku are required');
  }
  const qty = ev.qty === undefined ? 1 : ev.qty;
  if (!Number.isSafeInteger(qty) || (qty as number) <= 0) {
    throw new Malformed('qty must be a positive integer');
  }
  return { id: ev.id as number, sku: ev.sku, qty: qty as number };
}

const sleep = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms));

// Consumes the queue with manual acknowledgements: duplicates are harmless (ON CONFLICT DO
// NOTHING), a failed write is requeued, never dropped, and a malformed event is rejected without
// requeue (RL-FR-16).
@Injectable()
export class ConsumerService implements OnApplicationBootstrap, OnApplicationShutdown {
  private readonly log = new Logger('consumer');
  private conn?: amqp.ChannelModel;
  private stopping = false;
  consuming = false;

  onApplicationBootstrap(): void {
    void this.run();
  }

  async onApplicationShutdown(): Promise<void> {
    this.stopping = true;
    this.consuming = false;
    await this.conn?.close().catch(() => undefined);
  }

  private async run(): Promise<void> {
    while (!this.stopping) {
      try {
        await this.consume();
      } catch (err) {
        this.consuming = false;
        this.log.warn(`consumer: ${String(err)} (reconnecting)`);
        await sleep(1000);
      }
    }
  }

  // consume resolves when the connection closes and rejects when it cannot be set up.
  private async consume(): Promise<void> {
    const conn = await amqp.connect(process.env.AMQP_URL ?? '');
    this.conn = conn;
    const closed = new Promise<void>((resolve) => {
      conn.on('close', () => resolve());
      conn.on('error', (err: Error) => this.log.warn(`connection: ${err.message}`));
    });
    const ch = await conn.createChannel();
    await ch.prefetch(8);
    // Same arguments as the lab's queue declaration (durable, not auto-deleted).
    await ch.assertQueue(QUEUE, { durable: true });
    await ch.consume(QUEUE, (msg) => void this.onMessage(ch, msg), { noAck: false, consumerTag: `warehouse-worker-${VERSION}` });
    this.consuming = true;
    await closed;
    this.consuming = false;
  }

  private async onMessage(ch: amqp.Channel, msg: amqp.ConsumeMessage | null): Promise<void> {
    if (msg === null) {
      // The broker cancelled the consumer: reconnect.
      this.consuming = false;
      await this.conn?.close().catch(() => undefined);
      return;
    }
    let ev: OrderCreated;
    try {
      ev = parse(msg.content);
    } catch (err) {
      this.log.warn(`drop malformed event ${String(msg.properties.messageId)}: ${String(err)}`);
      ch.nack(msg, false, false);
      return;
    }
    try {
      await withClient((c) =>
        c.query("INSERT INTO orders (id, sku, qty, shipping_status) VALUES ($1, $2, $3, 'new') ON CONFLICT (id) DO NOTHING", [ev.id, ev.sku, ev.qty]),
      );
      ch.ack(msg);
    } catch (err) {
      this.log.warn(`event ${String(msg.properties.messageId)}: ${String(err)} (requeued)`);
      await sleep(200);
      ch.nack(msg, false, true);
    }
  }
}
