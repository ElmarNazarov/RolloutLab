-- rolloutbench migration expand_orders (expand, migrations/001_expand.sql)
-- expand: additive only. The new column is nullable, so revision v1 (which does not know it)
-- keeps inserting successfully; those rows are completed by the re-runnable backfill.
ALTER TABLE orders ADD COLUMN shipping_status text;
ALTER TABLE orders ALTER COLUMN status SET DEFAULT 'new';
-- rolloutbench migration shipping_status_not_null (contract, migrations/002_shipping_status_not_null.sql)
-- RolloutBench lab case (benchmarks/lab): NOT NULL once every row and writer has shipping_status
ALTER TABLE orders ALTER COLUMN shipping_status SET NOT NULL;
-- rolloutbench migration remove_old_status (contract, migrations/003_contract.sql)
-- contract: irreversible. Only after every reader/writer of orders.status is drained.
ALTER TABLE orders DROP COLUMN status;
