--liquibase formatted sql

--changeset warehouse:1
--comment: additive only
ALTER TABLE ${schema}.orders ADD COLUMN shipping_status text;
--rollback ALTER TABLE ${schema}.orders DROP COLUMN shipping_status;
