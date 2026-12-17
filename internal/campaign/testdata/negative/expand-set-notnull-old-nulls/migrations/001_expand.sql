-- Known negative (RL-NFR-06): NOT NULL on a column that historically holds NULL rows
-- (db/baseline.sql: status was nullable). Revision v2 never writes status.
ALTER TABLE orders ADD COLUMN shipping_status text;
ALTER TABLE orders ALTER COLUMN status SET NOT NULL;
