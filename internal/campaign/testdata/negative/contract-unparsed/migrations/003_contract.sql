-- Known negative (RL-NFR-06): an opaque contract (dynamic DDL in a DO block). Its effect cannot be
-- derived, so it must stay UNKNOWN and never pass.
DO $$ BEGIN EXECUTE 'ALTER TABLE orders DROP COLUMN ' || 'status'; END $$;
