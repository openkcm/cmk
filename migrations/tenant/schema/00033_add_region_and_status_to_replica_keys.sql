-- +goose Up
ALTER TABLE replica_keys ADD COLUMN IF NOT EXISTS region varchar(50) NOT NULL DEFAULT '';
ALTER TABLE replica_keys ADD COLUMN IF NOT EXISTS status varchar(50) NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE replica_keys DROP COLUMN IF EXISTS status;
ALTER TABLE replica_keys DROP COLUMN IF EXISTS region;
