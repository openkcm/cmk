package manager_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/openkcm/cmk/internal/manager"
	"github.com/openkcm/cmk/internal/model"
	"github.com/openkcm/cmk/internal/repo"
	"github.com/openkcm/cmk/internal/repo/sql"
	"github.com/openkcm/cmk/internal/testutils"
	cmkcontext "github.com/openkcm/cmk/utils/context"
)

func setupResourceLabelManager(t *testing.T) (*manager.ResourceLabelManager, repo.Repo, string) {
	t.Helper()

	db, tenants, _ := testutils.NewTestDB(t, testutils.TestDBConfig{})
	r := sql.NewRepository(db)

	return manager.NewResourceLabelManager(r), r, tenants[0]
}

func TestResourceLabel_GetLabels(t *testing.T) {
	m, r, tenant := setupResourceLabelManager(t)
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)

	resourceID := uuid.New()

	label1 := &model.ResourceLabel{ID: uuid.New(), ResourceType: model.ResourceTypeKey, ResourceID: resourceID, Key: "env", Value: "prod"}
	label2 := &model.ResourceLabel{ID: uuid.New(), ResourceType: model.ResourceTypeKey, ResourceID: resourceID, Key: "region", Value: "eu-west-1"}
	// system tag — must be excluded from GetLabels results
	tag := &model.ResourceLabel{ID: uuid.New(), ResourceType: model.ResourceTypeKey, ResourceID: resourceID, Key: model.SystemTagKey, Value: "mytag"}
	// different resource — must not appear
	other := &model.ResourceLabel{ID: uuid.New(), ResourceType: model.ResourceTypeKey, ResourceID: uuid.New(), Key: "other", Value: "val"}

	testutils.CreateTestEntities(ctx, t, r, label1, label2, tag, other)

	t.Run("returns labels excluding system tags", func(t *testing.T) {
		labels, count, err := m.GetLabels(ctx, model.ResourceTypeKey, resourceID, repo.Pagination{Count: true})
		require.NoError(t, err)
		assert.Len(t, labels, 2)
		assert.Equal(t, 2, count)

		keys := make(map[string]string)
		for _, l := range labels {
			keys[l.Key] = l.Value
			assert.NotEqual(t, model.SystemTagKey, l.Key)
		}
		assert.Equal(t, "prod", keys["env"])
		assert.Equal(t, "eu-west-1", keys["region"])
	})

	t.Run("empty for unknown resource", func(t *testing.T) {
		labels, count, err := m.GetLabels(ctx, model.ResourceTypeKey, uuid.New(), repo.Pagination{Count: true})
		require.NoError(t, err)
		assert.Empty(t, labels)
		assert.Equal(t, 0, count)
	})

	t.Run("filters by resource type", func(t *testing.T) {
		labels, _, err := m.GetLabels(ctx, model.ResourceTypeKeyConfig, resourceID, repo.Pagination{})
		require.NoError(t, err)
		assert.Empty(t, labels)
	})

	t.Run("supports pagination", func(t *testing.T) {
		labels, _, err := m.GetLabels(ctx, model.ResourceTypeKey, resourceID, repo.Pagination{Top: 1, Skip: 0})
		require.NoError(t, err)
		assert.Len(t, labels, 1)
	})
}

func TestResourceLabel_CreateOrUpdateLabels(t *testing.T) {
	m, _, tenant := setupResourceLabelManager(t)
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)

	t.Run("creates new labels", func(t *testing.T) {
		resourceID := uuid.New()
		labels := []*model.ResourceLabel{
			{Key: "env", Value: "staging"},
			{Key: "owner", Value: "team-a"},
		}
		require.NoError(t, m.CreateOrUpdateLabels(ctx, model.ResourceTypeKey, resourceID, labels))

		got, _, err := m.GetLabels(ctx, model.ResourceTypeKey, resourceID, repo.Pagination{})
		require.NoError(t, err)
		assert.Len(t, got, 2)
	})

	t.Run("updates value of existing label", func(t *testing.T) {
		resourceID := uuid.New()
		require.NoError(t, m.CreateOrUpdateLabels(ctx, model.ResourceTypeKey, resourceID,
			[]*model.ResourceLabel{{Key: "env", Value: "staging"}}))

		require.NoError(t, m.CreateOrUpdateLabels(ctx, model.ResourceTypeKey, resourceID,
			[]*model.ResourceLabel{{Key: "env", Value: "production"}}))

		got, _, err := m.GetLabels(ctx, model.ResourceTypeKey, resourceID, repo.Pagination{})
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, "production", got[0].Value)
	})

	t.Run("no duplicate when same key+value sent twice", func(t *testing.T) {
		resourceID := uuid.New()
		require.NoError(t, m.CreateOrUpdateLabels(ctx, model.ResourceTypeKey, resourceID,
			[]*model.ResourceLabel{{Key: "k", Value: "v"}}))
		require.NoError(t, m.CreateOrUpdateLabels(ctx, model.ResourceTypeKey, resourceID,
			[]*model.ResourceLabel{{Key: "k", Value: "v"}}))

		got, count, err := m.GetLabels(ctx, model.ResourceTypeKey, resourceID, repo.Pagination{Count: true})
		require.NoError(t, err)
		assert.Equal(t, 1, count)
		assert.Len(t, got, 1)
	})

	t.Run("empty slice is a no-op", func(t *testing.T) {
		require.NoError(t, m.CreateOrUpdateLabels(ctx, model.ResourceTypeKey, uuid.New(), nil))
	})

	t.Run("rejects empty key", func(t *testing.T) {
		err := m.CreateOrUpdateLabels(ctx, model.ResourceTypeKey, uuid.New(),
			[]*model.ResourceLabel{{Key: "", Value: "v"}})
		assert.ErrorIs(t, err, manager.ErrEmptyInputLabelDB)
	})

	t.Run("rejects system.tag key", func(t *testing.T) {
		err := m.CreateOrUpdateLabels(ctx, model.ResourceTypeKey, uuid.New(),
			[]*model.ResourceLabel{{Key: model.SystemTagKey, Value: "v"}})
		assert.ErrorIs(t, err, manager.ErrSystemTagKeyForbidden)
	})
}

func TestResourceLabel_DeleteLabel(t *testing.T) {
	m, r, tenant := setupResourceLabelManager(t)
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)

	resourceID := uuid.New()
	testutils.CreateTestEntities(ctx, t, r,
		&model.ResourceLabel{ID: uuid.New(), ResourceType: model.ResourceTypeKey, ResourceID: resourceID, Key: "env", Value: "prod"},
		&model.ResourceLabel{ID: uuid.New(), ResourceType: model.ResourceTypeKey, ResourceID: resourceID, Key: "region", Value: "eu-west-1"},
	)

	t.Run("deletes by key", func(t *testing.T) {
		deleted, err := m.DeleteLabel(ctx, model.ResourceTypeKey, resourceID, "env")
		require.NoError(t, err)
		assert.True(t, deleted)

		labels, _, _ := m.GetLabels(ctx, model.ResourceTypeKey, resourceID, repo.Pagination{})
		assert.Len(t, labels, 1)
		assert.Equal(t, "region", labels[0].Key)
	})

	t.Run("returns false for non-existent key", func(t *testing.T) {
		deleted, err := m.DeleteLabel(ctx, model.ResourceTypeKey, resourceID, "nonexistent")
		require.NoError(t, err)
		assert.False(t, deleted)
	})

	t.Run("does not delete label from different resource", func(t *testing.T) {
		deleted, err := m.DeleteLabel(ctx, model.ResourceTypeKey, uuid.New(), "region")
		require.NoError(t, err)
		assert.False(t, deleted)
	})
}

func TestResourceLabel_Tags(t *testing.T) {
	m, r, tenant := setupResourceLabelManager(t)
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)

	resourceID := uuid.New()

	testutils.CreateTestEntities(ctx, t, r,
		&model.ResourceLabel{ID: uuid.New(), ResourceType: model.ResourceTypeKeyConfig, ResourceID: resourceID, Key: model.SystemTagKey, Value: "EU"},
		&model.ResourceLabel{ID: uuid.New(), ResourceType: model.ResourceTypeKeyConfig, ResourceID: resourceID, Key: model.SystemTagKey, Value: "TEST"},
		// regular label — must not appear as a tag
		&model.ResourceLabel{ID: uuid.New(), ResourceType: model.ResourceTypeKeyConfig, ResourceID: resourceID, Key: "env", Value: "prod"},
	)

	t.Run("GetTags returns only system tags", func(t *testing.T) {
		tags, err := m.GetTags(ctx, model.ResourceTypeKeyConfig, resourceID)
		require.NoError(t, err)
		assert.Len(t, tags, 2)
		assert.ElementsMatch(t, []string{"EU", "TEST"}, tags)
	})

	t.Run("GetTags empty for unknown resource", func(t *testing.T) {
		tags, err := m.GetTags(ctx, model.ResourceTypeKeyConfig, uuid.New())
		require.NoError(t, err)
		assert.Empty(t, tags)
	})

	t.Run("SetTags replaces existing set", func(t *testing.T) {
		newID := uuid.New()
		require.NoError(t, m.SetTags(ctx, model.ResourceTypeKeyConfig, newID, []string{"A", "B"}))
		require.NoError(t, m.SetTags(ctx, model.ResourceTypeKeyConfig, newID, []string{"C"}))

		tags, err := m.GetTags(ctx, model.ResourceTypeKeyConfig, newID)
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{"C"}, tags)
	})

	t.Run("SetTags skips empty strings in slice", func(t *testing.T) {
		newID := uuid.New()
		require.NoError(t, m.SetTags(ctx, model.ResourceTypeKeyConfig, newID, []string{"X", "", "Y"}))

		tags, err := m.GetTags(ctx, model.ResourceTypeKeyConfig, newID)
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{"X", "Y"}, tags)
	})

	t.Run("SetTags single-empty-string deletes all", func(t *testing.T) {
		newID := uuid.New()
		require.NoError(t, m.SetTags(ctx, model.ResourceTypeKeyConfig, newID, []string{"A"}))
		require.NoError(t, m.SetTags(ctx, model.ResourceTypeKeyConfig, newID, []string{""}))

		tags, err := m.GetTags(ctx, model.ResourceTypeKeyConfig, newID)
		require.NoError(t, err)
		assert.Empty(t, tags)
	})

	t.Run("DeleteTags removes all tags", func(t *testing.T) {
		require.NoError(t, m.DeleteTags(ctx, model.ResourceTypeKeyConfig, resourceID))

		tags, err := m.GetTags(ctx, model.ResourceTypeKeyConfig, resourceID)
		require.NoError(t, err)
		assert.Empty(t, tags)

		// Regular labels unaffected
		labels, _, _ := m.GetLabels(ctx, model.ResourceTypeKeyConfig, resourceID, repo.Pagination{})
		assert.Len(t, labels, 1)
	})
}

func TestResourceLabel_DeleteAllLabels(t *testing.T) {
	m, r, tenant := setupResourceLabelManager(t)
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)

	resourceID := uuid.New()

	testutils.CreateTestEntities(ctx, t, r,
		&model.ResourceLabel{ID: uuid.New(), ResourceType: model.ResourceTypeKey, ResourceID: resourceID, Key: "env", Value: "prod"},
		&model.ResourceLabel{ID: uuid.New(), ResourceType: model.ResourceTypeKey, ResourceID: resourceID, Key: model.SystemTagKey, Value: "mytag"},
	)

	t.Run("removes labels and tags together", func(t *testing.T) {
		require.NoError(t, m.DeleteAllLabels(ctx, model.ResourceTypeKey, resourceID))

		labels, lc, _ := m.GetLabels(ctx, model.ResourceTypeKey, resourceID, repo.Pagination{Count: true})
		assert.Empty(t, labels)
		assert.Equal(t, 0, lc)

		tags, _ := m.GetTags(ctx, model.ResourceTypeKey, resourceID)
		assert.Empty(t, tags)
	})

	t.Run("no-op for resource with no labels", func(t *testing.T) {
		require.NoError(t, m.DeleteAllLabels(ctx, model.ResourceTypeKey, uuid.New()))
	})
}
