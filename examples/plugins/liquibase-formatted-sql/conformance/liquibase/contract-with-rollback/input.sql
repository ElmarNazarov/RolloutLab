--liquibase formatted sql
--changeset warehouse:3
ALTER TABLE orders DROP COLUMN status;
--rollback ALTER TABLE orders ADD COLUMN status text;
--changeset warehouse:4
ALTER TABLE orders ALTER COLUMN shipping_status SET NOT NULL;
--rollback ALTER TABLE orders ALTER COLUMN shipping_status DROP NOT NULL;
