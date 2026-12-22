-- Old-revision schema (fictional warehouse sample, MySQL 8). status was nullable historically.
CREATE TABLE orders (
    id         BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
    sku        VARCHAR(64) NOT NULL,
    qty        INT NOT NULL,
    status     VARCHAR(32),
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);
