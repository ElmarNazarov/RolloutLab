--liquibase formatted sql
--changeset warehouse:5 runInTransaction:false
CREATE INDEX CONCURRENTLY orders_status_idx ON orders (shipping_status);
