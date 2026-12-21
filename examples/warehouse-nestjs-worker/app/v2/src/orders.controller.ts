import { Body, Controller, Get, HttpCode, NotFoundException, Param, Post, UnprocessableEntityException } from '@nestjs/common';
import { VERSION, withClient } from './db';

interface Order {
  id: number;
  sku: string;
  qty: number;
  shippingStatus: string | null;
  version: string;
}

@Controller('orders')
export class OrdersController {
  @Post()
  @HttpCode(201)
  async create(@Body() body: unknown): Promise<Order> {
    const b = (body ?? {}) as { sku?: unknown; qty?: unknown };
    if (typeof b.sku !== 'string' || typeof b.qty !== 'number' || !Number.isInteger(b.qty)) {
      throw new UnprocessableEntityException('sku and qty are required');
    }
    if (b.qty <= 0) {
      throw new UnprocessableEntityException('qty must be positive');
    }
    const sku = b.sku;
    const qty = b.qty;
    const res = await withClient((c) =>
      c.query<{ id: string }>("INSERT INTO orders (sku, qty, shipping_status) VALUES ($1, $2, 'new') RETURNING id", [sku, qty]),
    );
    return { id: Number(res.rows[0].id), sku, qty, shippingStatus: 'new', version: VERSION };
  }

  @Get(':id')
  async get(@Param('id') id: string): Promise<Order> {
    if (!/^[0-9]{1,18}$/.test(id)) {
      throw new UnprocessableEntityException('id must be an integer');
    }
    const res = await withClient((c) =>
      c.query<{ id: string; sku: string; qty: number; shipping_status: string | null }>(
        "SELECT id, sku, qty, shipping_status FROM orders WHERE id = $1",
        [id],
      ),
    );
    if (res.rows.length === 0) {
      throw new NotFoundException('not found');
    }
    const r = res.rows[0];
    return { id: Number(r.id), sku: r.sku, qty: r.qty, shippingStatus: r.shipping_status, version: VERSION };
  }
}
