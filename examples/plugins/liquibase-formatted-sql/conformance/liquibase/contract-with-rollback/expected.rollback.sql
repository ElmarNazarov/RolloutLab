ALTER TABLE orders ALTER COLUMN shipping_status DROP NOT NULL;
ALTER TABLE orders ADD COLUMN status text;
