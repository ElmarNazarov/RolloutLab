-- Old-revision schema (fictional warehouse sample). status was nullable historically.
CREATE TABLE orders (
    id         bigserial PRIMARY KEY,
    sku        text NOT NULL,
    qty        integer NOT NULL,
    status     text,
    created_at timestamptz NOT NULL DEFAULT now()
);
