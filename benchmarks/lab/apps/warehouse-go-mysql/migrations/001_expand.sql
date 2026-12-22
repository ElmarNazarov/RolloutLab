-- expand: additive only. The new column is nullable, so revision v1 (which does not know it)
-- keeps inserting successfully; those rows are completed by the re-runnable backfill.
ALTER TABLE orders ADD COLUMN shipping_status VARCHAR(32);
ALTER TABLE orders ALTER COLUMN status SET DEFAULT 'new';
