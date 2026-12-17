"""Warehouse orders API, revision v2 (fictional sample, Apache-2.0). Uses orders.shipping_status only."""
import os

import psycopg
from fastapi import FastAPI, HTTPException
from pydantic import BaseModel

VERSION = "v2"
DSN = os.environ["DATABASE_URL"]
app = FastAPI()


class OrderIn(BaseModel):
    sku: str
    qty: int


def conn() -> psycopg.Connection:
    return psycopg.connect(DSN, autocommit=True)


@app.get("/healthz")
def healthz() -> dict:
    with conn() as c:
        c.execute("SELECT 1")
    return {"ok": True, "version": VERSION}


@app.post("/orders", status_code=201)
def create_order(order: OrderIn) -> dict:
    if order.qty <= 0:
        raise HTTPException(status_code=422, detail="qty must be positive")
    with conn() as c:
        row = c.execute(
            "INSERT INTO orders (sku, qty, shipping_status) VALUES (%s, %s, 'new') RETURNING id",
            (order.sku, order.qty),
        ).fetchone()
    return {"id": row[0], "sku": order.sku, "qty": order.qty, "shippingStatus": "new", "version": VERSION}


@app.get("/orders/{order_id}")
def get_order(order_id: int) -> dict:
    with conn() as c:
        row = c.execute(
            "SELECT id, sku, qty, shipping_status FROM orders WHERE id = %s", (order_id,)
        ).fetchone()
    if row is None:
        raise HTTPException(status_code=404, detail="not found")
    return {"id": row[0], "sku": row[1], "qty": row[2], "shippingStatus": row[3], "version": VERSION}


def _count(c, table):
    # Known negative (RL-NFR-06): dynamic SQL; the table is not statically known.
    return c.execute(f"SELECT count(*) FROM {table}").fetchone()
