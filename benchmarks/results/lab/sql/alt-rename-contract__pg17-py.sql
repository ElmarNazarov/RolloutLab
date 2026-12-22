-- rolloutbench migration expand_orders (expand, migrations/001_expand.sql)
-- expand: additive only. The new column is nullable, so revision v1 (which does not know it)
-- keeps inserting successfully; those rows are completed by the re-runnable backfill.
ALTER TABLE orders ADD COLUMN shipping_status text;
ALTER TABLE orders ALTER COLUMN status SET DEFAULT 'new';
-- rolloutbench migration remove_old_status (contract, migrations/003_contract.sql)
-- RolloutBench lab case (benchmarks/lab): contract renames the old column
ALTER TABLE orders RENAME COLUMN status TO legacy_status;
