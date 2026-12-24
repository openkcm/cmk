package manager_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/openkcm/cmk/internal/manager"
	"github.com/openkcm/cmk/internal/repo/sql"
	"github.com/openkcm/cmk/internal/testutils"
	cmkcontext "github.com/openkcm/cmk/utils/context"
)

func SetupTagManager(t *testing.T) (*manager.TagManager, string) {
	t.Helper()

	db, tenants, _ := testutils.NewTestDB(t, testutils.TestDBConfig{})

	dbRepository := sql.NewRepository(db)
	resourceLabelManager := manager.NewResourceLabelManager(dbRepository)
	tagManager := manager.NewTagManager(resourceLabelManager)

	return tagManager, tenants[0]
}

// TestGetKeyConfigurationTags tests that GetTags returns all tag values for a key configuration.
func TestGetKeyConfigurationTags(t *testing.T) {
	t.Parallel()

	m, tenant := SetupTagManager(t)
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)

	id := uuid.New()
	require.NoError(t, m.SetTags(ctx, id, []string{"EU", "PROD"}))

	t.Run("Should get tags", func(t *testing.T) {
		tags, err := m.GetTags(ctx, id)
		assert.NoError(t, err)
		assert.ElementsMatch(t, []string{"EU", "PROD"}, tags)
	})

	t.Run("Should return empty for non-existing resource", func(t *testing.T) {
		tags, err := m.GetTags(ctx, uuid.New())
		assert.NoError(t, err)
		assert.Empty(t, tags)
	})
}

func TestCreateTags(t *testing.T) {
	t.Parallel()

	m, tenant := SetupTagManager(t)
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)

	t.Run("Should set tags", func(t *testing.T) {
		id := uuid.New()
		tags := []string{"tag1", "tag2"}
		require.NoError(t, m.SetTags(ctx, id, tags))

		retrieved, err := m.GetTags(ctx, id)
		require.NoError(t, err)
		assert.ElementsMatch(t, tags, retrieved)

		// Replace with new tags
		tags = []string{"tag3", "tag4"}
		require.NoError(t, m.SetTags(ctx, id, tags))

		retrieved, err = m.GetTags(ctx, id)
		require.NoError(t, err)
		assert.ElementsMatch(t, tags, retrieved)
	})

	t.Run("Should treat single empty string as delete", func(t *testing.T) {
		id := uuid.New()
		require.NoError(t, m.SetTags(ctx, id, []string{"some-tag"}))
		require.NoError(t, m.SetTags(ctx, id, []string{""}))

		tags, err := m.GetTags(ctx, id)
		require.NoError(t, err)
		assert.Empty(t, tags)
	})

	t.Run("Should skip empty string values in multi-element slice", func(t *testing.T) {
		id := uuid.New()
		require.NoError(t, m.SetTags(ctx, id, []string{"valid", "", "also-valid"}))

		tags, err := m.GetTags(ctx, id)
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{"valid", "also-valid"}, tags)
	})
}

func TestDeleteTags(t *testing.T) {
	t.Parallel()

	m, tenant := SetupTagManager(t)
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)

	t.Run("Should delete all tags", func(t *testing.T) {
		id := uuid.New()
		require.NoError(t, m.SetTags(ctx, id, []string{"X", "Y"}))
		require.NoError(t, m.DeleteTags(ctx, id))

		tags, err := m.GetTags(ctx, id)
		require.NoError(t, err)
		assert.Empty(t, tags)
	})

	t.Run("Should be no-op on non-existing resource", func(t *testing.T) {
		assert.NoError(t, m.DeleteTags(ctx, uuid.New()))
	})
}
