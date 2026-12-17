-- Known negative (RL-NFR-06): the contract also drops orders.qty, which revision v2 still uses.
ALTER TABLE orders DROP COLUMN status;
ALTER TABLE orders DROP COLUMN qty;
