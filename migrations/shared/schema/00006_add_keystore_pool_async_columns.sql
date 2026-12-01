-- Single-step ALTER (not additive-then-backfill): keystore_pool is empty across all
-- environments, as noted in 00002.
--
-- +goose Up
ALTER TABLE keystore_pool ADD COLUMN status VARCHAR(50) NOT NULL DEFAULT 'READY';
ALTER TABLE keystore_pool ADD COLUMN account_id VARCHAR(255);
ALTER TABLE keystore_pool ADD COLUMN "values" JSONB;
ALTER TABLE keystore_pool ADD CONSTRAINT chk_keystore_pool_status
    CHECK (status IN ('PENDING', 'READY', 'FAILED')) NOT VALID;
ALTER TABLE keystore_pool ALTER COLUMN config DROP NOT NULL;
ALTER TABLE keystore_pool DROP CONSTRAINT IF EXISTS uni_public_keystore_configurations_value;
CREATE UNIQUE INDEX uq_keystore_pool_config_ready
    ON keystore_pool (config) WHERE status = 'READY';

-- +goose Down
DROP INDEX IF EXISTS uq_keystore_pool_config_ready;
DELETE FROM keystore_pool WHERE status IN ('PENDING', 'FAILED');
ALTER TABLE keystore_pool ALTER COLUMN config SET NOT NULL;
ALTER TABLE keystore_pool ADD CONSTRAINT uni_public_keystore_configurations_value UNIQUE (config);
ALTER TABLE keystore_pool DROP CONSTRAINT IF EXISTS chk_keystore_pool_status;
ALTER TABLE keystore_pool DROP COLUMN "values";
ALTER TABLE keystore_pool DROP COLUMN account_id;
ALTER TABLE keystore_pool DROP COLUMN status;
