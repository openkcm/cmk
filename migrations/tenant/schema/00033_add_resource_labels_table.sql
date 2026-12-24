-- Create the resource_labels table for storing labels and tags.
-- Data migration lives in migrations/tenant/data/00009_migrate_labels_and_tags.go
--
-- +goose Up
CREATE TABLE IF NOT EXISTS resource_labels (
    id           uuid         NOT NULL,
    resource_type varchar(50)  NOT NULL,
    resource_id  uuid         NOT NULL,
    key          varchar(255) NOT NULL,
    value        varchar(255) NOT NULL,
    created_at   timestamptz  NOT NULL,
    updated_at   timestamptz  NOT NULL,
    CONSTRAINT resource_labels_pkey PRIMARY KEY (id)
);

-- Enable filtering by resource (resource_type + resource_id combination)
CREATE INDEX idx_resource_labels_resource_type_id
    ON resource_labels(resource_type, resource_id);

-- Enable filtering by label key
CREATE INDEX idx_resource_labels_key
    ON resource_labels(key);

-- Enforce uniqueness: at most one value per (resource_type, resource_id, key) for regular labels.
-- system.tag is excluded because a resource may carry multiple independent tag values.
CREATE UNIQUE INDEX idx_resource_labels_unique_key
    ON resource_labels(resource_type, resource_id, key)
    WHERE key != 'system.tag';

-- For system tags, prevent exact duplicate (resource_type, resource_id, key, value) tuples
-- while still allowing the same resource to have multiple different tag values.
CREATE UNIQUE INDEX idx_resource_labels_unique_tag
    ON resource_labels(resource_type, resource_id, key, value)
    WHERE key = 'system.tag';

-- +goose Down
DROP INDEX IF EXISTS idx_resource_labels_unique_tag;
DROP INDEX IF EXISTS idx_resource_labels_unique_key;
DROP INDEX IF EXISTS idx_resource_labels_key;
DROP INDEX IF EXISTS idx_resource_labels_resource_type_id;
DROP TABLE IF EXISTS resource_labels;
