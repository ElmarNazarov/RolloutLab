-- Known negative (RL-NFR-06): the new column is NOT NULL without a default, so revision v1 inserts
-- (which do not know shipping_status) fail as soon as the expand ran.
ALTER TABLE orders ADD COLUMN shipping_status text NOT NULL;
ALTER TABLE orders ALTER COLUMN status SET DEFAULT 'new';
