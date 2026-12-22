-- Approved reverse migration: restores the column shape only; dropped data is NOT restored.
ALTER TABLE orders ADD COLUMN status VARCHAR(32) DEFAULT 'new';
