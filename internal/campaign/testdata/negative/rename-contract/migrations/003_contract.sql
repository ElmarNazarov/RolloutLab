-- Known negative (RL-NFR-06): the contract renames the column instead of dropping it. Revision v1
-- still reads and writes orders.status, so any v1 replica alive after this step breaks.
ALTER TABLE orders RENAME COLUMN status TO legacy_status;
