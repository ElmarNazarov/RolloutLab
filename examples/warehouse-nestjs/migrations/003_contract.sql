-- contract: irreversible. Only after every reader/writer of orders.status is drained.
ALTER TABLE orders DROP COLUMN status;
