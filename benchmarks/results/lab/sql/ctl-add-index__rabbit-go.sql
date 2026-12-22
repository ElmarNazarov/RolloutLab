-- rolloutbench migration orders_sku_index (expand, migrations/000_orders_sku_index.sql)
-- RolloutBench lab case (benchmarks/lab): additive index
CREATE INDEX orders_sku_idx ON orders (sku);
-- rolloutbench migration expand_orders (expand, migrations/001_expand.sql)
-- expand: additive only. The new column is nullable, so revision v1 (which does not know it)
-- keeps inserting successfully; those rows are completed by the re-runnable backfill.
ALTER TABLE orders ADD COLUMN shipping_status text;
ALTER TABLE orders ALTER COLUMN status SET DEFAULT 'new';
-- rolloutbench migration remove_old_status (contract, migrations/003_contract.sql)
-- contract: irreversible. Only after every reader/writer of orders.status is drained.
ALTER TABLE orders DROP COLUMN status;
