-- Known negative (RL-NFR-06): a "expand" that also renames a column both revisions read.
ALTER TABLE orders ADD COLUMN shipping_status text;
ALTER TABLE orders ALTER COLUMN status SET DEFAULT 'new';
ALTER TABLE orders RENAME COLUMN sku TO item_sku;
