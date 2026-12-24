package dbmigration_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/openkcm/common-sdk/pkg/commoncfg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	cmkapi "github.com/openkcm/cmk/internal/api/cmk/generated"
	"github.com/openkcm/cmk/internal/config"
	"github.com/openkcm/cmk/internal/db"
	"github.com/openkcm/cmk/internal/model"
	"github.com/openkcm/cmk/internal/multitenancy"
	"github.com/openkcm/cmk/internal/repo/sql"
	"github.com/openkcm/cmk/internal/testutils"
)

type GooseVersion struct {
	Version int64 `gorm:"column:version_id"`
}

type ColumnInfo struct {
	TableName              string `gorm:"column:table_name"`
	ColumnName             string `gorm:"column:column_name"`
	DataType               string `gorm:"column:data_type"`
	IsNullable             string `gorm:"column:is_nullable"`
	CharacterMaximumLength *int64 `gorm:"column:character_maximum_length"`
}

type SchemaMigrationSetup struct {
	Target  db.MigrationTarget
	Version *int64
}

type DataMigrationSetup struct {
	Target        db.MigrationTarget
	Version       int64
	SchemaVersion *int64
}

var ErrMigrationFail = errors.New("migration didnt work as expected")

func setupSchemaMigration(
	t *testing.T,
	migration SchemaMigrationSetup,
) (*multitenancy.DB, db.Migrator, string) {
	t.Helper()

	var dbCon *multitenancy.DB
	var dbCfg config.Database
	var tenants []string

	if migration.Target == db.SharedTarget {
		dbCon, _, dbCfg = testutils.NewTestDB(t, testutils.TestDBConfig{
			CreateDatabase: true,
			SharedVersion:  migration.Version,
		}, testutils.WithGenerateTenants(0))
		tenants = []string{db.SharedSchema}
	} else {
		dbCon, tenants, dbCfg = testutils.NewTestDB(t, testutils.TestDBConfig{
			CreateDatabase: true,
			TenantVersion:  migration.Version,
		})
	}

	r := sql.NewRepository(dbCon)
	m, err := db.NewMigrator(r, &config.Config{Database: dbCfg})
	assert.NoError(t, err)

	return dbCon, m, tenants[0]
}

func setupDataMigration(
	t *testing.T,
	migration DataMigrationSetup,
) (*multitenancy.DB, db.Migrator, string) {
	t.Helper()
	dbCon, m, tenant := setupSchemaMigration(t, SchemaMigrationSetup{
		Target:  migration.Target,
		Version: migration.SchemaVersion,
	})

	if migration.Version != 0 {
		_, err := m.MigrateTo(t.Context(), db.Migration{
			Type:   db.DataMigration,
			Target: migration.Target,
		}, migration.Version)
		assert.NoError(t, err)
	}

	return dbCon, m, tenant
}

func assertVersion(
	t *testing.T,
	dbCon *multitenancy.DB,
	version int64,
	versionTable string,
	tenant string,
) {
	t.Helper()

	var res GooseVersion
	query := fmt.Sprintf("SELECT version_id FROM %s ORDER BY id DESC", versionTable)

	err := dbCon.WithTenant(t.Context(), tenant, func(tx *multitenancy.DB) error {
		return tx.Raw(query).Scan(&res).Error
	})

	assert.NoError(t, err)

	assert.Equal(t, version, res.Version)
}

func TestMissingSchemaScripts(t *testing.T) {
	t.Parallel()

	gooseMigrated, gooseTenant, _ := testutils.NewTestDB(t, testutils.TestDBConfig{
		CreateDatabase: true,
	})

	// There is no current support to create a tenant if shared version is set to 0
	// due to missing tenant table. Tenant must be created on a different step
	gormMigrated, _, _ := testutils.NewTestDB(t, testutils.TestDBConfig{
		CreateDatabase: true,
		SharedVersion:  new(int64(0)),
		TenantVersion:  new(int64(0)),
	}, testutils.WithGenerateTenants(0))

	assert.NoError(t, gormMigrated.MigrateSharedModels(t.Context()))
	gormTenant := testutils.NewTenant(func(_ *model.Tenant) {})
	testutils.CreateDBTenant(t, gormMigrated, gormTenant)
	err := gormMigrated.RegisterModels(
		t.Context(),
		&model.KeyConfiguration{},
		&model.Key{},
		&model.ReplicaKey{},
		&model.KeyVersion{},
		&model.KeyLabel{},
		&model.ResourceLabel{},
		&model.System{},
		&model.SystemProperty{},
		&model.Workflow{},
		&model.WorkflowApprover{},
		&model.Tenant{},
		&model.TenantConfig{},
		&model.Certificate{},
		&model.Group{},
		&model.Tag{},
		&model.ImportParams{},
		&model.Keystore{},
		&model.Event{},
	)
	assert.NoError(t, err)
	assert.NoError(t, gormMigrated.MigrateTenantModels(t.Context(), gormTenant.SchemaName))

	// This test is useful to remember the dev to create migration scripts
	// whenever models are updated as it this test will otherwise fail
	t.Run("Should fail if migrations outcome differ from auto", func(t *testing.T) {
		query := `SELECT table_name,
			column_name,
			data_type,
			is_nullable,
			character_maximum_length
		FROM information_schema.columns
		WHERE (table_schema = 'public' OR table_schema = ?) AND table_name NOT LIKE '%goose%'
		ORDER BY table_name, ordinal_position`

		var gooseRows []ColumnInfo
		err := gooseMigrated.Raw(query, gooseTenant[0]).Scan(&gooseRows).Error
		assert.NoError(t, err)

		var gormRows []ColumnInfo
		err = gormMigrated.Raw(query, gormTenant.SchemaName).Scan(&gormRows).Error
		assert.NoError(t, err)

		assert.Subset(t, gooseRows, gormRows)
	})
}

//nolint:cyclop
func TestSchemaMigrations(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		target          db.MigrationTarget
		downgrade       bool
		version         int64
		setupData       func(t *testing.T) func(db *multitenancy.DB) error
		assertMigration func(t *testing.T) func(db *multitenancy.DB) error
	}{
		{
			name:      "Should up shared/00001_init_shared.sql",
			downgrade: false,
			target:    db.SharedTarget,
			version:   1,
		},
		{
			name:      "Should down shared/00001_init_shared.sql",
			downgrade: true,
			target:    db.SharedTarget,
			version:   1,
		},
		{
			name:      "Should up shared/00002_rename_keystore_pool_table.sql",
			downgrade: false,
			target:    db.SharedTarget,
			version:   2,
		},
		{
			name:      "Should down shared/00002_rename_keystore_pool_table.sql",
			downgrade: true,
			target:    db.SharedTarget,
			version:   2,
		},
		{
			name:      "Should up shared/00003_add_tenant_name.sql",
			downgrade: false,
			target:    db.SharedTarget,
			version:   3,
		},
		{
			name:      "Should down shared/00003_add_tenant_name.sql",
			downgrade: true,
			target:    db.SharedTarget,
			version:   3,
		},
		{
			name:      "Should up shared/00004_delete_tenant_region.sql",
			downgrade: false,
			target:    db.SharedTarget,
			version:   4,
		},
		{
			name:      "Should down shared/00004_delete_tenant_region.sql",
			downgrade: true,
			target:    db.SharedTarget,
			version:   4,
		},
		{
			name:      "Should up shared/00005_create_orbital_schema.sql",
			downgrade: false,
			target:    db.SharedTarget,
			version:   5,
			assertMigration: func(t *testing.T) func(con *multitenancy.DB) error {
				t.Helper()
				return func(con *multitenancy.DB) error {
					var exists bool
					err := con.Raw(`
						SELECT EXISTS (
							SELECT 1
							FROM pg_namespace
							WHERE nspname = ?
						)
						`, "orbital").Scan(&exists).Error
					assert.NoError(t, err)
					assert.True(t, exists)

					return nil
				}
			},
		},
		{
			name:      "Should down shared/00005_create_orbital_schema.sql",
			downgrade: true,
			target:    db.SharedTarget,
			version:   5,
		},

		{
			name:      "Should up tenant/00001_init_shared.sql",
			downgrade: false,
			target:    db.TenantTarget,
			version:   1,
		},
		{
			name:      "Should down tenant/00001_init_shared.sql",
			downgrade: true,
			target:    db.TenantTarget,
			version:   1,
		},
		{
			name:      "Should up tenant/00002_create_tag_table.sql",
			downgrade: false,
			target:    db.TenantTarget,
			version:   2,
		},
		{
			name:      "Should down tenant/00002_create_tag_table.sql",
			downgrade: true,
			target:    db.TenantTarget,
			version:   2,
		},
		{
			name:      "Should up tenant/00003_add_error_event_table.sql",
			downgrade: false,
			target:    db.TenantTarget,
			version:   3,
		},
		{
			name:      "Should down tenant/00003_add_error_event_table.sql",
			downgrade: true,
			target:    db.TenantTarget,
			version:   3,
		},
		{
			name:      "Should up tenant/00004_rename_group_table_expand.sql",
			downgrade: false,
			target:    db.TenantTarget,
			version:   4,
			assertMigration: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()
				return func(db *multitenancy.DB) error {
					// Verify Insert
					id := uuid.NewString()
					res := db.Exec(
						`INSERT INTO "groups" (id, "name", description, "role", iam_identifier) VALUES(?, ?, ?, ?, ?)`,
						id,
						uuid.NewString(),
						uuid.NewString(),
						uuid.NewString(),
						uuid.NewString(),
					)
					assert.NoError(t, res.Error)
					assert.Equal(t, 1, int(res.RowsAffected))

					var count int
					err := db.Raw(`SELECT COUNT(*) FROM "group" WHERE id = ?`, id).
						Scan(&count).
						Error
					assert.NoError(t, err)
					assert.Equal(t, 1, count)

					// Verify Update
					newName := uuid.NewString()
					res = db.Exec(`UPDATE "groups" SET "name" = ?`, newName)
					assert.NoError(t, res.Error)
					assert.Equal(t, 1, int(res.RowsAffected))

					err = db.Raw(`SELECT COUNT(*) FROM "group" WHERE id = ? AND "name" = ?`, id, newName).
						Scan(&count).
						Error
					assert.NoError(t, err)
					assert.Equal(t, 1, count)

					// Verify Delete
					res = db.Exec(`DELETE FROM "groups" WHERE id = ?`, id)
					assert.NoError(t, res.Error)
					assert.Equal(t, 1, int(res.RowsAffected))

					err = db.Raw(`SELECT COUNT(*) FROM "group" WHERE id = ?`, id).Scan(&count).Error
					assert.NoError(t, err)
					assert.Equal(t, 0, count)

					return nil
				}
			},
		},
		{
			name:      "Should down tenant/00004_rename_group_table_expand.sql",
			downgrade: true,
			target:    db.TenantTarget,
			version:   4,
		},
		{
			name:      "Should up tenant/00005_fix_error_event_columns.sql",
			downgrade: false,
			target:    db.TenantTarget,
			version:   5,
		},
		{
			name:      "Should down tenant/00005_fix_error_event_columns.sql",
			downgrade: true,
			target:    db.TenantTarget,
			version:   5,
		},
		{
			name:      "Should up tenant/00006_refactor_key_version.sql",
			downgrade: true,
			target:    db.TenantTarget,
			version:   6,
		},
		{
			name:      "Should down tenant/00006_refactor_key_version.sql",
			downgrade: true,
			target:    db.TenantTarget,
			version:   6,
		},
		{
			name:      "Should up tenant/00007_delete_user_names.sql",
			downgrade: false,
			target:    db.TenantTarget,
			version:   7,
		},
		{
			name:      "Should down tenant/00007_delete_user_names.sql",
			downgrade: true,
			target:    db.TenantTarget,
			version:   7,
		},
		{
			name:      "Should up tenant/00008_add_minimum_approval_count.sql",
			downgrade: false,
			target:    db.TenantTarget,
			version:   8,
		},
		{
			name:      "Should down tenant/00008_add_minimum_approval_count.sql",
			downgrade: true,
			target:    db.TenantTarget,
			version:   8,
		},
		{
			name:      "Should up tenant/00009_add_under_workflow_column_to_system.sql",
			downgrade: false,
			target:    db.TenantTarget,
			version:   9,
		},
		{
			name:      "Should down tenant/00009_add_under_workflow_column_to_system.sql",
			downgrade: true,
			target:    db.TenantTarget,
			version:   9,
		},
		{
			name:      "Should up tenant/00010_add_wf_approver_groups_table.sql",
			downgrade: false,
			target:    db.TenantTarget,
			version:   10,
		},
		{
			name:      "Should down tenant/00010_add_wf_approver_groups_table.sql",
			downgrade: true,
			target:    db.TenantTarget,
			version:   10,
		},
		{
			name:      "Should up tenant/00011_delete_key_primary.sql",
			downgrade: false,
			target:    db.TenantTarget,
			version:   11,
		},
		{
			name:      "Should down tenant/00011_delete_key_primary.sql",
			downgrade: true,
			target:    db.TenantTarget,
			version:   11,
		},
		{
			name:      "Should up tenant/00012_add_enum_check_constraints.sql",
			downgrade: false,
			target:    db.TenantTarget,
			version:   12,
			assertMigration: func(t *testing.T) func(con *multitenancy.DB) error {
				t.Helper()
				return func(con *multitenancy.DB) error {
					cases := []struct {
						name string
						sql  string
					}{
						{
							name: "workflows.state",
							sql:  `INSERT INTO workflows (created_at, updated_at, id, state, initiator_id, artifact_type, artifact_id, action_type) VALUES (now(), now(), gen_random_uuid(), 'BOGUS', 'u', 'KEY', gen_random_uuid(), 'DELETE')`,
						},
						{
							name: "workflows.action_type",
							sql:  `INSERT INTO workflows (created_at, updated_at, id, state, initiator_id, artifact_type, artifact_id, action_type) VALUES (now(), now(), gen_random_uuid(), 'INITIAL', 'u', 'KEY', gen_random_uuid(), 'BOGUS')`,
						},
						{
							name: "workflows.artifact_type",
							sql:  `INSERT INTO workflows (created_at, updated_at, id, state, initiator_id, artifact_type, artifact_id, action_type) VALUES (now(), now(), gen_random_uuid(), 'INITIAL', 'u', 'BOGUS', gen_random_uuid(), 'DELETE')`,
						},
						{
							name: "keys.state",
							sql:  `INSERT INTO keys (created_at, updated_at, id, key_configuration_id, name, key_type, algorithm, provider, region, state) VALUES (now(), now(), gen_random_uuid(), '00000000-0000-0000-0000-000000000001'::uuid, 'n', 't', 'a', 'p', 'r', 'BOGUS')`,
						},
						{
							name: "systems.status",
							sql:  `INSERT INTO systems (id, identifier, region, type, status) VALUES (gen_random_uuid(), 'i', 'r', 't', 'BOGUS')`,
						},
					}
					for _, c := range cases {
						// Wrap each insert in its own transaction so a CHECK
						// violation rolls back without aborting the others.
						err := con.Transaction(func(tx *multitenancy.DB) error {
							return tx.Exec(c.sql).Error
						})
						assert.ErrorContains(t, err, "violates check constraint",
							"%s: insert with invalid value should be rejected by CHECK", c.name)
					}
					return nil
				}
			},
		},
		{
			name:      "Should down tenant/00012_add_enum_check_constraints.sql",
			downgrade: true,
			target:    db.TenantTarget,
			version:   12,
		},
		{
			name:      "Should up tenant/00013_add_under_workflow_column_to_key.sql",
			downgrade: false,
			target:    db.TenantTarget,
			version:   13,
		},
		{
			name:      "Should down tenant/00013_add_under_workflow_column_to_key.sql",
			downgrade: true,
			target:    db.TenantTarget,
			version:   13,
		},
		{
			name:      "Should up tenant/00014_add_system_target_keyconfig.sql",
			downgrade: false,
			target:    db.TenantTarget,
			version:   14,
		},
		{
			name:      "Should down tenant/00014_add_system_target_keyconfig.sql",
			downgrade: true,
			target:    db.TenantTarget,
			version:   14,
		},
		{
			name:      "Should up tenant/00015_add_more_enum_check_constraints.sql",
			downgrade: false,
			target:    db.TenantTarget,
			version:   15,
			assertMigration: func(t *testing.T) func(con *multitenancy.DB) error {
				t.Helper()
				return func(con *multitenancy.DB) error {
					// Seed a valid keys row so import_params inserts satisfy the FK.
					keyID := uuid.New()
					seedErr := con.Transaction(func(tx *multitenancy.DB) error {
						return tx.Exec(
							`INSERT INTO keys (created_at, updated_at, id, key_configuration_id, name, key_type, algorithm, provider, region, state) VALUES (now(), now(), ?, gen_random_uuid(), 'seed-key', 'BYOK', 'AES256', 'TEST', 'us-east-1', 'ENABLED')`,
							keyID,
						).Error
					})
					require.NoError(t, seedErr, "failed to seed valid keys row")

					cases := []struct {
						name string
						sql  string
						args []any
					}{
						{
							name: "keys.key_type",
							sql:  `INSERT INTO keys (created_at, updated_at, id, key_configuration_id, name, key_type, algorithm, provider, region, state) VALUES (now(), now(), ?, ?, 'n', 'BOGUS', 'AES256', 'p', 'r', 'ENABLED')`,
							args: []any{uuid.New(), uuid.New()},
						},
						{
							name: "keys.algorithm",
							sql:  `INSERT INTO keys (created_at, updated_at, id, key_configuration_id, name, key_type, algorithm, provider, region, state) VALUES (now(), now(), ?, ?, 'n', 'BYOK', 'BOGUS', 'p', 'r', 'ENABLED')`,
							args: []any{uuid.New(), uuid.New()},
						},
						{
							name: "import_params.wrapping_alg",
							sql:  `INSERT INTO import_params (created_at, updated_at, key_id, wrapping_alg, hash_function, public_key_pem) VALUES (now(), now(), ?, 'BOGUS', 'SHA256', 'pem')`,
							args: []any{keyID},
						},
						{
							name: "import_params.hash_function",
							sql:  `INSERT INTO import_params (created_at, updated_at, key_id, wrapping_alg, hash_function, public_key_pem) VALUES (now(), now(), ?, 'CKM_RSA_AES_KEY_WRAP', 'BOGUS', 'pem')`,
							args: []any{keyID},
						},
						{
							name: "workflows.parameters_resource_type",
							sql:  `INSERT INTO workflows (created_at, updated_at, id, state, initiator_id, artifact_type, artifact_id, action_type, parameters_resource_type) VALUES (now(), now(), gen_random_uuid(), 'INITIAL', 'u', 'KEY', gen_random_uuid(), 'DELETE', 'BOGUS')`,
						},
						{
							name: "systems.type",
							sql:  `INSERT INTO systems (id, identifier, region, type, status) VALUES (gen_random_uuid(), 'i', 'r', 'BOGUS', 'CONNECTED')`,
						},
						{
							name: "certificates.state",
							sql:  `INSERT INTO certificates (id, fingerprint, common_name, state, creation_date, expiration_date) VALUES (gen_random_uuid(), 'fp', 'cn', 'BOGUS', now(), now())`,
						},
						{
							name: "certificates.purpose",
							sql:  `INSERT INTO certificates (id, fingerprint, common_name, purpose, creation_date, expiration_date) VALUES (gen_random_uuid(), 'fp', 'cn', 'BOGUS', now(), now())`,
						},
					}
					for _, c := range cases {
						// Wrap each insert in its own transaction so a CHECK
						// violation rolls back without aborting the others.
						err := con.Transaction(func(tx *multitenancy.DB) error {
							return tx.Exec(c.sql, c.args...).Error
						})
						assert.ErrorContains(t, err, "violates check constraint",
							"%s: insert with invalid value should be rejected by CHECK", c.name)
					}
					return nil
				}
			},
		},
		{
			name:      "Should down tenant/00015_add_more_enum_check_constraints.sql",
			downgrade: true,
			target:    db.TenantTarget,
			version:   15,
		},
		{
			name:      "Should up tenant/00016_add_pending_creation_key_state.sql",
			downgrade: false,
			target:    db.TenantTarget,
			version:   16,
		},
		{
			name:      "Should down tenant/00016_add_pending_creation_key_state.sql",
			downgrade: true,
			target:    db.TenantTarget,
			version:   16,
		},
		{
			name:      "Should up tenant/00017_add_status_to_keyversions.sql",
			downgrade: false,
			target:    db.TenantTarget,
			version:   17,
		},
		{
			name:      "Should down tenant/00017_add_status_to_keyversions.sql",
			downgrade: true,
			target:    db.TenantTarget,
			version:   17,
		},
		{
			name:      "Should up tenant/00018_add_pending_registration_key_state.sql",
			downgrade: false,
			target:    db.TenantTarget,
			version:   18,
		},
		{
			name:      "Should down tenant/00018_add_pending_registration_key_state.sql",
			downgrade: true,
			target:    db.TenantTarget,
			version:   18,
		},
		{
			name:      "Should up tenant/00019_add_workflow_config_constraints.sql",
			downgrade: false,
			target:    db.TenantTarget,
			version:   19,
			assertMigration: func(t *testing.T) func(con *multitenancy.DB) error {
				t.Helper()
				return func(con *multitenancy.DB) error {
					cases := []struct {
						name string
						sql  string
					}{
						{
							name: "minimumApprovals below min (1)",
							sql:  `INSERT INTO tenant_configs (key, value) VALUES ('WORKFLOW_CONFIG', '{"minimumApprovals": 1}')`,
						},
						{
							name: "minimumApprovals above max (6)",
							sql:  `INSERT INTO tenant_configs (key, value) VALUES ('WORKFLOW_CONFIG', '{"minimumApprovals": 6}')`,
						},
						{
							name: "retentionPeriodDays below min (6)",
							sql:  `INSERT INTO tenant_configs (key, value) VALUES ('WORKFLOW_CONFIG', '{"retentionPeriodDays": 6}')`,
						},
						{
							name: "retentionPeriodDays above max (31)",
							sql:  `INSERT INTO tenant_configs (key, value) VALUES ('WORKFLOW_CONFIG', '{"retentionPeriodDays": 31}')`,
						},
						{
							name: "maxExpiryPeriodDays below min (0)",
							sql:  `INSERT INTO tenant_configs (key, value) VALUES ('WORKFLOW_CONFIG', '{"maxExpiryPeriodDays": 0}')`,
						},
						{
							name: "maxExpiryPeriodDays above max (8)",
							sql:  `INSERT INTO tenant_configs (key, value) VALUES ('WORKFLOW_CONFIG', '{"maxExpiryPeriodDays": 8}')`,
						},
					}
					for _, c := range cases {
						err := con.Transaction(func(tx *multitenancy.DB) error {
							return tx.Exec(c.sql).Error
						})
						assert.ErrorContains(t, err, "violates check constraint",
							"%s: insert with out-of-bounds value should be rejected", c.name)
					}
					return nil
				}
			},
		},
		{
			name:      "Should down tenant/00019_add_workflow_config_constraints.sql",
			downgrade: true,
			target:    db.TenantTarget,
			version:   19,
		},
		{
			name:      "Should up tenant/00020_flatten_tenant_configs.sql",
			downgrade: false,
			target:    db.TenantTarget,
			version:   20,
			assertMigration: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()

				return func(db *multitenancy.DB) error {
					var typeExists, valueTextExists bool
					err := db.Raw(`
						SELECT
							EXISTS (SELECT 1 FROM information_schema.columns
								WHERE table_name = 'tenant_configs' AND column_name = 'type'),
							EXISTS (SELECT 1 FROM information_schema.columns
								WHERE table_name = 'tenant_configs' AND column_name = 'value_text')
					`).Row().Scan(&typeExists, &valueTextExists)
					assert.NoError(t, err)
					assert.True(t, typeExists, "type column must be added")
					assert.True(t, valueTextExists, "value_text column must be added")

					return nil
				}
			},
		},
		{
			name:      "Should down tenant/00020_flatten_tenant_configs.sql",
			downgrade: true,
			target:    db.TenantTarget,
			version:   20,
			assertMigration: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()

				return func(db *multitenancy.DB) error {
					var valueTextExists bool
					err := db.Raw(`
						SELECT EXISTS (SELECT 1 FROM information_schema.columns
							WHERE table_name = 'tenant_configs' AND column_name = 'value_text')
					`).Row().Scan(&valueTextExists)
					assert.NoError(t, err)
					assert.False(t, valueTextExists, "value_text column must be dropped")

					return nil
				}
			},
		},
		{
			name:      "Should up tenant/00021_add_primary_key_id_fkey.sql",
			downgrade: false,
			target:    db.TenantTarget,
			version:   21,
			setupData: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()
				return func(db *multitenancy.DB) error {
					groupID := uuid.New()
					if err := db.Exec(`INSERT INTO "group" (id, name, description, role, iam_identifier) VALUES (?, 'g', 'd', 'r', 'i')`, groupID).Error; err != nil {
						return err
					}
					return db.Exec(
						`INSERT INTO key_configurations (created_at, updated_at, id, name, admin_group_id, creator_id, primary_key_id) VALUES (now(), now(), '00000000-0000-0000-0000-000000000021', 'kc-orphan', ?, 'c', ?)`,
						groupID,
						uuid.New().String(),
					).Error
				}
			},
			assertMigration: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()
				return func(db *multitenancy.DB) error {
					var primaryKeyID *string
					err := db.Raw(`SELECT primary_key_id FROM key_configurations WHERE id = '00000000-0000-0000-0000-000000000021'`).
						Scan(&primaryKeyID).
						Error
					assert.NoError(t, err)
					assert.Nil(
						t,
						primaryKeyID,
						"orphaned primary_key_id must be nulled by migration 21",
					)
					return nil
				}
			},
		},
		{
			name:      "Should down tenant/00021_add_primary_key_id_fkey.sql",
			downgrade: true,
			target:    db.TenantTarget,
			version:   21,
		},
		{
			name:      "Should up tenant/00022_refactor_workflow_approvers_to_tasks.sql",
			downgrade: false,
			target:    db.TenantTarget,
			version:   22,
		},
		{
			name:      "Should down tenant/00022_refactor_workflow_approvers_to_tasks.sql",
			downgrade: true,
			target:    db.TenantTarget,
			version:   22,
		},
		{
			name:      "Should up tenant/00023_add_system_grouping.sql",
			downgrade: false,
			target:    db.TenantTarget,
			version:   23,
		},
		{
			name:      "Should down tenant/00023_add_system_grouping.sql",
			downgrade: true,
			target:    db.TenantTarget,
			version:   23,
		},
		{
			name:      "Should up tenant/00024_drop_legacy_tenant_config_blobs.sql",
			downgrade: false,
			target:    db.TenantTarget,
			version:   24,
			setupData: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()

				return func(db *multitenancy.DB) error {
					// A flat row plus a straggler blob left by an old binary.
					return db.Exec(
						`INSERT INTO tenant_configs ("key", value_text, "type") VALUES
							('enabled', 'true', 'workflow');
						 INSERT INTO tenant_configs ("key", value, "type") VALUES
							('WORKFLOW_CONFIG', '{"MinimumApprovals":9}'::jsonb, '')`,
					).Error
				}
			},
			assertMigration: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()

				return func(db *multitenancy.DB) error {
					// Straggler captured into a flat row before the blob was dropped.
					var minApprovals string
					err := db.Raw(
						`SELECT value FROM tenant_configs WHERE "type" = 'workflow' AND "key" = 'minimum_approvals'`,
					).Scan(&minApprovals).Error
					assert.NoError(t, err)
					assert.Equal(t, "9", minApprovals)

					// Legacy blob rows removed.
					var blobCount int
					err = db.Raw(
						`SELECT COUNT(*) FROM tenant_configs WHERE length("type") = 0`,
					).Scan(&blobCount).Error
					assert.NoError(t, err)
					assert.Equal(t, 0, blobCount, "legacy blob rows must be removed")

					// value_text renamed to value; legacy value column gone.
					var valueExists, valueTextExists bool
					err = db.Raw(`
						SELECT
							EXISTS (SELECT 1 FROM information_schema.columns
								WHERE table_name = 'tenant_configs' AND column_name = 'value'),
							EXISTS (SELECT 1 FROM information_schema.columns
								WHERE table_name = 'tenant_configs' AND column_name = 'value_text')
					`).Row().Scan(&valueExists, &valueTextExists)
					assert.NoError(t, err)
					assert.True(t, valueExists, "value column must exist")
					assert.False(t, valueTextExists, "value_text column must be renamed away")

					return nil
				}
			},
		},
		{
			name:      "Should down tenant/00024_drop_legacy_tenant_config_blobs.sql",
			downgrade: true,
			target:    db.TenantTarget,
			version:   24,
			assertMigration: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()

				return func(db *multitenancy.DB) error {
					// value_text restored, legacy value (jsonb) column back.
					var valueTextExists, valueExists bool
					var valueTextNullable string
					err := db.Raw(`
						SELECT
							EXISTS (SELECT 1 FROM information_schema.columns
								WHERE table_name = 'tenant_configs' AND column_name = 'value_text'),
							EXISTS (SELECT 1 FROM information_schema.columns
								WHERE table_name = 'tenant_configs' AND column_name = 'value'),
							COALESCE((SELECT is_nullable FROM information_schema.columns
								WHERE table_name = 'tenant_configs' AND column_name = 'value_text'), 'YES')
					`).Row().Scan(&valueTextExists, &valueExists, &valueTextNullable)
					assert.NoError(t, err)
					assert.True(t, valueTextExists, "value_text column must be restored")
					assert.True(t, valueExists, "legacy value column must be restored")
					assert.Equal(t, "YES", valueTextNullable, "value_text must be nullable again")

					// Primary key back to (key); the (key, type) unique index restored.
					var pkCols string
					err = db.Raw(`
						SELECT string_agg(a.attname, ',' ORDER BY array_position(i.indkey, a.attnum))
						FROM pg_index i
						JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = ANY (i.indkey)
						WHERE i.indrelid = 'tenant_configs'::regclass AND i.indisprimary
					`).Scan(&pkCols).Error
					assert.NoError(t, err)
					assert.Equal(t, "key", pkCols, "primary key must be restored to (key)")

					var keyTypeIndexExists bool
					err = db.Raw(`
						SELECT EXISTS (SELECT 1 FROM pg_indexes
							WHERE tablename = 'tenant_configs' AND indexname = 'idx_tenant_configs_key_type')
					`).Row().Scan(&keyTypeIndexExists)
					assert.NoError(t, err)
					assert.True(
						t,
						keyTypeIndexExists,
						"idx_tenant_configs_key_type must be restored",
					)

					return nil
				}
			},
		},
		{
			name:      "Should up tenant/00025_add_workflow_config_flat_constraints.sql",
			downgrade: false,
			target:    db.TenantTarget,
			version:   25,
			assertMigration: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()

				return func(db *multitenancy.DB) error {
					// Each probe runs in its own savepoint so a rejected insert
					// does not poison the shared assertion transaction.
					probe := func(sql string) error {
						return db.Transaction(func(tx *multitenancy.DB) error {
							return tx.Exec(sql).Error
						})
					}

					// New out-of-bounds workflow rows are rejected.
					err := probe(`INSERT INTO tenant_configs ("key", value, "type") VALUES
						('minimum_approvals', '6', 'workflow')`)
					assert.Error(t, err, "minimum_approvals above 5 must be rejected")

					err = probe(`INSERT INTO tenant_configs ("key", value, "type") VALUES
						('retention_period_days', '31', 'workflow')`)
					assert.Error(t, err, "retention_period_days above 30 must be rejected")

					err = probe(`INSERT INTO tenant_configs ("key", value, "type") VALUES
						('max_expiry_period_days', '8', 'workflow')`)
					assert.Error(t, err, "max_expiry_period_days above 7 must be rejected")

					// A non-numeric workflow value is rejected cleanly, not thrown.
					err = probe(`INSERT INTO tenant_configs ("key", value, "type") VALUES
						('minimum_approvals', 'abc', 'workflow')`)
					assert.Error(t, err, "non-numeric workflow value must be rejected")

					// In-bounds workflow rows are accepted.
					err = probe(`INSERT INTO tenant_configs ("key", value, "type") VALUES
						('retention_period_days', '30', 'workflow')`)
					assert.NoError(t, err, "retention_period_days within bounds must be accepted")

					// Non-workflow rows with non-numeric values must not trip the
					// cast guard (the CASE prevents value::int on these rows).
					err = probe(`INSERT INTO tenant_configs ("key", value, "type") VALUES
						('minimum_approvals', 'not-a-number', 'other')`)
					assert.NoError(t, err, "non-workflow rows must be unaffected by the cast guard")

					err = probe(`INSERT INTO tenant_configs ("key", value, "type") VALUES
						('management_access_data', '{"url":"https://x"}', 'default_keystore')`)
					assert.NoError(t, err, "default_keystore blob rows must be unaffected")

					return nil
				}
			},
		},
		{
			name:      "Should down tenant/00025_add_workflow_config_flat_constraints.sql",
			downgrade: true,
			target:    db.TenantTarget,
			version:   25,
			assertMigration: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()

				return func(db *multitenancy.DB) error {
					// With the constraint gone, an out-of-bounds row is accepted.
					err := db.Exec(
						`INSERT INTO tenant_configs ("key", value, "type") VALUES
							('minimum_approvals', '6', 'workflow')`,
					).Error
					assert.NoError(t, err, "constraint must be dropped")

					return nil
				}
			},
		},
		{
			name:      "Should up tenant/00026_rename_workflow_config_keys.sql",
			downgrade: false,
			target:    db.TenantTarget,
			version:   26,
			assertMigration: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()

				return func(con *multitenancy.DB) error {
					probe := func(sql string) error {
						return con.Transaction(func(tx *multitenancy.DB) error {
							return tx.Exec(sql).Error
						})
					}

					// New constraint on required_approvals rejects out-of-bounds values.
					err := probe(`INSERT INTO tenant_configs ("key", value, "type") VALUES
						('required_approvals', '6', 'workflow')`)
					assert.Error(t, err, "required_approvals above 5 must be rejected")

					err = probe(`INSERT INTO tenant_configs ("key", value, "type") VALUES
						('required_approvals', '1', 'workflow')`)
					assert.Error(t, err, "required_approvals below 2 must be rejected")

					// Old constraint on minimum_approvals is dropped — out-of-bounds accepted.
					err = probe(`INSERT INTO tenant_configs ("key", value, "type") VALUES
						('minimum_approvals', '6', 'workflow')`)
					assert.NoError(t, err, "old minimum_approvals constraint must be dropped")

					// New constraint on max_allowed_expiry_period_days rejects out-of-bounds.
					err = probe(`INSERT INTO tenant_configs ("key", value, "type") VALUES
						('max_allowed_expiry_period_days', '8', 'workflow')`)
					assert.Error(t, err, "max_allowed_expiry_period_days above 7 must be rejected")

					// Old constraint on max_expiry_period_days is dropped — out-of-bounds accepted.
					err = probe(`INSERT INTO tenant_configs ("key", value, "type") VALUES
						('max_expiry_period_days', '8', 'workflow')`)
					assert.NoError(t, err, "old max_expiry_period_days constraint must be dropped")

					// retention_period_days constraint from 00025 must remain intact.
					err = probe(`INSERT INTO tenant_configs ("key", value, "type") VALUES
						('retention_period_days', '31', 'workflow')`)
					assert.Error(t, err, "retention_period_days above 30 must still be rejected")

					return nil
				}
			},
		},
		{
			name:      "Should down tenant/00026_rename_workflow_config_keys.sql",
			downgrade: true,
			target:    db.TenantTarget,
			version:   26,
		},
		{
			name:      "Should up tenant/00027_add_wf_key_configurations_table.sql",
			downgrade: false,
			target:    db.TenantTarget,
			version:   27,
			assertMigration: func(t *testing.T) func(con *multitenancy.DB) error {
				t.Helper()
				return func(con *multitenancy.DB) error {
					var exists bool
					err := con.Raw(`
						SELECT EXISTS (
							SELECT 1 FROM information_schema.tables
							WHERE table_name = 'workflow_key_configurations'
						)
					`).Scan(&exists).Error
					assert.NoError(t, err)
					assert.True(t, exists, "workflow_key_configurations table must exist")

					// Verify FK constraints work: insert without a valid workflow_id must fail.
					err = con.Transaction(func(tx *multitenancy.DB) error {
						return tx.Exec(`
							INSERT INTO workflow_key_configurations (id, workflow_id, key_configuration_id)
							VALUES (gen_random_uuid(), gen_random_uuid(), gen_random_uuid())
						`).Error
					})
					assert.ErrorContains(t, err, "violates foreign key constraint",
						"insert with non-existent workflow_id must be rejected")

					return nil
				}
			},
		},
		{
			name:      "Should down tenant/00027_add_wf_key_configurations_table.sql",
			downgrade: true,
			target:    db.TenantTarget,
			version:   27,
		},
		{
			name:      "Should up tenant/00028_add_pending_approvals_indexes.sql",
			downgrade: false,
			target:    db.TenantTarget,
			version:   28,
			assertMigration: func(t *testing.T) func(con *multitenancy.DB) error {
				t.Helper()
				return func(con *multitenancy.DB) error {
					indexes := []string{"idx_workflows_state", "idx_wkc_kc_wf"}
					for _, idx := range indexes {
						var exists bool
						err := con.Raw(`
							SELECT EXISTS (
								SELECT 1 FROM pg_indexes WHERE indexname = ?
							)
						`, idx).Scan(&exists).Error
						assert.NoError(t, err)
						assert.True(t, exists, "index %s must exist", idx)
					}
					return nil
				}
			},
		},
		{
			name:      "Should down tenant/00028_add_pending_approvals_indexes.sql",
			downgrade: true,
			target:    db.TenantTarget,
			version:   28,
		},
		{
			name:    "Should up tenant/00029_drop_system_type_constraint.sql",
			target:  db.TenantTarget,
			version: 29,
			assertMigration: func(t *testing.T) func(con *multitenancy.DB) error {
				t.Helper()
				return func(con *multitenancy.DB) error {
					system := testutils.NewSystem(func(s *model.System) { s.Type = "CUSTOM" })
					require.NoError(t, con.Create(system).Error)
					loaded := &model.System{ID: system.ID}
					require.NoError(t, con.First(loaded).Error)
					assert.Equal(t, "CUSTOM", loaded.Type)
					return nil
				}
			},
		},
		{
			name:      "Should down tenant/00029_drop_system_type_constraint.sql",
			downgrade: true,
			target:    db.TenantTarget,
			version:   29,
			assertMigration: func(t *testing.T) func(con *multitenancy.DB) error {
				t.Helper()
				return func(con *multitenancy.DB) error {
					err := con.Transaction(func(tx *multitenancy.DB) error {
						return tx.Exec(`INSERT INTO systems (id, identifier, region, type, status)
							VALUES (gen_random_uuid(), 'custom-id', 'eu', 'CUSTOM', 'CONNECTED')`).Error
					})
					assert.ErrorContains(t, err, "chk_systems_type")
					return nil
				}
			},
		},
		{
			name:    "Should up tenant/00030_add_replica_keys.sql",
			target:  db.TenantTarget,
			version: 30,
			assertMigration: func(t *testing.T) func(con *multitenancy.DB) error {
				t.Helper()
				return func(con *multitenancy.DB) error {
					assert.True(t, con.Migrator().HasTable(&model.ReplicaKey{}))
					err := con.Transaction(func(tx *multitenancy.DB) error {
						return tx.Create(&model.ReplicaKey{
							ID: uuid.New(), KeyID: uuid.New(), NativeID: "orphan",
						}).Error
					})
					assert.ErrorContains(t, err, "fk_keys_native_entries")
					return nil
				}
			},
		},
		{
			name:      "Should down tenant/00030_add_replica_keys.sql",
			downgrade: true,
			target:    db.TenantTarget,
			version:   30,
			assertMigration: func(t *testing.T) func(con *multitenancy.DB) error {
				t.Helper()
				return func(con *multitenancy.DB) error {
					assert.False(t, con.Migrator().HasTable(&model.ReplicaKey{}))
					return nil
				}
			},
		},
		{
			name:      "Should up tenant/00031_add_import_failed_key_state.sql",
			downgrade: false,
			target:    db.TenantTarget,
			version:   31,
		},
		{
			name:      "Should down tenant/00031_add_import_failed_key_state.sql",
			downgrade: true,
			target:    db.TenantTarget,
			version:   31,
		},
		{
			name:    "Should up tenant/00032_add_updated_at_to_workflow_task_view.sql",
			target:  db.TenantTarget,
			version: 32,
		},
		{
			name:      "Should down tenant/00032_add_updated_at_to_workflow_task_view.sql",
			downgrade: true,
			target:    db.TenantTarget,
			version:   32,
		},
		{
			name:    "Should up tenant/00033_add_resource_labels_table.sql",
			target:  db.TenantTarget,
			version: 33,
			assertMigration: func(t *testing.T) func(con *multitenancy.DB) error {
				t.Helper()
				return func(con *multitenancy.DB) error {
					// Table exists.
					var tableExists bool
					err := con.Raw(`
						SELECT EXISTS (
							SELECT 1 FROM information_schema.tables
							WHERE table_name = 'resource_labels'
						)
					`).Scan(&tableExists).Error
					assert.NoError(t, err)
					assert.True(t, tableExists, "resource_labels table must exist")

					// Unique-key index: duplicate (resource_type, resource_id, key) for a regular
					// label must be rejected.
					resourceID := uuid.New()
					err = con.Transaction(func(tx *multitenancy.DB) error {
						return tx.Exec(`
							INSERT INTO resource_labels (id, resource_type, resource_id, key, value, created_at, updated_at)
							VALUES (gen_random_uuid(), 'KEY', ?, 'env', 'prod',    now(), now()),
							       (gen_random_uuid(), 'KEY', ?, 'env', 'staging', now(), now())
						`, resourceID, resourceID).Error
					})
					assert.ErrorContains(
						t,
						err,
						"idx_resource_labels_unique_key",
						"duplicate (resource_type, resource_id, key) for a regular label must be rejected",
					)

					// Unique-tag index: exact duplicate (resource_type, resource_id, key, value)
					// for a tag must be rejected.
					kcID := uuid.New()
					err = con.Transaction(func(tx *multitenancy.DB) error {
						return tx.Exec(`
							INSERT INTO resource_labels (id, resource_type, resource_id, key, value, created_at, updated_at)
							VALUES (gen_random_uuid(), 'KEY_CONFIG', ?, 'system.tag', 'EU', now(), now()),
							       (gen_random_uuid(), 'KEY_CONFIG', ?, 'system.tag', 'EU', now(), now())
						`, kcID, kcID).Error
					})
					assert.ErrorContains(
						t,
						err,
						"idx_resource_labels_unique_tag",
						"duplicate (resource_type, resource_id, key, value) for a tag must be rejected",
					)

					// Two different tag values for the same resource must be allowed.
					kcID2 := uuid.New()
					err = con.Exec(`
						INSERT INTO resource_labels (id, resource_type, resource_id, key, value, created_at, updated_at)
						VALUES (gen_random_uuid(), 'KEY_CONFIG', ?, 'system.tag', 'EU',   now(), now()),
						       (gen_random_uuid(), 'KEY_CONFIG', ?, 'system.tag', 'PROD', now(), now())
					`, kcID2, kcID2).Error
					assert.NoError(
						t,
						err,
						"two different tag values for the same resource must be allowed",
					)

					return nil
				}
			},
		},
		{
			name:      "Should down tenant/00033_add_resource_labels_table.sql",
			downgrade: true,
			target:    db.TenantTarget,
			version:   33,
			assertMigration: func(t *testing.T) func(con *multitenancy.DB) error {
				t.Helper()
				return func(con *multitenancy.DB) error {
					var tableExists bool
					err := con.Raw(`
						SELECT EXISTS (
							SELECT 1 FROM information_schema.tables
							WHERE table_name = 'resource_labels'
						)
					`).Scan(&tableExists).Error
					assert.NoError(t, err)
					assert.False(
						t,
						tableExists,
						"resource_labels table must be dropped by the down migration",
					)
					return nil
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			migration := db.Migration{
				Downgrade: tt.downgrade,
				Type:      db.SchemaMigration,
				Target:    tt.target,
			}

			var setupVersion int64
			if tt.downgrade {
				setupVersion = tt.version
			} else {
				setupVersion = tt.version - 1
			}

			dbCon, m, tenant := setupSchemaMigration(t, SchemaMigrationSetup{
				Target:  tt.target,
				Version: new(setupVersion),
			})

			if tt.setupData != nil {
				err := dbCon.WithTenant(t.Context(), tenant, tt.setupData(t))
				assert.NoError(t, err)
			}

			var migrateVersion int64
			if tt.downgrade {
				migrateVersion = tt.version - 1
			} else {
				migrateVersion = tt.version
			}

			_, err := m.MigrateTo(t.Context(), migration, migrateVersion)
			assert.NoError(t, err)

			assertVersion(t, dbCon, migrateVersion, db.SchemaMigrationTable, tenant)
			if tt.assertMigration != nil {
				err := dbCon.WithTenant(t.Context(), tenant, tt.assertMigration(t))
				assert.NoError(t, err)
			}
		})
	}
}

func setupDataMigration0001(t *testing.T) func(db *multitenancy.DB) error {
	t.Helper()

	return func(db *multitenancy.DB) error {
		groupID1 := uuid.New()
		groupID2 := uuid.New()
		groupID3 := uuid.New()
		groups := []*model.Group{
			testutils.NewGroup(func(g *model.Group) { g.ID = groupID1 }),
			testutils.NewGroup(func(g *model.Group) { g.ID = groupID2 }),
			testutils.NewGroup(func(g *model.Group) { g.ID = groupID3 }),
		}
		for _, g := range groups {
			assert.NoError(t, db.Create(g).Error)
		}

		wfs := []*model.Workflow{
			testutils.NewWorkflow(func(w *model.Workflow) {
				w.ApproverGroupIDs = json.RawMessage(
					fmt.Sprintf(`["%s", "%s"]`, groupID1, groupID2),
				)
				w.InitiatorID = "user-1"
			}),
			testutils.NewWorkflow(func(w *model.Workflow) {
				w.ApproverGroupIDs = json.RawMessage(fmt.Sprintf(`["%s"]`, groupID3))
				w.InitiatorID = "user-2"
			}),
			testutils.NewWorkflow(func(w *model.Workflow) { w.InitiatorID = "user-3" }),
		}
		for _, w := range wfs {
			// Omit Tasks: at schema v10, workflow_tasks does not exist yet
			assert.NoError(t, db.Omit("Tasks").Create(w).Error)
		}
		return nil
	}
}

func assertDataMigration0001(t *testing.T) func(db *multitenancy.DB) error {
	t.Helper()

	return func(db *multitenancy.DB) error {
		var count int
		assert.NoError(
			t,
			db.Raw(`SELECT COUNT(*) FROM workflow_approver_groups`).Scan(&count).Error,
		)
		assert.Equal(t, 3, count)

		var workflow1ID string
		assert.NoError(
			t,
			db.Raw(`SELECT id FROM workflows WHERE initiator_id = 'user-1'`).
				Scan(&workflow1ID).
				Error,
		)
		assert.NoError(
			t,
			db.Raw(`SELECT COUNT(*) FROM workflow_approver_groups WHERE workflow_id = ?`, workflow1ID).
				Scan(&count).
				Error,
		)
		assert.Equal(t, 2, count)

		var workflow2ID string
		assert.NoError(
			t,
			db.Raw(`SELECT id FROM workflows WHERE initiator_id = 'user-2'`).
				Scan(&workflow2ID).
				Error,
		)
		assert.NoError(
			t,
			db.Raw(`SELECT COUNT(*) FROM workflow_approver_groups WHERE workflow_id = ?`, workflow2ID).
				Scan(&count).
				Error,
		)
		assert.Equal(t, 1, count)

		var workflow3ID string
		assert.NoError(
			t,
			db.Raw(`SELECT id FROM workflows WHERE initiator_id = 'user-3'`).
				Scan(&workflow3ID).
				Error,
		)
		assert.NoError(
			t,
			db.Raw(`SELECT COUNT(*) FROM workflow_approver_groups WHERE workflow_id = ?`, workflow3ID).
				Scan(&count).
				Error,
		)
		assert.Equal(t, 0, count)

		return nil
	}
}

func setupDataMigration0002(t *testing.T) func(db *multitenancy.DB) error {
	t.Helper()
	return func(db *multitenancy.DB) error {
		// Single WORKFLOW_CONFIG row with all fields out of bounds.
		// key is the PRIMARY KEY so only one row per key is allowed.
		err := db.Exec(
			`INSERT INTO tenant_configs (key, value) VALUES ('WORKFLOW_CONFIG', '{"minimumApprovals": 1, "retentionPeriodDays": 31, "maxExpiryPeriodDays": 8}'::jsonb)`,
		).Error
		assert.NoError(t, err)
		// Non-WORKFLOW_CONFIG row should not be touched by the migration.
		err = db.Exec(
			`INSERT INTO tenant_configs (key, value) VALUES ('OTHER_CONFIG', '{"minimumApprovals": 1}'::jsonb)`,
		).Error
		assert.NoError(t, err)
		return nil
	}
}

func assertDataMigration0002(t *testing.T) func(db *multitenancy.DB) error {
	t.Helper()
	return func(db *multitenancy.DB) error {
		// Verify each field was clamped to its boundary value.
		cases := []struct {
			desc  string
			field string
			want  int
		}{
			{"minimumApprovals clamped from 1 to 2", "minimumApprovals", 2},
			{"retentionPeriodDays clamped from 31 to 30", "retentionPeriodDays", 30},
			{"maxExpiryPeriodDays clamped from 8 to 7", "maxExpiryPeriodDays", 7},
		}
		for _, c := range cases {
			var got int
			err := db.Raw(`SELECT (value->>?)::int FROM tenant_configs WHERE key = 'WORKFLOW_CONFIG'`, c.field).
				Scan(&got).
				Error
			assert.NoError(t, err)
			assert.Equal(t, c.want, got, c.desc)
		}

		// non-WORKFLOW_CONFIG row should be untouched
		var count int
		err := db.Raw(`SELECT COUNT(*) FROM tenant_configs WHERE key = 'OTHER_CONFIG' AND (value->>'minimumApprovals')::int = 1`).
			Scan(&count).
			Error
		assert.NoError(t, err)
		assert.Equal(t, 1, count, "non-WORKFLOW_CONFIG row should not be touched")
		return nil
	}
}

func setupDataMigration0003(t *testing.T) func(db *multitenancy.DB) error {
	t.Helper()
	return func(db *multitenancy.DB) error {
		return db.Exec(
			`INSERT INTO tenant_configs ("key", value, "type") VALUES ('DEFAULT_KEYSTORE', '{"localityId":"loc-1","commonName":"cn-1"}', '')`,
		).Error
	}
}

func assertDataMigration0003(t *testing.T) func(db *multitenancy.DB) error {
	t.Helper()
	return func(db *multitenancy.DB) error {
		var locality string
		err := db.Raw(
			`SELECT value::jsonb -> 'roleManagementConfig' ->> 'localityId' FROM tenant_configs WHERE "key" = 'DEFAULT_KEYSTORE'`,
		).Scan(&locality).Error
		assert.NoError(t, err)
		assert.Equal(t, "loc-1", locality)

		var hasLegacyShape bool
		err = db.Raw(`SELECT value::jsonb ? 'localityId' FROM tenant_configs WHERE "key" = 'DEFAULT_KEYSTORE'`).
			Scan(&hasLegacyShape).
			Error
		assert.NoError(t, err)
		assert.False(t, hasLegacyShape, "flat keystore shape must be rewritten to nested")
		return nil
	}
}

func setupDataMigration0003Down(t *testing.T) func(db *multitenancy.DB) error {
	t.Helper()
	return func(db *multitenancy.DB) error {
		return db.Exec(
			`INSERT INTO tenant_configs ("key", value, "type") VALUES ('DEFAULT_KEYSTORE', '{"roleManagementConfig":{"localityId":"loc-1","commonName":"cn-1"}}', '')`,
		).Error
	}
}

func assertDataMigration0003Down(t *testing.T) func(db *multitenancy.DB) error {
	t.Helper()
	return func(db *multitenancy.DB) error {
		var locality string
		err := db.Raw(`SELECT value::jsonb ->> 'localityId' FROM tenant_configs WHERE "key" = 'DEFAULT_KEYSTORE'`).
			Scan(&locality).
			Error
		assert.NoError(t, err)
		assert.Equal(t, "loc-1", locality, "repair down must restore the flat keystore shape")
		return nil
	}
}

func setupDataMigration0004(t *testing.T) func(db *multitenancy.DB) error {
	t.Helper()
	return func(db *multitenancy.DB) error {
		return db.Exec(
			`INSERT INTO tenant_configs ("key", value, "type") VALUES
				('WORKFLOW_CONFIG', '{"Enabled":true,"MinimumApprovals":2,"RetentionPeriodDays":30,"DefaultExpiryPeriodDays":7,"MaxExpiryPeriodDays":14}', ''),
				('DEFAULT_KEYSTORE', '{"roleManagementConfig":{"localityId":"loc-1","commonName":"cn-1"}}', '')`,
		).Error
	}
}

func assertDataMigration0004(t *testing.T) func(db *multitenancy.DB) error {
	t.Helper()
	return func(db *multitenancy.DB) error {
		var count int

		assert.NoError(
			t,
			db.Raw(`SELECT COUNT(*) FROM tenant_configs WHERE "type" = 'workflow'`).
				Scan(&count).
				Error,
		)
		assert.Equal(t, 5, count, "all 5 workflow keys must be flattened")

		var enabled string
		assert.NoError(
			t,
			db.Raw(`SELECT value_text FROM tenant_configs WHERE "type" = 'workflow' AND "key" = 'enabled'`).
				Scan(&enabled).
				Error,
		)
		assert.Equal(t, "true", enabled)

		var minApprovals string
		assert.NoError(
			t,
			db.Raw(`SELECT value_text FROM tenant_configs WHERE "type" = 'workflow' AND "key" = 'minimum_approvals'`).
				Scan(&minApprovals).
				Error,
		)
		assert.Equal(t, "2", minApprovals)

		assert.NoError(
			t,
			db.Raw(`SELECT COUNT(*) FROM tenant_configs WHERE "type" = 'default_keystore'`).
				Scan(&count).
				Error,
		)
		assert.Equal(t, 2, count, "locality_id and common_name must be flattened")

		var locality string
		assert.NoError(
			t,
			db.Raw(`SELECT value_text FROM tenant_configs WHERE "type" = 'default_keystore' AND "key" = 'locality_id'`).
				Scan(&locality).
				Error,
		)
		assert.Equal(t, "loc-1", locality)

		// Legacy blobs are preserved as a read-time fallback for unmigrated tenants.
		assert.NoError(
			t,
			db.Raw(`SELECT COUNT(*) FROM tenant_configs WHERE length("type") = 0`).
				Scan(&count).
				Error,
		)
		assert.Equal(t, 2, count, "legacy blobs must remain")
		return nil
	}
}

func setupDataMigration0004Down(t *testing.T) func(db *multitenancy.DB) error {
	t.Helper()
	return func(db *multitenancy.DB) error {
		return db.Exec(
			`INSERT INTO tenant_configs ("key", value_text, "type") VALUES
				('enabled', 'true', 'workflow'),
				('minimum_approvals', '2', 'workflow')`,
		).Error
	}
}

func assertDataMigration0004Down(t *testing.T) func(db *multitenancy.DB) error {
	t.Helper()
	return func(db *multitenancy.DB) error {
		var count int
		err := db.Raw(`SELECT COUNT(*) FROM tenant_configs WHERE length("type") > 0`).
			Scan(&count).
			Error
		assert.NoError(t, err)
		assert.Equal(t, 0, count, "flatten down must remove flat rows")
		return nil
	}
}

func setupDataMigration0005KeyConfiguration(t *testing.T) func(db *multitenancy.DB) error {
	t.Helper()
	return func(db *multitenancy.DB) error {
		kcID := uuid.New()
		groupID := uuid.New()
		if err := db.Exec(`INSERT INTO "group" (id, name, description, role, iam_identifier) VALUES (?, 'admin', 'd', 'r', ?)`, groupID, groupID.String()).Error; err != nil {
			return err
		}
		if err := db.Exec(
			`INSERT INTO key_configurations (created_at, updated_at, id, name, admin_group_id, creator_id) VALUES (now(), now(), ?, 'kc-1', ?, 'u')`,
			kcID, groupID,
		).Error; err != nil {
			return err
		}
		return db.Exec(
			`INSERT INTO workflows (created_at, updated_at, id, state, initiator_id, artifact_type, artifact_id, action_type)
			 VALUES (now(), now(), gen_random_uuid(), 'INITIAL', 'u', 'KEY_CONFIGURATION', ?, 'DELETE')`,
			kcID,
		).Error
	}
}

func setupDataMigration0005Key(t *testing.T) func(db *multitenancy.DB) error {
	t.Helper()
	return func(db *multitenancy.DB) error {
		groupID := uuid.New()
		if err := db.Exec(`INSERT INTO "group" (id, name, description, role, iam_identifier) VALUES (?, 'admin', 'd', 'r', ?)`, groupID, groupID.String()).Error; err != nil {
			return err
		}
		kcID := uuid.New()
		if err := db.Exec(
			`INSERT INTO key_configurations (created_at, updated_at, id, name, admin_group_id, creator_id) VALUES (now(), now(), ?, 'kc-key', ?, 'u')`,
			kcID, groupID,
		).Error; err != nil {
			return err
		}
		keyID := uuid.New()
		if err := db.Exec(
			`INSERT INTO keys (created_at, updated_at, id, key_configuration_id, name, key_type, algorithm, provider, region, state)
			 VALUES (now(), now(), ?, ?, 'k', 'BYOK', 'AES256', 'p', 'r', 'ENABLED')`,
			keyID, kcID,
		).Error; err != nil {
			return err
		}
		return db.Exec(
			`INSERT INTO workflows (created_at, updated_at, id, state, initiator_id, artifact_type, artifact_id, action_type)
			 VALUES (now(), now(), gen_random_uuid(), 'INITIAL', 'u', 'KEY', ?, 'DELETE')`,
			keyID,
		).Error
	}
}

func setupDataMigration0005SystemUnlinkSwitch(t *testing.T) func(db *multitenancy.DB) error {
	t.Helper()
	return func(db *multitenancy.DB) error {
		groupID := uuid.New()
		if err := db.Exec(`INSERT INTO "group" (id, name, description, role, iam_identifier) VALUES (?, 'admin', 'd', 'r', ?)`, groupID, groupID.String()).Error; err != nil {
			return err
		}
		kcID := uuid.New()
		if err := db.Exec(
			`INSERT INTO key_configurations (created_at, updated_at, id, name, admin_group_id, creator_id) VALUES (now(), now(), ?, 'kc-sys', ?, 'u')`,
			kcID, groupID,
		).Error; err != nil {
			return err
		}
		sysID := uuid.New()
		if err := db.Exec(
			`INSERT INTO systems (id, identifier, region, type, status, key_configuration_id) VALUES (?, 'sys-1', 'r', 'SYSTEM', 'CONNECTED', ?)`,
			sysID, kcID,
		).Error; err != nil {
			return err
		}
		if err := db.Exec(
			`INSERT INTO workflows (created_at, updated_at, id, state, initiator_id, artifact_type, artifact_id, action_type)
			 VALUES (now(), now(), gen_random_uuid(), 'INITIAL', 'u', 'SYSTEM', ?, 'UNLINK')`,
			sysID,
		).Error; err != nil {
			return err
		}
		// SWITCH workflow
		return db.Exec(
			`INSERT INTO workflows (created_at, updated_at, id, state, initiator_id, artifact_type, artifact_id, action_type)
			 VALUES (now(), now(), gen_random_uuid(), 'INITIAL', 'u', 'SYSTEM', ?, 'SWITCH')`,
			sysID,
		).Error
	}
}

func setupDataMigration0005SystemLink(t *testing.T) func(db *multitenancy.DB) error {
	t.Helper()
	return func(db *multitenancy.DB) error {
		groupID := uuid.New()
		if err := db.Exec(`INSERT INTO "group" (id, name, description, role, iam_identifier) VALUES (?, 'admin', 'd', 'r', ?)`, groupID, groupID.String()).Error; err != nil {
			return err
		}
		kcID := uuid.New()
		if err := db.Exec(
			`INSERT INTO key_configurations (created_at, updated_at, id, name, admin_group_id, creator_id) VALUES (now(), now(), ?, 'kc-link', ?, 'u')`,
			kcID, groupID,
		).Error; err != nil {
			return err
		}
		sysID := uuid.New()
		if err := db.Exec(`INSERT INTO systems (id, identifier, region, type, status) VALUES (?, 'sys-link', 'r', 'SYSTEM', 'CONNECTED')`, sysID).Error; err != nil {
			return err
		}
		return db.Exec(
			`INSERT INTO workflows (created_at, updated_at, id, state, initiator_id, artifact_type, artifact_id, action_type, parameters)
			 VALUES (now(), now(), gen_random_uuid(), 'INITIAL', 'u', 'SYSTEM', ?, 'LINK', ?)`,
			sysID,
			kcID.String(),
		).Error
	}
}

func setupDataMigration0005Down(t *testing.T) func(db *multitenancy.DB) error {
	t.Helper()
	return func(db *multitenancy.DB) error {
		groupID := uuid.New()
		if err := db.Exec(`INSERT INTO "group" (id, name, description, role, iam_identifier) VALUES (?, 'admin', 'd', 'r', ?)`, groupID, groupID.String()).Error; err != nil {
			return err
		}
		kcID := uuid.New()
		if err := db.Exec(
			`INSERT INTO key_configurations (created_at, updated_at, id, name, admin_group_id, creator_id) VALUES (now(), now(), ?, 'kc-down', ?, 'u')`,
			kcID, groupID,
		).Error; err != nil {
			return err
		}
		wfID := uuid.New()
		if err := db.Exec(
			`INSERT INTO workflows (created_at, updated_at, id, state, initiator_id, artifact_type, artifact_id, action_type)
			 VALUES (now(), now(), ?, 'INITIAL', 'u', 'KEY_CONFIGURATION', ?, 'DELETE')`,
			wfID, kcID,
		).Error; err != nil {
			return err
		}
		return db.Exec(
			`INSERT INTO workflow_key_configurations (id, workflow_id, key_configuration_id) VALUES (gen_random_uuid(), ?, ?)`,
			wfID,
			kcID,
		).Error
	}
}

func assertWorkflowKeyConfigCount(
	want int,
	msg string,
) func(t *testing.T) func(db *multitenancy.DB) error {
	return func(t *testing.T) func(db *multitenancy.DB) error {
		t.Helper()
		return func(db *multitenancy.DB) error {
			var count int
			err := db.Raw(`SELECT COUNT(*) FROM workflow_key_configurations`).Scan(&count).Error
			assert.NoError(t, err)
			assert.Equal(t, want, count, msg)
			return nil
		}
	}
}

func setupDataMigration0009Tags(t *testing.T) func(db *multitenancy.DB) error {
	t.Helper()
	return func(db *multitenancy.DB) error {
		return db.Exec(
			`INSERT INTO tags (id, "values") VALUES (?, '["EU","PROD"]'::jsonb)`,
			uuid.New(),
		).Error
	}
}

func assertDataMigration0009Tags(t *testing.T) func(db *multitenancy.DB) error {
	t.Helper()
	return func(db *multitenancy.DB) error {
		var count int
		err := db.Raw(`
			SELECT COUNT(*) FROM resource_labels
			WHERE resource_type = 'KEY_CONFIG' AND key = 'system.tag'
		`).Scan(&count).Error
		assert.NoError(t, err)
		assert.Equal(
			t,
			2,
			count,
			"each element of the JSONB array must become a separate resource_labels row",
		)
		return nil
	}
}

func setupDataMigration0009KeyLabels(t *testing.T) func(db *multitenancy.DB) error {
	t.Helper()
	return func(db *multitenancy.DB) error {
		groupID := uuid.New()
		if err := db.Exec(
			`INSERT INTO "group" (id, name, description, role, iam_identifier) VALUES (?, 'g', 'd', 'r', ?)`,
			groupID, groupID.String(),
		).Error; err != nil {
			return err
		}

		kcID := uuid.New()
		if err := db.Exec(
			`INSERT INTO key_configurations (created_at, updated_at, id, name, admin_group_id, creator_id)
			 VALUES (now(), now(), ?, 'kc', ?, 'u')`,
			kcID, groupID,
		).Error; err != nil {
			return err
		}

		keyID := uuid.New()
		if err := db.Exec(
			`INSERT INTO keys (created_at, updated_at, id, key_configuration_id, name, key_type, algorithm, provider, region, state)
			 VALUES (now(), now(), ?, ?, 'k', 'BYOK', 'AES256', 'p', 'r', 'ENABLED')`,
			keyID, kcID,
		).Error; err != nil {
			return err
		}

		return db.Exec(
			`INSERT INTO key_labels (id, resource_id, key, value, created_at, updated_at)
			 VALUES (gen_random_uuid(), ?, 'env', 'prod', now(), now())`,
			keyID,
		).Error
	}
}

func assertDataMigration0009KeyLabels(t *testing.T) func(db *multitenancy.DB) error {
	t.Helper()
	return func(db *multitenancy.DB) error {
		var count int
		err := db.Raw(`
			SELECT COUNT(*) FROM resource_labels
			WHERE resource_type = 'KEY' AND key = 'env' AND value = 'prod'
		`).Scan(&count).Error
		assert.NoError(t, err)
		assert.Equal(
			t,
			1,
			count,
			"key_labels row must be copied to resource_labels with resource_type='KEY'",
		)
		return nil
	}
}

//nolint:gocognit,cyclop
func TestDataMigrations(t *testing.T) {
	cryptoCerts := []config.CryptoCert{
		{
			Name: "eu-1",
			Subject: config.CryptoCertSubject{
				Locality:           []string{"Locality"},
				OrganizationalUnit: []string{"OU1", "OU2"},
				Organization:       []string{"Org"},
				Country:            []string{"Country"},
				CommonNamePrefix:   "test_",
			},
			RootCA: "https://example.com/root.crt",
		},
		{
			Name: "us-1",
			Subject: config.CryptoCertSubject{
				Locality:           []string{"Locality"},
				OrganizationalUnit: []string{"OU1", "OU2"},
				Organization:       []string{"Org"},
				Country:            []string{"Country"},
				CommonNamePrefix:   "test_",
			},
			RootCA: "https://example.com/root.crt",
		},
	}
	tests := []struct {
		name            string
		target          db.MigrationTarget
		version         int64
		schemaVersion   *int64
		assertMigration func(t *testing.T) func(db *multitenancy.DB) error
		setupData       func(t *testing.T) func(db *multitenancy.DB) error
		downgrade       bool
		sequential      bool
	}{
		{
			name:          "Should skip data migration if workflow approvers column does not exists",
			target:        db.TenantTarget,
			version:       1,
			schemaVersion: new(int64(9)),
		},
		{
			name:            "Should migrate up workflow approvers to workflow_approver_groups table",
			target:          db.TenantTarget,
			version:         1,
			schemaVersion:   new(int64(10)),
			setupData:       setupDataMigration0001,
			assertMigration: assertDataMigration0001,
		},
		{
			name:          "Should migrate down 0001",
			target:        db.TenantTarget,
			version:       1,
			schemaVersion: new(int64(10)),
			downgrade:     true,
		},
		{
			name:          "Should skip data migration 00002 if tenant_configs table does not exist",
			target:        db.TenantTarget,
			version:       2,
			schemaVersion: new(int64(0)),
		},
		{
			name:            "Should clamp out-of-bounds workflow config values",
			target:          db.TenantTarget,
			version:         2,
			schemaVersion:   new(int64(18)),
			setupData:       setupDataMigration0002,
			assertMigration: assertDataMigration0002,
		},
		{
			name:            "Should repair keystore config shape into nested roleManagementConfig",
			target:          db.TenantTarget,
			version:         3,
			schemaVersion:   new(int64(20)),
			setupData:       setupDataMigration0003,
			assertMigration: assertDataMigration0003,
		},
		{
			name:            "Should flatten tenant_configs legacy blobs into typed flat rows",
			target:          db.TenantTarget,
			version:         4,
			schemaVersion:   new(int64(20)),
			setupData:       setupDataMigration0004,
			assertMigration: assertDataMigration0004,
		},
		{
			name:          "Should migrate down 00002",
			target:        db.TenantTarget,
			version:       2,
			schemaVersion: new(int64(18)),
			downgrade:     true,
		},
		{
			name:          "Should clamp out-of-bounds max_expiry_period_days on flat schema",
			target:        db.TenantTarget,
			version:       2,
			schemaVersion: new(int64(26)),
			setupData: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()
				return func(db *multitenancy.DB) error {
					return db.Exec(`
						INSERT INTO tenant_configs ("key", value, "type") VALUES
							('max_expiry_period_days', '0', 'workflow')
					`).Error
				}
			},
			assertMigration: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()
				return func(db *multitenancy.DB) error {
					var value string
					err := db.Raw(
						`SELECT value FROM tenant_configs WHERE "type" = 'workflow' AND "key" = 'max_expiry_period_days'`,
					).Scan(&value).Error
					assert.NoError(t, err)
					assert.Equal(
						t,
						"7",
						value,
						"zero value must be clamped to MaxAllowedExpiryPeriodDays",
					)
					return nil
				}
			},
		},
		{
			name:            "Should migrate down repair keystore config shape",
			target:          db.TenantTarget,
			version:         3,
			schemaVersion:   new(int64(20)),
			downgrade:       true,
			setupData:       setupDataMigration0003Down,
			assertMigration: assertDataMigration0003Down,
		},
		{
			name:            "Should migrate down flatten tenant_configs",
			target:          db.TenantTarget,
			version:         4,
			schemaVersion:   new(int64(20)),
			downgrade:       true,
			setupData:       setupDataMigration0004Down,
			assertMigration: assertDataMigration0004Down,
		},
		{
			name:          "Should flatten default_keystore sub-blob rows into hierarchical flat rows",
			target:        db.TenantTarget,
			version:       5,
			schemaVersion: new(int64(20)),
			setupData: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()
				return func(db *multitenancy.DB) error {
					return db.Exec(`
						INSERT INTO tenant_configs ("key", value_text, "type") VALUES
							('locality_id',
							 'loc-role',
							 'default_keystore'),
							('common_name',
							 'cn-role',
							 'default_keystore'),
							('management_access_data',
							 '{"paramA":"val-a","paramB":"val-b"}',
							 'default_keystore'),
							('key_management_config',
							 '{"localityId":"loc-key","commonName":"cn-key","accessData":{"paramC":"val-c"}}',
							 'default_keystore'),
							('crypto_access_data',
							 '{"landscape-a":{"subject":"/CN=cert","accessData":{"paramD":"val-d"}}}',
							 'default_keystore'),
							('supported_regions',
							 '[{"name":"region-name-a","technicalName":"region-a"}]',
							 'default_keystore')
					`).Error
				}
			},
			assertMigration: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()
				return func(db *multitenancy.DB) error {
					type row struct {
						Key   string `gorm:"column:key"`
						Value string `gorm:"column:value_text"`
					}
					var rows []row
					err := db.Raw(
						`SELECT "key", value_text FROM tenant_configs WHERE "type" = 'default_keystore'`,
					).Scan(&rows).Error
					assert.NoError(t, err)

					byKey := make(map[string]string, len(rows))
					for _, r := range rows {
						byKey[r.Key] = r.Value
					}

					assert.Equal(t, "loc-role", byKey["role_mgmt/locality_id"])
					assert.Equal(t, "cn-role", byKey["role_mgmt/common_name"])
					assert.Equal(t, "val-a", byKey["role_mgmt/access_data/paramA"])
					assert.Equal(t, "val-b", byKey["role_mgmt/access_data/paramB"])
					assert.Equal(t, "loc-key", byKey["key_mgmt/locality_id"])
					assert.Equal(t, "cn-key", byKey["key_mgmt/common_name"])
					assert.Equal(t, "val-c", byKey["key_mgmt/access_data/paramC"])
					assert.Equal(t, "/CN=cert", byKey["crypto/landscape-a/subject"])
					assert.Equal(t, "val-d", byKey["crypto/landscape-a/access_data/paramD"])
					assert.Equal(t, "region-name-a", byKey["supported_region/region-a/name"])

					return nil
				}
			},
		},
		{
			// Regression: crypto_access_data stored as JSON null must not cause
			// "cannot call jsonb_each_text on a non-object" (SQLSTATE 22023).
			name:          "Should not error when crypto_access_data is JSON null",
			target:        db.TenantTarget,
			version:       5,
			schemaVersion: new(int64(20)),
			setupData: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()
				return func(db *multitenancy.DB) error {
					return db.Exec(`
						INSERT INTO tenant_configs ("key", value_text, "type") VALUES
							('locality_id',           'loc-1',                                    'default_keystore'),
							('common_name',           'cn-1',                                     'default_keystore'),
							('management_access_data','{"roleArn":"role-arn-1"}',                 'default_keystore'),
							('key_management_config', '{"accessData":null,"commonName":"","localityId":""}', 'default_keystore'),
							('crypto_access_data',    'null',                                     'default_keystore'),
							('supported_regions',     '[{"name":"Region A","technicalName":"region-a"}]', 'default_keystore')
					`).Error
				}
			},
			assertMigration: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()
				return func(db *multitenancy.DB) error {
					type row struct {
						Key   string `gorm:"column:key"`
						Value string `gorm:"column:value_text"`
					}
					var rows []row
					err := db.Raw(`SELECT "key", value_text FROM tenant_configs WHERE "type" = 'default_keystore'`).
						Scan(&rows).
						Error
					assert.NoError(t, err)
					byKey := make(map[string]string, len(rows))
					for _, r := range rows {
						byKey[r.Key] = r.Value
					}
					assert.Equal(t, "loc-1", byKey["role_mgmt/locality_id"])
					assert.Equal(t, "cn-1", byKey["role_mgmt/common_name"])
					assert.Equal(t, "role-arn-1", byKey["role_mgmt/access_data/roleArn"])
					assert.Equal(t, "Region A", byKey["supported_region/region-a/name"])
					for k := range byKey {
						assert.NotContains(
							t,
							k,
							"crypto/",
							"null crypto_access_data must produce no crypto/ rows",
						)
					}
					return nil
				}
			},
		},
		{
			name:          "Should not error when management_access_data is JSON null",
			target:        db.TenantTarget,
			version:       5,
			schemaVersion: new(int64(20)),
			setupData: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()
				return func(db *multitenancy.DB) error {
					return db.Exec(`
						INSERT INTO tenant_configs ("key", value_text, "type") VALUES
							('locality_id',           'loc-1',                                         'default_keystore'),
							('common_name',           'cn-1',                                          'default_keystore'),
							('management_access_data','null',                                          'default_keystore'),
							('key_management_config', '{"accessData":null,"commonName":"","localityId":""}', 'default_keystore'),
							('crypto_access_data',    'null',                                          'default_keystore'),
							('supported_regions',     '[{"name":"Region A","technicalName":"region-a"}]', 'default_keystore')
					`).Error
				}
			},
			assertMigration: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()
				return func(db *multitenancy.DB) error {
					type row struct {
						Key   string `gorm:"column:key"`
						Value string `gorm:"column:value_text"`
					}
					var rows []row
					err := db.Raw(`SELECT "key", value_text FROM tenant_configs WHERE "type" = 'default_keystore'`).
						Scan(&rows).
						Error
					assert.NoError(t, err)
					byKey := make(map[string]string, len(rows))
					for _, r := range rows {
						byKey[r.Key] = r.Value
					}
					assert.Equal(t, "loc-1", byKey["role_mgmt/locality_id"])
					assert.Equal(t, "Region A", byKey["supported_region/region-a/name"])
					for k := range byKey {
						assert.NotContains(
							t,
							k,
							"role_mgmt/access_data/",
							"null management_access_data must produce no role_mgmt/access_data/ rows",
						)
					}
					return nil
				}
			},
		},
		{
			name:          "Should not error when key_management_config accessData is JSON null",
			target:        db.TenantTarget,
			version:       5,
			schemaVersion: new(int64(20)),
			setupData: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()
				return func(db *multitenancy.DB) error {
					return db.Exec(`
						INSERT INTO tenant_configs ("key", value_text, "type") VALUES
							('locality_id',           'loc-1',                                         'default_keystore'),
							('common_name',           'cn-1',                                          'default_keystore'),
							('management_access_data','{"roleArn":"role-arn-1"}',                      'default_keystore'),
							('key_management_config', '{"accessData":null,"commonName":"cn-key","localityId":"loc-key"}', 'default_keystore'),
							('crypto_access_data',    'null',                                          'default_keystore'),
							('supported_regions',     '[{"name":"Region A","technicalName":"region-a"}]', 'default_keystore')
					`).Error
				}
			},
			assertMigration: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()
				return func(db *multitenancy.DB) error {
					type row struct {
						Key   string `gorm:"column:key"`
						Value string `gorm:"column:value_text"`
					}
					var rows []row
					err := db.Raw(`SELECT "key", value_text FROM tenant_configs WHERE "type" = 'default_keystore'`).
						Scan(&rows).
						Error
					assert.NoError(t, err)
					byKey := make(map[string]string, len(rows))
					for _, r := range rows {
						byKey[r.Key] = r.Value
					}
					assert.Equal(t, "loc-key", byKey["key_mgmt/locality_id"])
					assert.Equal(t, "cn-key", byKey["key_mgmt/common_name"])
					for k := range byKey {
						assert.NotContains(
							t,
							k,
							"key_mgmt/access_data/",
							"null key_management_config.accessData must produce no key_mgmt/access_data/ rows",
						)
					}
					return nil
				}
			},
		},
		{
			name:          "Should not error when crypto entry accessData is JSON null",
			target:        db.TenantTarget,
			version:       5,
			schemaVersion: new(int64(20)),
			setupData: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()
				return func(db *multitenancy.DB) error {
					return db.Exec(`
						INSERT INTO tenant_configs ("key", value_text, "type") VALUES
							('locality_id',           'loc-1',                                         'default_keystore'),
							('common_name',           'cn-1',                                          'default_keystore'),
							('management_access_data','{"roleArn":"role-arn-1"}',                      'default_keystore'),
							('key_management_config', '{"accessData":null,"commonName":"","localityId":""}', 'default_keystore'),
							('crypto_access_data',    '{"landscape-a":{"subject":"/CN=cert","accessData":null}}', 'default_keystore'),
							('supported_regions',     '[{"name":"Region A","technicalName":"region-a"}]', 'default_keystore')
					`).Error
				}
			},
			assertMigration: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()
				return func(db *multitenancy.DB) error {
					type row struct {
						Key   string `gorm:"column:key"`
						Value string `gorm:"column:value_text"`
					}
					var rows []row
					err := db.Raw(`SELECT "key", value_text FROM tenant_configs WHERE "type" = 'default_keystore'`).
						Scan(&rows).
						Error
					assert.NoError(t, err)
					byKey := make(map[string]string, len(rows))
					for _, r := range rows {
						byKey[r.Key] = r.Value
					}
					assert.Equal(t, "/CN=cert", byKey["crypto/landscape-a/subject"])
					for k := range byKey {
						assert.NotContains(
							t,
							k,
							"crypto/landscape-a/access_data/",
							"null crypto accessData must produce no access_data/ rows",
						)
					}
					return nil
				}
			},
		},
		{
			name:          "Should migrate down flatten default_keystore sub-blobs",
			target:        db.TenantTarget,
			version:       5,
			schemaVersion: new(int64(20)),
			downgrade:     true,
			setupData: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()
				return func(db *multitenancy.DB) error {
					return db.Exec(`
						INSERT INTO tenant_configs ("key", value_text, "type") VALUES
							('role_mgmt/locality_id', 'loc-role', 'default_keystore'),
							('key_mgmt/locality_id',  'loc-key',  'default_keystore')
					`).Error
				}
			},
			assertMigration: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()
				return func(db *multitenancy.DB) error {
					var count int
					err := db.Raw(`
						SELECT COUNT(*) FROM tenant_configs
						WHERE "type" = 'default_keystore'
						  AND (   "key" LIKE 'role_mgmt/%'
						       OR "key" LIKE 'key_mgmt/%'
						       OR "key" LIKE 'crypto/%'
						       OR "key" LIKE 'supported_region/%')
					`).Scan(&count).Error
					assert.NoError(t, err)
					assert.Equal(t, 0, count, "down migration must remove hierarchical flat rows")
					return nil
				}
			},
		},
		{
			name:          "Should replace certificate subject with value region for proper subject",
			target:        db.TenantTarget,
			version:       6,
			schemaVersion: new(int64(20)),
			sequential:    true, // setupData calls t.Chdir, which cannot run in parallel
			setupData: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()
				t.Chdir(t.TempDir())

				certBytes, err := yaml.Marshal(cryptoCerts)
				require.NoError(t, err)

				cfg := &config.Config{
					CryptoLayer: config.CryptoLayer{
						CertX509Trusts: commoncfg.SourceRef{
							Source: commoncfg.EmbeddedSourceValue,
							Value:  string(certBytes),
						},
					},
					Certificates: config.Certificates{
						ValidityDays: config.MinCertificateValidityDays,
					},
					KeystorePool: config.KeystorePool{
						SupportedRegions: []config.Region{
							{
								Name:          "test",
								TechnicalName: "test",
							},
						},
						DefaultRegion: "test",
					},
				}

				data, err := yaml.Marshal(cfg)
				require.NoError(t, err)
				require.NoError(t, os.WriteFile("config.yaml", data, 0o600))

				keyAccessData := model.KeyAccessData{
					// certificateSubject == region: placeholder that must be replaced.
					"eu-1": cmkapi.KeyAccessDetailsRegion{
						CertificateSubject: new("eu-1"),
						IsEditable:         new(false),
					},
					// certificateSubject != region: already set, must be left untouched.
					"us-1": cmkapi.KeyAccessDetailsRegion{
						CertificateSubject: new("valid-cert-subject"),
						IsEditable:         new(true),
					},
				}
				seed, err := json.Marshal(keyAccessData)
				require.NoError(t, err)

				//nolint:dupword
				return func(db *multitenancy.DB) error {
					return db.Exec(`
						INSERT INTO keys
							(created_at, updated_at, id, key_configuration_id, name,
							 key_type, algorithm, provider, region, crypto_access_data)
						VALUES (now(), now(), gen_random_uuid(), gen_random_uuid(), ?, 'HYOK', 'AES256', 'noop', 'eu-1', ?::jsonb)
					`, "k1", string(seed)).Error
				}
			},
			assertMigration: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()

				return func(db *multitenancy.DB) error {
					var tenantID string
					if err := db.Raw(
						`SELECT id FROM public.tenants WHERE schema_name = current_schema()`,
					).Scan(&tenantID).Error; err != nil {
						return err
					}
					wantSubject := model.NewClientCertificate(
						cryptoCerts[0],
						tenantID,
					).Subject.String()

					var raw []byte
					if err := db.Raw(`SELECT crypto_access_data FROM keys WHERE name = 'k1'`).Scan(&raw).Error; err != nil {
						return err
					}

					var res model.KeyAccessData
					require.NoError(t, json.Unmarshal(raw, &res))

					// Region key unchanged; nested certificateSubject replaced.
					eu, ok := res["eu-1"]
					require.True(t, ok, "eu-1 entry must still exist")
					require.NotNil(t, eu.CertificateSubject)
					assert.Equal(t, wantSubject, *eu.CertificateSubject,
						"placeholder subject (== region) must be replaced with the cert subject")
					require.NotNil(t, eu.IsEditable)
					assert.False(t, *eu.IsEditable, "other fields must be preserved")

					// us-1's subject differed from the region, so it stays untouched.
					us, ok := res["us-1"]
					require.True(t, ok, "us-1 entry must still exist")
					require.NotNil(t, us.CertificateSubject)
					assert.Equal(t, "valid-cert-subject", *us.CertificateSubject,
						"entries whose subject != region must be left untouched")

					return nil
				}
			},
		},
		{
			name:          "Should rename workflow config keys to new names",
			target:        db.TenantTarget,
			version:       7,
			schemaVersion: new(int64(26)),
			setupData: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()
				return func(db *multitenancy.DB) error {
					return db.Exec(`
						INSERT INTO tenant_configs ("key", value, "type") VALUES
							('minimum_approvals',          '2',  'workflow'),
							('max_approvals',              '5',  'workflow'),
							('min_retention_period_days',  '7',  'workflow'),
							('max_retention_period_days',  '30', 'workflow'),
							('default_expiry_period_days', '7',  'workflow'),
							('max_expiry_period_days',     '7',  'workflow')
					`).Error
				}
			},
			assertMigration: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()
				return func(db *multitenancy.DB) error {
					type row struct {
						Key   string `gorm:"column:key"`
						Value string `gorm:"column:value"`
					}
					var rows []row
					err := db.Raw(
						`SELECT "key", value FROM tenant_configs WHERE "type" = 'workflow' ORDER BY "key"`,
					).Scan(&rows).Error
					assert.NoError(t, err)

					byKey := make(map[string]string, len(rows))
					for _, r := range rows {
						byKey[r.Key] = r.Value
					}

					// Old keys must be gone.
					assert.NotContains(t, byKey, "minimum_approvals")
					assert.NotContains(t, byKey, "max_approvals")
					assert.NotContains(t, byKey, "min_retention_period_days")
					assert.NotContains(t, byKey, "max_retention_period_days")
					assert.NotContains(t, byKey, "default_expiry_period_days")
					assert.NotContains(t, byKey, "max_expiry_period_days")

					// New keys must exist with the original values.
					assert.Equal(t, "2", byKey["required_approvals"])
					assert.Equal(
						t,
						"2",
						byKey["min_allowed_approvals"],
						"min_allowed_approvals copied from minimum_approvals",
					)
					assert.Equal(t, "5", byKey["max_allowed_approvals"])
					assert.Equal(t, "7", byKey["min_allowed_retention_period_days"])
					assert.Equal(t, "30", byKey["max_allowed_retention_period_days"])
					assert.Equal(t, "7", byKey["expiry_period_days"])
					assert.Equal(t, "7", byKey["max_allowed_expiry_period_days"])

					return nil
				}
			},
		},
		{
			name:          "Should set defaults for zero-value keys after rename",
			target:        db.TenantTarget,
			version:       7,
			schemaVersion: new(int64(26)),
			setupData: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()
				return func(db *multitenancy.DB) error {
					return db.Exec(`
						INSERT INTO tenant_configs ("key", value, "type") VALUES
							('minimum_approvals',          '2',  'workflow'),
							('max_approvals',              '0',  'workflow'),
							('min_retention_period_days',  '0',  'workflow'),
							('max_retention_period_days',  '0',  'workflow'),
							('default_expiry_period_days', '0',  'workflow'),
							('max_expiry_period_days',     '1',  'workflow')
					`).Error
				}
			},
			assertMigration: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()
				return func(db *multitenancy.DB) error {
					type row struct {
						Key   string `gorm:"column:key"`
						Value string `gorm:"column:value"`
					}
					var rows []row
					err := db.Raw(
						`SELECT "key", value FROM tenant_configs WHERE "type" = 'workflow' ORDER BY "key"`,
					).Scan(&rows).Error
					assert.NoError(t, err)

					byKey := make(map[string]string, len(rows))
					for _, r := range rows {
						byKey[r.Key] = r.Value
					}

					assert.Equal(t, "2", byKey["required_approvals"])
					assert.Equal(t, "2", byKey["min_allowed_approvals"])
					assert.Equal(t, "5", byKey["max_allowed_approvals"])
					assert.Equal(t, "30", byKey["retention_period_days"])
					assert.Equal(t, "7", byKey["min_allowed_retention_period_days"])
					assert.Equal(t, "30", byKey["max_allowed_retention_period_days"])
					assert.Equal(t, "7", byKey["expiry_period_days"])
					assert.Equal(t, "1", byKey["max_allowed_expiry_period_days"])

					return nil
				}
			},
		},
		{
			name:          "Should create missing workflow config keys with defaults",
			target:        db.TenantTarget,
			version:       7,
			schemaVersion: new(int64(26)),
			assertMigration: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()
				return func(db *multitenancy.DB) error {
					type row struct {
						Key   string `gorm:"column:key"`
						Value string `gorm:"column:value"`
					}
					var rows []row
					err := db.Raw(
						`SELECT "key", value FROM tenant_configs WHERE "type" = 'workflow' ORDER BY "key"`,
					).Scan(&rows).Error
					assert.NoError(t, err)

					byKey := make(map[string]string, len(rows))
					for _, r := range rows {
						byKey[r.Key] = r.Value
					}

					assert.Equal(t, "2", byKey["required_approvals"])
					assert.Equal(t, "2", byKey["min_allowed_approvals"])
					assert.Equal(t, "5", byKey["max_allowed_approvals"])
					assert.Equal(t, "30", byKey["retention_period_days"])
					assert.Equal(t, "7", byKey["min_allowed_retention_period_days"])
					assert.Equal(t, "30", byKey["max_allowed_retention_period_days"])
					assert.Equal(t, "7", byKey["expiry_period_days"])
					assert.Equal(t, "7", byKey["max_allowed_expiry_period_days"])

					return nil
				}
			},
		},
		{
			name:          "Should clamp max_expiry_period_days='0' during rename",
			target:        db.TenantTarget,
			version:       7,
			schemaVersion: new(int64(26)),
			setupData: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()
				return func(db *multitenancy.DB) error {
					return db.Exec(`
						INSERT INTO tenant_configs ("key", value, "type") VALUES
							('max_expiry_period_days', '0', 'workflow')
					`).Error
				}
			},
			assertMigration: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()
				return func(db *multitenancy.DB) error {
					type row struct {
						Key   string `gorm:"column:key"`
						Value string `gorm:"column:value"`
					}
					var rows []row
					err := db.Raw(
						`SELECT "key", value FROM tenant_configs WHERE "type" = 'workflow' ORDER BY "key"`,
					).Scan(&rows).Error
					assert.NoError(t, err)

					byKey := make(map[string]string, len(rows))
					for _, r := range rows {
						byKey[r.Key] = r.Value
					}

					// Old key gone; new key present with clamped value.
					assert.NotContains(
						t,
						byKey,
						"max_expiry_period_days",
						"old key must be renamed away",
					)
					assert.Equal(t, "7", byKey["max_allowed_expiry_period_days"],
						"zero value must be clamped to MaxAllowedExpiryPeriodDays")
					return nil
				}
			},
		},
		{
			name:          "Should clamp max_expiry_period_days above max during rename",
			target:        db.TenantTarget,
			version:       7,
			schemaVersion: new(int64(26)),
			setupData: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()
				return func(db *multitenancy.DB) error {
					return db.Exec(`
						INSERT INTO tenant_configs ("key", value, "type") VALUES
							('max_expiry_period_days', '8', 'workflow')
					`).Error
				}
			},
			assertMigration: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()
				return func(db *multitenancy.DB) error {
					var count int
					err := db.Raw(
						`SELECT COUNT(*) FROM tenant_configs WHERE "type" = 'workflow' AND "key" = 'max_expiry_period_days'`,
					).Scan(&count).Error
					assert.NoError(t, err)
					assert.Equal(t, 0, count, "old key must be renamed away")

					var value string
					err = db.Raw(
						`SELECT value FROM tenant_configs WHERE "type" = 'workflow' AND "key" = 'max_allowed_expiry_period_days'`,
					).Scan(&value).Error
					assert.NoError(t, err)
					assert.Equal(
						t,
						"7",
						value,
						"above-max value must be clamped to MaxAllowedExpiryPeriodDays on rename",
					)
					return nil
				}
			},
		},
		{
			name:          "Should clamp non-numeric max_expiry_period_days during rename",
			target:        db.TenantTarget,
			version:       7,
			schemaVersion: new(int64(26)),
			setupData: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()
				return func(db *multitenancy.DB) error {
					return db.Exec(`
						INSERT INTO tenant_configs ("key", value, "type") VALUES
							('max_expiry_period_days', 'abc', 'workflow')
					`).Error
				}
			},
			assertMigration: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()
				return func(db *multitenancy.DB) error {
					var count int
					err := db.Raw(
						`SELECT COUNT(*) FROM tenant_configs WHERE "type" = 'workflow' AND "key" = 'max_expiry_period_days'`,
					).Scan(&count).Error
					assert.NoError(t, err)
					assert.Equal(t, 0, count, "old key must be renamed away")

					var value string
					err = db.Raw(
						`SELECT value FROM tenant_configs WHERE "type" = 'workflow' AND "key" = 'max_allowed_expiry_period_days'`,
					).Scan(&value).Error
					assert.NoError(t, err)
					assert.Equal(
						t,
						"7",
						value,
						"non-numeric value must be clamped to MaxAllowedExpiryPeriodDays on rename",
					)
					return nil
				}
			},
		},
		{
			name:          "Should migrate down 00007 rename workflow config keys",
			target:        db.TenantTarget,
			version:       7,
			schemaVersion: new(int64(26)),
			downgrade:     true,
			setupData: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()
				return func(db *multitenancy.DB) error {
					// migration 7 already ran (setupVersion=version), so UPDATE
					// the rows it created rather than re-inserting them.
					return db.Exec(`
						INSERT INTO tenant_configs ("key", value, "type") VALUES
							('required_approvals',              '2',  'workflow'),
							('min_allowed_approvals',           '2',  'workflow'),
							('max_allowed_approvals',           '5',  'workflow'),
							('min_allowed_retention_period_days', '7',  'workflow'),
							('max_allowed_retention_period_days', '30', 'workflow'),
							('expiry_period_days',              '7',  'workflow'),
							('max_allowed_expiry_period_days',  '7',  'workflow')
						ON CONFLICT ("key", "type") DO UPDATE SET value = EXCLUDED.value
					`).Error
				}
			},
			assertMigration: func(t *testing.T) func(db *multitenancy.DB) error {
				t.Helper()
				return func(db *multitenancy.DB) error {
					type row struct {
						Key   string `gorm:"column:key"`
						Value string `gorm:"column:value"`
					}
					var rows []row
					err := db.Raw(
						`SELECT "key", value FROM tenant_configs WHERE "type" = 'workflow' ORDER BY "key"`,
					).Scan(&rows).Error
					assert.NoError(t, err)

					byKey := make(map[string]string, len(rows))
					for _, r := range rows {
						byKey[r.Key] = r.Value
					}

					// New keys must be gone.
					assert.NotContains(t, byKey, "required_approvals")
					assert.NotContains(t, byKey, "min_allowed_approvals")
					assert.NotContains(t, byKey, "max_allowed_approvals")
					assert.NotContains(t, byKey, "min_allowed_retention_period_days")
					assert.NotContains(t, byKey, "max_allowed_retention_period_days")
					assert.NotContains(t, byKey, "expiry_period_days")
					assert.NotContains(t, byKey, "max_allowed_expiry_period_days")

					// Old keys must be restored.
					assert.Equal(t, "2", byKey["minimum_approvals"])
					assert.Equal(t, "5", byKey["max_approvals"])
					assert.Equal(t, "7", byKey["min_retention_period_days"])
					assert.Equal(t, "30", byKey["max_retention_period_days"])
					assert.Equal(t, "7", byKey["default_expiry_period_days"])
					assert.Equal(t, "7", byKey["max_expiry_period_days"])

					return nil
				}
			},
		},
		{
			name:          "Should skip data migration 00008 if workflow_key_configurations table does not exist",
			target:        db.TenantTarget,
			version:       8,
			schemaVersion: new(int64(26)), // before schema 27 that creates the table
		},
		{
			name:          "Should populate workflow_key_configurations from KEY_CONFIGURATION workflows",
			target:        db.TenantTarget,
			version:       8,
			schemaVersion: new(int64(27)),
			setupData:     setupDataMigration0005KeyConfiguration,
			assertMigration: assertWorkflowKeyConfigCount(
				1,
				"one row must be inserted for the KEY_CONFIGURATION workflow",
			),
		},
		{
			name:          "Should populate workflow_key_configurations from KEY workflows",
			target:        db.TenantTarget,
			version:       8,
			schemaVersion: new(int64(27)),
			setupData:     setupDataMigration0005Key,
			assertMigration: assertWorkflowKeyConfigCount(
				1,
				"one row must be inserted for the KEY workflow",
			),
		},
		{
			name:          "Should populate workflow_key_configurations from SYSTEM UNLINK/SWITCH workflows with key_configuration_id",
			target:        db.TenantTarget,
			version:       8,
			schemaVersion: new(int64(27)),
			setupData:     setupDataMigration0005SystemUnlinkSwitch,
			// Each workflow gets one row (ON CONFLICT prevents duplicates even if SWITCH appears in both queries)
			assertMigration: assertWorkflowKeyConfigCount(
				2,
				"one row per SYSTEM UNLINK/SWITCH workflow",
			),
		},
		{
			name:          "Should populate workflow_key_configurations from SYSTEM LINK/SWITCH workflows with parameters uuid",
			target:        db.TenantTarget,
			version:       8,
			schemaVersion: new(int64(27)),
			setupData:     setupDataMigration0005SystemLink,
			assertMigration: assertWorkflowKeyConfigCount(
				1,
				"one row must be inserted for the SYSTEM LINK workflow",
			),
		},
		{
			name:          "Should migrate down 00008 — clears workflow_key_configurations rows",
			target:        db.TenantTarget,
			version:       8,
			schemaVersion: new(int64(27)),
			downgrade:     true,
			setupData:     setupDataMigration0005Down,
			assertMigration: assertWorkflowKeyConfigCount(
				0,
				"down migration must delete all workflow_key_configurations rows",
			),
		},
		{
			// resource_labels table (schema 00033) hasn't been created yet — migration must return nil without error.
			name:          "Should skip data migration 00009 if resource_labels table does not exist",
			target:        db.TenantTarget,
			version:       9,
			schemaVersion: new(int64(32)),
		},
		{
			name:            "Should copy tags JSONB array to resource_labels",
			target:          db.TenantTarget,
			version:         9,
			schemaVersion:   new(int64(33)),
			setupData:       setupDataMigration0009Tags,
			assertMigration: assertDataMigration0009Tags,
		},
		{
			name:            "Should copy key_labels rows to resource_labels",
			target:          db.TenantTarget,
			version:         9,
			schemaVersion:   new(int64(33)),
			setupData:       setupDataMigration0009KeyLabels,
			assertMigration: assertDataMigration0009KeyLabels,
		},
		{
			// downMigrateLabelsAndTags is intentionally a no-op — just verify it returns no error.
			name:          "Should migrate down 00009 — no-op",
			target:        db.TenantTarget,
			version:       9,
			schemaVersion: new(int64(33)),
			downgrade:     true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !tt.sequential {
				t.Parallel()
			}

			migration := db.Migration{
				Downgrade: tt.downgrade,
				Type:      db.DataMigration,
				Target:    tt.target,
			}

			var setupVersion int64
			if tt.downgrade {
				setupVersion = tt.version
			} else {
				setupVersion = tt.version - 1
			}

			dbCon, m, tenant := setupDataMigration(t, DataMigrationSetup{
				Target:        tt.target,
				SchemaVersion: tt.schemaVersion,
				Version:       setupVersion,
			})

			if tt.setupData != nil {
				err := dbCon.WithTenant(t.Context(), tenant, tt.setupData(t))
				require.NoError(t, err)
			}

			var migrateVersion int64
			if tt.downgrade {
				migrateVersion = tt.version - 1
			} else {
				migrateVersion = tt.version
			}

			_, err := m.MigrateTo(t.Context(), migration, migrateVersion)
			require.NoError(t, err)

			assertVersion(t, dbCon, migrateVersion, db.DataMigrationTable, tenant)
			if tt.assertMigration != nil {
				err := dbCon.WithTenant(t.Context(), tenant, tt.assertMigration(t))
				require.NoError(t, err)
			}
		})
	}
}

// TestRenameWorkflowConfigKeysUpFailsOnDBError verifies that data migration 7
// (up) propagates a DB error rather than silently succeeding.
func TestRenameWorkflowConfigKeysUpFailsOnDBError(t *testing.T) {
	t.Parallel()

	dbCon, m, tenant := setupDataMigration(t, DataMigrationSetup{
		Target:        db.TenantTarget,
		SchemaVersion: new(int64(26)),
		Version:       6,
	})

	// Drop tenant_configs so every SQL in the migration fails.
	err := dbCon.WithTenant(t.Context(), tenant, func(tx *multitenancy.DB) error {
		return tx.Exec(`DROP TABLE tenant_configs`).Error
	})
	require.NoError(t, err)

	_, err = m.MigrateTo(t.Context(), db.Migration{
		Type:   db.DataMigration,
		Target: db.TenantTarget,
	}, 7)
	assert.Error(t, err)
}

// TestRenameWorkflowConfigKeysIdempotent verifies that migration 7 is a no-op
// when all keys are already renamed.
func TestRenameWorkflowConfigKeysIdempotent(t *testing.T) {
	dbCon, m, tenant := setupDataMigration(t, DataMigrationSetup{
		Target:        db.TenantTarget,
		SchemaVersion: new(int64(26)),
		Version:       6,
	})

	// All keys already in post-migration state.
	err := dbCon.WithTenant(t.Context(), tenant, func(tx *multitenancy.DB) error {
		return tx.Exec(`
			INSERT INTO tenant_configs ("key", value, "type") VALUES
				('required_approvals',              '2',  'workflow'),
				('min_allowed_approvals',           '2',  'workflow'),
				('max_allowed_approvals',           '5',  'workflow'),
				('retention_period_days',           '30', 'workflow'),
				('min_allowed_retention_period_days', '7', 'workflow'),
				('max_allowed_retention_period_days', '30','workflow'),
				('expiry_period_days',              '7',  'workflow'),
				('max_allowed_expiry_period_days',  '7',  'workflow')
		`).Error
	})
	require.NoError(t, err)

	_, err = m.MigrateTo(t.Context(), db.Migration{
		Type:   db.DataMigration,
		Target: db.TenantTarget,
	}, 7)
	require.NoError(t, err, "migration must succeed when rows are already in post-migration state")

	// Values must be unchanged after the no-op run.
	err = dbCon.WithTenant(t.Context(), tenant, func(tx *multitenancy.DB) error {
		var value string
		err := tx.Raw(
			`SELECT value FROM tenant_configs WHERE "type" = 'workflow' AND "key" = 'max_allowed_expiry_period_days'`,
		).Scan(&value).Error
		assert.NoError(t, err)
		assert.Equal(t, "7", value, "idempotent run must leave existing valid values unchanged")
		return nil
	})
	require.NoError(t, err)
}

// TestFlattenBackfillFailsWhenSchemaMissing verifies the backfill errors (rather
// than no-ops) when run before the flatten schema, so goose retries it instead of
// marking it applied and skipping the backfill permanently.
func TestFlattenBackfillFailsWhenSchemaMissing(t *testing.T) {
	t.Parallel()

	dbCon, m, tenant := setupDataMigration(t, DataMigrationSetup{
		Target:        db.TenantTarget,
		SchemaVersion: new(int64(17)), // before flatten schema (00020)
		Version:       3,              // repair applied, flatten (4) pending
	})

	err := dbCon.WithTenant(t.Context(), tenant, func(db *multitenancy.DB) error {
		return db.Exec(
			`INSERT INTO tenant_configs ("key", value) VALUES
				('WORKFLOW_CONFIG', '{"Enabled":true,"MinimumApprovals":2,"RetentionPeriodDays":30,"DefaultExpiryPeriodDays":7,"MaxExpiryPeriodDays":14}')`,
		).Error
	})
	assert.NoError(t, err)

	_, err = m.MigrateTo(t.Context(), db.Migration{
		Type:   db.DataMigration,
		Target: db.TenantTarget,
	}, 4)
	assert.Error(t, err, "backfill must fail when the flatten schema is absent")

	// Version 4 must remain unapplied so it retries after the schema migration.
	assertVersion(t, dbCon, 3, db.DataMigrationTable, tenant)
}

// TestFlattenBackfillNoOpsWhenContracted verifies the backfill no-ops (rather
// than errors) when run after the cleanup contract (00024) has flattened the
// schema, so a tenant onboarded post-expand still records version 4.
func TestFlattenBackfillNoOpsWhenContracted(t *testing.T) {
	t.Parallel()

	dbCon, m, tenant := setupDataMigration(t, DataMigrationSetup{
		Target:        db.TenantTarget,
		SchemaVersion: new(int64(24)), // after the cleanup contract (00024)
		Version:       3,              // repair applied, flatten (4) pending
	})

	_, err := m.MigrateTo(t.Context(), db.Migration{
		Type:   db.DataMigration,
		Target: db.TenantTarget,
	}, 4)
	assert.NoError(t, err, "backfill must no-op when the schema is already flattened")

	assertVersion(t, dbCon, 4, db.DataMigrationTable, tenant)
}
