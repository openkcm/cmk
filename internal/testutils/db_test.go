package testutils_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/openkcm/cmk/internal/model"
	"github.com/openkcm/cmk/internal/testutils"
)

// TestRelatedModel represents a model for testing preload functionality
func TestSetupTestDB(t *testing.T) {
	db, _, _ := testutils.NewTestDB(t, testutils.TestDBConfig{})
	assert.NotNil(t, db)

	sqlDB, err := db.DB.DB()
	assert.NoError(t, err)
	assert.NoError(t, sqlDB.Ping())

	assert.True(t, db.Migrator().HasTable(&model.Tenant{}))
}

func TestClonedDatabasesAreReady(t *testing.T) {
	_, _, first := testutils.NewTestDB(t, testutils.TestDBConfig{})
	secondDB, _, second := testutils.NewTestDB(t, testutils.TestDBConfig{})
	require.NotEqual(t, first.Name, second.Name)

	pool, err := secondDB.DB.DB()
	require.NoError(t, err)
	require.NoError(t, pool.PingContext(t.Context()))
}
