package tenantdatamigrations

// Migrate existing key_labels and tags data into resource_labels.
// Runs after schema migration 00033 creates the resource_labels table.

import (
	"context"
	"database/sql"
)

func upMigrateLabelsAndTags(ctx context.Context, tx *sql.Tx) error {
	var tableExists bool
	err := tx.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM information_schema.tables
			WHERE table_name = 'resource_labels'
		)
	`).Scan(&tableExists)
	if err != nil {
		return err
	}

	if !tableExists {
		return nil
	}

	if err := migrateKeyLabelsToResourceLabels(ctx, tx); err != nil {
		return err
	}

	var tagsExists bool
	err = tx.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM information_schema.tables
			WHERE table_name = 'tags'
		)
	`).Scan(&tagsExists)
	if err != nil {
		return err
	}

	if !tagsExists {
		return nil
	}

	return migrateTagsToResourceLabels(ctx, tx)
}

// downMigrateLabelsAndTags is intentionally a no-op; data is not rolled back.
func downMigrateLabelsAndTags(_ context.Context, _ *sql.Tx) error {
	return nil
}

// migrateKeyLabelsToResourceLabels copies key_labels rows to resource_labels.
// COALESCE maps nullable value → ""; DISTINCT ON keeps the latest row per (resource_id, key).
func migrateKeyLabelsToResourceLabels(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO resource_labels (id, resource_type, resource_id, key, value, created_at, updated_at)
		SELECT DISTINCT ON (resource_id, key)
		    id,
		    'KEY'              AS resource_type,
		    resource_id,
		    key,
		    COALESCE(value, '') AS value,
		    created_at,
		    updated_at
		FROM key_labels
		ORDER BY resource_id, key, updated_at DESC
		ON CONFLICT (resource_type, resource_id, key) WHERE key != 'system.tag' DO NOTHING
	`)
	return err
}

// migrateTagsToResourceLabels expands the tags.values JSONB array into individual resource_labels rows.
func migrateTagsToResourceLabels(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO resource_labels (id, resource_type, resource_id, key, value, created_at, updated_at)
		SELECT
		    gen_random_uuid()  AS id,
		    'KEY_CONFIG'       AS resource_type,
		    t.id               AS resource_id,
		    'system.tag'       AS key,
		    tag_value::text    AS value,
		    CURRENT_TIMESTAMP  AS created_at,
		    CURRENT_TIMESTAMP  AS updated_at
		FROM   tags t,
		       LATERAL jsonb_array_elements_text(t.values) AS tag_value
		WHERE  t.values IS NOT NULL
		  AND  jsonb_array_length(t.values) > 0
		ON CONFLICT (resource_type, resource_id, key, value) WHERE key = 'system.tag' DO NOTHING
	`)
	return err
}
