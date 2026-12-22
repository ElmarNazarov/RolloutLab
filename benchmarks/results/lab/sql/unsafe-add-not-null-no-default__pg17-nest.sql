-- rolloutbench migration expand_orders (expand, migrations/001_expand.sql)
-- RolloutBench lab case (benchmarks/lab): NOT NULL column without default
ALTER TABLE orders ADD COLUMN shipping_status text NOT NULL;
ALTER TABLE orders ALTER COLUMN status SET DEFAULT 'new';
-- rolloutbench migration remove_old_status (contract, migrations/003_contract.sql)
-- contract: irreversible. Only after every reader/writer of orders.status is drained.
ALTER TABLE orders DROP COLUMN status;
