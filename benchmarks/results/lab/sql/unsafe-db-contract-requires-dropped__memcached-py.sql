-- rolloutbench migration expand_orders (expand, migrations/001_expand.sql)
-- expand: additive only. The new column is nullable, so revision v1 (which does not know it)
-- keeps inserting successfully; those rows are completed by the re-runnable backfill.
ALTER TABLE orders ADD COLUMN shipping_status text;
ALTER TABLE orders ALTER COLUMN status SET DEFAULT 'new';
-- rolloutbench migration remove_old_status (contract, migrations/003_contract.sql)
-- RolloutBench lab case (benchmarks/lab): contract drops a column the v2 DB contract requires
ALTER TABLE orders DROP COLUMN status;
ALTER TABLE orders DROP COLUMN created_at;
