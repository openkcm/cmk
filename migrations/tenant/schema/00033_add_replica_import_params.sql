-- +goose Up
ALTER TABLE import_params ADD COLUMN id uuid;
UPDATE import_params SET id = gen_random_uuid() WHERE id IS NULL;
ALTER TABLE import_params ALTER COLUMN id SET NOT NULL;

ALTER TABLE import_params ADD COLUMN replica_key_id uuid REFERENCES replica_keys(id);

ALTER TABLE import_params DROP CONSTRAINT import_params_pkey;
ALTER TABLE import_params ADD CONSTRAINT import_params_pkey PRIMARY KEY (id);

CREATE UNIQUE INDEX uq_import_params_primary
    ON import_params (key_id) WHERE replica_key_id IS NULL;

CREATE UNIQUE INDEX uq_import_params_replica
    ON import_params (replica_key_id) WHERE replica_key_id IS NOT NULL;

-- +goose Down
ALTER TABLE import_params ADD CONSTRAINT chk_import_params_no_replicas CHECK (replica_key_id IS NULL);
DROP INDEX uq_import_params_replica;
DROP INDEX uq_import_params_primary;
ALTER TABLE import_params DROP CONSTRAINT import_params_pkey;
ALTER TABLE import_params ADD CONSTRAINT import_params_pkey PRIMARY KEY (key_id);
ALTER TABLE import_params DROP COLUMN replica_key_id;
ALTER TABLE import_params DROP COLUMN id;
