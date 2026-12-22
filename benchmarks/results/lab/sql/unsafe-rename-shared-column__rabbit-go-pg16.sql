-- rolloutbench migration expand_orders (expand, migrations/001_expand.sql)
-- RolloutBench lab case (benchmarks/lab): expand renames a shared column
ALTER TABLE orders ADD COLUMN shipping_status text;
ALTER TABLE orders ALTER COLUMN status SET DEFAULT 'new';
ALTER TABLE orders RENAME COLUMN sku TO item_sku;
-- rolloutbench migration remove_old_status (contract, migrations/003_contract.sql)
-- contract: irreversible. Only after every reader/writer of orders.status is drained.
ALTER TABLE orders DROP COLUMN status;
