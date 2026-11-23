-- expand: additive only. New column has a default so old writers stay valid.
ALTER TABLE orders ADD COLUMN shipping_status text NOT NULL DEFAULT 'new';
ALTER TABLE orders ALTER COLUMN status SET DEFAULT 'new';
