package testutils

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/openkcm/common-sdk/pkg/commoncfg"
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	stdsql "database/sql"

	"github.com/openkcm/cmk/internal/authz"
	"github.com/openkcm/cmk/internal/config"
	"github.com/openkcm/cmk/internal/constants"
	"github.com/openkcm/cmk/internal/db"
	"github.com/openkcm/cmk/internal/db/dsn"
	"github.com/openkcm/cmk/internal/model"
	"github.com/openkcm/cmk/internal/multitenancy"
	"github.com/openkcm/cmk/internal/repo"
	"github.com/openkcm/cmk/internal/repo/sql"
	cmkcontext "github.com/openkcm/cmk/utils/context"
)

const (
	TestTenant = "test"
)

var TestModelName = "test_models"

// TestModel represents a model for testing Migration and CRUD operations
type TestModel struct {
	ID          uuid.UUID `gorm:"type:uuid;primaryKey"`
	Name        string    `gorm:"type:varchar(255);unique"`
	Description string
	Data        json.RawMessage `gorm:"type:jsonb"`
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

func (TestModel) TableResourceType() authz.RepoResourceType {
	return RepoResourceTypeTest
}

func (TestModel) TableName() string {
	return TestModelName
}

func (TestModel) IsSharedModel() bool {
	return false
}

func (m TestModel) CheckAuthz(ctx context.Context,
	authzHandler *authz.Handler[authz.RepoResourceType, authz.RepoAction],
	action authz.RepoAction,
) (bool, error) {
	return authz.CheckAuthz(ctx, authzHandler, m.TableResourceType(), action)
}

func CreateCtxWithTenant(tenant string) context.Context {
	return context.WithValue(context.Background(), cmkcontext.TenantKey, tenant)
}

func WithTenantID(ctx context.Context, db *multitenancy.DB, tenantID string, fn func(tx *multitenancy.DB) error) error {
	var existingTenant model.Tenant

	err := db.Where(repo.IDField+" = ?", tenantID).First(&existingTenant).Error
	if err != nil {
		return fmt.Errorf("tenant with ID %s not found: %w", tenantID, err)
	}

	return db.WithTenant(ctx, existingTenant.SchemaName, fn)
}

func CreateTestEntities(ctx context.Context, tb testing.TB, r repo.Repo, entities ...repo.Resource) {
	tb.Helper()

	for _, e := range entities {
		err := r.Create(ctx, e)
		assert.NoError(tb, err)
	}
}

func DeleteTestEntities(ctx context.Context, tb testing.TB, r repo.Repo, entities ...repo.Resource) {
	tb.Helper()

	for _, e := range entities {
		_, err := r.Delete(ctx, e, *repo.NewQuery())
		assert.NoError(tb, err)
	}
}

// RunTestQuery runs a query in the database with the specified tenant context
func RunTestQuery(db *multitenancy.DB, tenant string, queries ...string) {
	for _, query := range queries {
		_ = WithTenantID(CreateCtxWithTenant(tenant), db, tenant, func(tx *multitenancy.DB) error {
			return tx.Exec(query).Error
		})
	}
}

var TestDB = config.Database{
	Host: commoncfg.SourceRef{
		Source: commoncfg.EmbeddedSourceValue,
		Value:  "localhost",
	},
	User: commoncfg.SourceRef{
		Source: commoncfg.EmbeddedSourceValue,
		Value:  "postgres",
	},
	Secret: commoncfg.SourceRef{
		Source: commoncfg.EmbeddedSourceValue,
		Value:  "secret",
	},
	Name: "cmk",
	Port: "5433",
	Parameters: config.DBParameters{
		SSL: config.DBSSL{
			Mode: "disable",
		},
	},
}

type TestDBConfigOpt func(*TestDBConfig)

type templateKey struct {
	generateTenants int
	withOrbital     bool
}

var (
	oncePostgres sync.Once
	baseDBCfg    config.Database
	adminSQLDB   *stdsql.DB
	templateMu   sync.Mutex
	templateDBs  map[templateKey]string
)

func initDB(tb testing.TB, baseCfg config.Database) {
	tb.Helper()

	StartPostgresSQL(tb, &baseCfg)
	baseDBCfg = baseCfg

	dsnStr, err := dsn.FromDBConfig(baseDBCfg)
	require.NoError(tb, err)

	pool, err := stdsql.Open(constants.DBDriver, dsnStr)
	require.NoError(tb, err)
	adminSQLDB = pool
	templateDBs = make(map[templateKey]string)
}

func createTemplateDB(tb testing.TB, key templateKey) string {
	tb.Helper()

	tplName := uniqueName("tpl")
	// DDL identifiers cannot be parameterized; uniqueName("tpl") produces only letters, digits, and underscores.
	_, err := adminSQLDB.ExecContext(tb.Context(), "CREATE DATABASE "+tplName) // NOSONAR
	require.NoError(tb, err)

	tplCfg := baseDBCfg
	tplCfg.Name = tplName

	waitForTestDB(tb, tplCfg)
	tplCon, err := db.StartDBConnection(tb.Context(), tplCfg, nil, nil)
	require.NoError(tb, err)

	migrator, err := db.NewMigrator(sql.NewRepository(tplCon), &config.Config{Database: tplCfg})
	require.NoError(tb, err)

	_, err = migrator.MigrateToLatest(tb.Context(), db.Migration{
		Type:   db.SchemaMigration,
		Target: db.SharedTarget,
	})
	require.NoError(tb, err)

	created := make([]*model.Tenant, 0, key.generateTenants+1)
	for i := range key.generateTenants {
		schema := processNameForDB(fmt.Sprintf("tenant%d", i))
		tenant := NewTenant(func(t *model.Tenant) {
			t.SchemaName = schema
			t.DomainURL = schema + ".example.com"
			t.ID = schema
			t.OwnerID = schema + "-owner-id"
		})
		seedDBTenant(tb, tplCon, tenant)
		created = append(created, tenant)
	}

	if key.withOrbital {
		tenant := NewTenant(func(t *model.Tenant) {
			t.SchemaName = "orbital"
			t.DomainURL = "orbital.example.com"
			t.ID = "orbital"
			t.OwnerID = "orbital-owner-id"
		})
		seedDBTenant(tb, tplCon, tenant)
		created = append(created, tenant)
	}

	for _, tenant := range created {
		_, err = migrator.MigrateTenantToLatest(tb.Context(), tenant)
		require.NoError(tb, err)
	}

	// Close all connections to the template DB so Postgres allows CREATE DATABASE ... TEMPLATE.
	sqlDB, err := tplCon.DB.DB()
	require.NoError(tb, err)
	require.NoError(tb, sqlDB.Close())

	return tplName
}

func newTestDBFromTemplate(
	tb testing.TB,
	cfg *TestDBConfig,
) (*multitenancy.DB, []string, config.Database) {
	tb.Helper()

	key := templateKey{
		generateTenants: cfg.generateTenants,
		withOrbital:     cfg.WithOrbital,
	}

	dbName := uniqueName(tb.Name())

	templateMu.Lock()
	tplName, ok := templateDBs[key]
	if !ok {
		tplName = createTemplateDB(tb, key)
		templateDBs[key] = tplName
	}
	// DDL identifiers cannot be parameterized; both names come from uniqueName (letters, digits, and underscores only).
	_, err := adminSQLDB.ExecContext( // NOSONAR
		tb.Context(),
		fmt.Sprintf("CREATE DATABASE %s TEMPLATE %s;", dbName, tplName),
	)
	templateMu.Unlock()
	require.NoError(tb, err)

	cfg.dbCon = baseDBCfg
	cfg.dbCon.Name = dbName

	waitForTestDB(tb, cfg.dbCon)
	con, err := db.StartDBConnection(context.Background(), cfg.dbCon, nil, nil)
	require.NoError(tb, err)

	tb.Cleanup(func() {
		sqlDB, _ := con.DB.DB()
		_ = sqlDB.Close()
		_, _ = adminSQLDB.Exec("DROP DATABASE IF EXISTS " + dbName + " WITH (FORCE);")
	})

	limitConnPool(tb, con)

	tenantIDs := make([]string, 0, cfg.generateTenants)
	for i := range cfg.generateTenants {
		tenantIDs = append(tenantIDs, processNameForDB(fmt.Sprintf("tenant%d", i)))
	}

	if cfg.TenantRole != "" && len(tenantIDs) > 0 {
		require.NoError(tb, con.Model(&model.Tenant{}).Where("id IN ?", tenantIDs).Update("role", cfg.TenantRole).Error)
	}

	if cfg.Logger != nil {
		con = con.Session(&gorm.Session{Logger: cfg.Logger})
	}

	return con, tenantIDs, cfg.dbCon
}

func canUseTemplateDB(cfg TestDBConfig) bool {
	return cfg.SharedVersion == nil && cfg.TenantVersion == nil && len(cfg.initTenants) == 0
}

// NewTestDB sets up a test database connection and creates tenants as needed.
// It returns a pointer to the multitenancy.DB instance, a slice of tenant IDs and it's config.
// By default, it uses TestDB configuration. Use opts to customize the setup.
// This function is intended for use in unit tests.
//
//nolint:funlen
func NewTestDB(tb testing.TB, cfg TestDBConfig, opts ...TestDBConfigOpt) (*multitenancy.DB, []string, config.Database) {
	tb.Helper()

	cfg.dbCon = TestDB

	_, filename, _, _ := runtime.Caller(0) //nolint: dogsled
	migrationPath := filepath.Join(filepath.Dir(filename), "../../migrations")

	cfg.dbCon.Migrator = config.Migrator{
		Shared: config.MigrationPath{
			Schema: filepath.Join(migrationPath, "/shared/schema"),
			Data:   filepath.Join(migrationPath, "/shared/data"),
		},
		Tenant: config.MigrationPath{
			Schema: filepath.Join(migrationPath, "/tenant/schema"),
			Data:   filepath.Join(migrationPath, "/tenant/data"),
		},
	}

	cfg.generateTenants = 1
	for _, o := range opts {
		o(&cfg)
	}

	oncePostgres.Do(func() {
		initDB(tb, cfg.dbCon)
	})

	if canUseTemplateDB(cfg) {
		return newTestDBFromTemplate(tb, &cfg)
	}

	cfg.dbCon = baseDBCfg
	cfg.CreateDatabase = true

	dbCon := newTestDBCon(tb, &cfg)

	migrator, err := db.NewMigrator(sql.NewRepository(dbCon), &config.Config{Database: cfg.dbCon})
	assert.NoError(tb, err)

	runMigration(tb, cfg, migrator, db.SharedTarget)

	if cfg.Logger != nil {
		dbCon = dbCon.Session(&gorm.Session{
			Logger: cfg.Logger,
		})
	}

	tenantIDs := make([]string, 0, max(cfg.generateTenants, len(cfg.initTenants)))
	created := make([]*model.Tenant, 0, max(cfg.generateTenants, len(cfg.initTenants))+1)

	// Return instance with only init tenants
	if len(cfg.initTenants) > 0 {
		for i := range cfg.initTenants {
			tenant := cfg.initTenants[i]
			CreateDBTenant(tb, dbCon, &tenant)
			tenantIDs = append(tenantIDs, tenant.ID)
			created = append(created, &tenant)
		}
		migrateTestTenants(tb, cfg, migrator, created)

		return dbCon, tenantIDs, cfg.dbCon
	}

	for i := range cfg.generateTenants {
		schema := processNameForDB(fmt.Sprintf("tenant%d", i))
		tenant := NewTenant(func(t *model.Tenant) {
			t.SchemaName = schema
			t.DomainURL = schema + ".example.com"
			t.ID = schema
			t.OwnerID = schema + "-owner-id"
			if cfg.TenantRole != "" {
				t.Role = cfg.TenantRole
			}
		})
		CreateDBTenant(tb, dbCon, tenant)
		tenantIDs = append(tenantIDs, tenant.ID)
		created = append(created, tenant)
	}

	if cfg.WithOrbital {
		schema := "orbital"
		tenant := NewTenant(func(t *model.Tenant) {
			t.SchemaName = schema
			t.DomainURL = schema + ".example.com"
			t.ID = schema
			t.OwnerID = schema + "-owner-id"
		})
		CreateDBTenant(tb, dbCon, tenant)
		created = append(created, tenant)
	}

	migrateTestTenants(tb, cfg, migrator, created)

	return dbCon, tenantIDs, cfg.dbCon
}

func migrateTestTenants(
	tb testing.TB,
	cfg TestDBConfig,
	migrator db.Migrator,
	tenants []*model.Tenant,
) {
	tb.Helper()

	if cfg.TenantVersion != nil {
		runMigration(tb, cfg, migrator, db.TenantTarget)
		return
	}

	for _, tenant := range tenants {
		_, err := migrator.MigrateTenantToLatest(tb.Context(), tenant)
		require.NoError(tb, err)
	}
}

func runMigration(
	tb testing.TB,
	cfg TestDBConfig,
	migrator db.Migrator,
	target db.MigrationTarget,
) {
	tb.Helper()

	req := db.Migration{
		Type: db.SchemaMigration,
	}
	switch target {
	case db.SharedTarget:
		req.Target = db.SharedTarget
	case db.TenantTarget:
		req.Target = db.TenantTarget
	default:
	}

	var version *int64
	switch target {
	case db.SharedTarget:
		version = cfg.SharedVersion
	case db.TenantTarget:
		version = cfg.TenantVersion
	default:
	}

	// Not set, migrate to latest
	if version == nil {
		_, err := migrator.MigrateToLatest(tb.Context(), req)
		require.NoError(tb, err)
		return
	}

	if *version != 0 {
		_, err := migrator.MigrateTo(tb.Context(), req, *version)
		require.NoError(tb, err)
	} else {
		return
	}
}

func seedDBTenant(tb testing.TB, dbCon *multitenancy.DB, tenant *model.Tenant) {
	tb.Helper()

	require.NoError(tb, dbCon.Create(&tenant).Error)

	quotedSchema := `"` + strings.ReplaceAll(tenant.SchemaName, `"`, `""`) + `"`
	require.NoError(tb, dbCon.Exec("CREATE SCHEMA IF NOT EXISTS "+quotedSchema).Error)
	require.NoError(tb, dbCon.Exec(
		fmt.Sprintf(
			`CREATE TABLE IF NOT EXISTS %s.%s (`+
				`id uuid PRIMARY KEY, name varchar(255) UNIQUE, description text, `+
				`data jsonb, created_at timestamptz, updated_at timestamptz)`,
			quotedSchema, TestModelName,
		),
	).Error)
}

func CreateDBTenant(
	tb testing.TB,
	dbCon *multitenancy.DB,
	tenant *model.Tenant,
) {
	tb.Helper()

	tb.Cleanup(func() {
		_ = dbCon.Exec(
			fmt.Sprintf("DELETE FROM %s WHERE schema_name = '%s';", model.Tenant{}.TableName(), tenant.SchemaName),
		)
		err := dbCon.OffboardTenant(context.Background(), tenant.SchemaName)
		assert.NoError(tb, err)
	})

	seedDBTenant(tb, dbCon, tenant)
}

// WithInitTenants creates the provided tenants on the DB
// No default tenants are generated on provided tenants
func WithInitTenants(tenants ...model.Tenant) TestDBConfigOpt {
	return func(c *TestDBConfig) {
		c.initTenants = tenants
		c.CreateDatabase = true
	}
}

// WithGenerateTenants creates count tenants on a separate database
func WithGenerateTenants(count int) TestDBConfigOpt {
	return func(c *TestDBConfig) {
		c.generateTenants = count
		c.CreateDatabase = true
		if count == 0 {
			c.TenantVersion = new(int64(0))
		}
	}
}

// WithTenantRole specifies the role for generated tenants
// If not set, defaults to ROLE_LIVE
func WithTenantRole(role model.TenantRole) TestDBConfigOpt {
	return func(c *TestDBConfig) {
		c.TenantRole = role
	}
}

type TestDBConfig struct {
	dbCon config.Database

	// Generate N tenants
	generateTenants int

	// This option should be used to create determinated tenants
	// If Generate Tenants is set to 0 and no InitTenants are provided, one is created
	initTenants []model.Tenant

	// WithOrbital creates an entry for an orbital tenant
	// This should only be used in tests where we want to access orbital table entries with the repo interface
	WithOrbital bool

	// If true create DB instance for test instead of tenant
	// This should be used whenever each test is testing either:
	// - Shared Tables
	// - Multiple Tenants
	CreateDatabase bool

	// Shared schema version to migrate up to
	// If it's nil migrate to latest version
	SharedVersion *int64

	// Tenant schema version to migrate up to
	// If it's nil migrate to latest version
	TenantVersion *int64

	// TenantRole specifies the role for generated tenants
	// If empty, defaults to ROLE_LIVE
	TenantRole model.TenantRole

	// GORM Logger
	Logger logger.Interface
}

const MaxPSQLSchemaName = 64

// tb.Name() returns following format TESTA/SUBTESTB
// Postgres does not support schemas with "/" character and has max len 63 char
func processNameForDB(n string) string {
	name := strings.ToLower(n)
	name = strings.ReplaceAll(name, "/", "_")

	name = regexp.MustCompile(`[^a-z0-9_]+`).ReplaceAllString(name, "")
	if len(name) >= MaxPSQLSchemaName {
		name = name[:MaxPSQLSchemaName-1]
	}

	return name
}

func waitForTestDB(tb testing.TB, cfg config.Database) {
	tb.Helper()

	dsnStr, err := dsn.FromDBConfig(cfg)
	require.NoError(tb, err)
	pool, err := stdsql.Open(constants.DBDriver, dsnStr)
	require.NoError(tb, err)
	defer pool.Close()

	require.EventuallyWithT(tb, func(t *assert.CollectT) {
		ctx, cancel := context.WithTimeout(tb.Context(), time.Second)
		defer cancel()
		assert.NoError(t, pool.PingContext(ctx))
	}, 3*time.Second, 100*time.Millisecond, "database %s did not become ready", cfg.Name)
}

// newTestDBCon opens a test connection, creating a separate database when requested.
func newTestDBCon(tb testing.TB, cfg *TestDBConfig) *multitenancy.DB {
	tb.Helper()

	if cfg.CreateDatabase {
		cfg.dbCon = NewIsolatedDB(tb, cfg.dbCon)
	}

	waitForTestDB(tb, cfg.dbCon)
	// Create new context so cleanup functions execute
	ctx := context.Background()

	con, err := db.StartDBConnection(
		ctx,
		cfg.dbCon,
		[]config.Database{},
		nil, // No tracing in tests
	)
	require.NoError(tb, err)

	tb.Cleanup(func() {
		sqlDB, _ := con.DB.DB()
		sqlDB.Close()
	})

	limitConnPool(tb, con)

	return con
}

const maxTestConnsPerPool = 8

// limitConnPool bounds the underlying database/sql pool of a test connection.
func limitConnPool(tb testing.TB, con *multitenancy.DB) {
	tb.Helper()

	require.NotNil(tb, con, "cannot limit pool on a nil connection")

	sqlDB, err := con.DB.DB()
	require.NoError(tb, err)

	sqlDB.SetMaxOpenConns(maxTestConnsPerPool)
	sqlDB.SetMaxIdleConns(maxTestConnsPerPool)
}

// NewIsolatedDB creates a new database on a postgres instance and returns it
//
// This is intended only for tests that call functions establishing DB connection
func NewIsolatedDB(tb testing.TB, cfg config.Database) config.Database {
	tb.Helper()

	waitForTestDB(tb, cfg)
	con, err := db.StartDBConnection(
		tb.Context(),
		cfg,
		[]config.Database{},
		nil, // No tracing in tests
	)

	require.NoError(tb, err)

	tb.Cleanup(func() {
		sqlDB, _ := con.DB.DB()
		sqlDB.Close()
	})

	limitConnPool(tb, con)

	// Database names must be unique within a container. Add a random suffix.
	name := uniqueName(tb.Name())

	// No need to t.CleanUp as it only throws error on db error
	err = con.Exec(fmt.Sprintf("DROP DATABASE IF EXISTS %s;", name)).Error
	assert.NoError(tb, err)
	err = con.Exec(fmt.Sprintf("CREATE DATABASE %s;", name)).Error
	assert.NoError(tb, err)

	cfg.Name = name

	return cfg
}

// uniqueName builds a unique database or schema name from a test name by
// appending a random suffix. The suffix is required because processNameForDB
// truncates to the Postgres identifier limit, so test names that share a long
// prefix (e.g. parallel subtests of the same test) would otherwise collide on a
// single schema and race on its goose_db_schema_version table.
func uniqueName(testName string) string {
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	base := processNameForDB(testName)

	// Reserve room for the "_" separator and the suffix within the limit.
	maxBase := MaxPSQLSchemaName - 1 - len(suffix) - 1
	if len(base) > maxBase {
		base = base[:maxBase]
	}

	return base + "_" + suffix
}

type migrator struct{}

func NewMigrator() db.Migrator {
	return &migrator{}
}

func (m *migrator) MigrateTenantToLatest(ctx context.Context, tenant *model.Tenant) ([]*goose.MigrationResult, error) {
	return nil, nil
}

//nolint:nilnil
func (m *migrator) MigrateToLatest(ctx context.Context, migration db.Migration) (db.MigrationResultMap, error) {
	return nil, nil
}

//nolint:nilnil
func (m *migrator) MigrateTo(
	ctx context.Context,
	migration db.Migration,
	version int64,
) (db.MigrationResultMap, error) {
	return nil, nil
}
