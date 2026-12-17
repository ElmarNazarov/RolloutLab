-- Known negative (RL-NFR-06): the contract drops created_at, which the approved v2 DB contract requires.
ALTER TABLE orders DROP COLUMN status;
ALTER TABLE orders DROP COLUMN created_at;
