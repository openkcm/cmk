-- +goose Up
ALTER TABLE replica_keys ADD COLUMN region varchar(50) NOT NULL;

-- +goose Down
ALTER TABLE replica_keys DROP COLUMN region;
