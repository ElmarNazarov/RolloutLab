-- Approved reverse migration: restores the column shape only; dropped data is NOT restored.
ALTER TABLE orders ADD COLUMN status text DEFAULT 'new';
