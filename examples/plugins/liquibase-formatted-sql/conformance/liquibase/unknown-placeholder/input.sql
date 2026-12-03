--liquibase formatted sql
--changeset a:1
ALTER TABLE ${tenant}.orders ADD COLUMN x int;
