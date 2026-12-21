package manager_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/openkcm/cmk/internal/auditor"
	"github.com/openkcm/cmk/internal/config"
	"github.com/openkcm/cmk/internal/constants"
	"github.com/openkcm/cmk/internal/manager"
	"github.com/openkcm/cmk/internal/model"
	serviceapi "github.com/openkcm/cmk/internal/pluginregistry/service/api"
	"github.com/openkcm/cmk/internal/pluginregistry/service/api/keymanagement"
	"github.com/openkcm/cmk/internal/repo"
	repoMock "github.com/openkcm/cmk/internal/repo/mock"
	"github.com/openkcm/cmk/internal/repo/sql"
	"github.com/openkcm/cmk/internal/testutils"
)

type kvmParts struct {
	tenant              string
	repo                repo.Repo
	svcRegistry         serviceapi.Registry
	tenantConfigManager *manager.TenantConfigManager
	certManager         *manager.CertificateManager
	cmkAuditor          *auditor.Auditor
	keyConfigID         uuid.UUID
}

func (p kvmParts) manager(landscape *config.Landscape) *manager.KeyVersionManager {
	return manager.NewKeyVersionManager(
		p.repo, p.svcRegistry, p.tenantConfigManager, p.certManager, p.cmkAuditor, landscape,
	)
}

func setupKeyVersionManagerParts(t *testing.T) kvmParts {
	t.Helper()

	db, tenants, _ := testutils.NewTestDB(t, testutils.TestDBConfig{})
	tenant := tenants[0]

	ctx := testutils.CreateCtxWithTenant(tenant)
	r := sql.NewRepository(db)

	svcRegistry := testutils.NewTestPlugins()

	certManager := manager.NewCertificateManager(
		ctx, r, svcRegistry,
		&config.Config{
			Certificates: config.Certificates{ValidityDays: config.MinCertificateValidityDays},
		})
	tenantConfigManager := manager.NewTenantConfigManager(r, svcRegistry, nil, nil, nil, nil)
	cmkAuditor := &auditor.Auditor{}

	keyConfig := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {})
	testutils.CreateTestEntities(
		ctx,
		t,
		r,
		keyConfig,
		testutils.NewCertificate(func(c *model.Certificate) {
			c.Purpose = model.CertificatePurposeRoleManagement
			c.CommonName = testutils.TestDefaultKeystoreCommonName
		}),
		testutils.NewCertificate(func(c *model.Certificate) {
			c.Purpose = model.CertificatePurposeKeyManagement
			c.CommonName = testutils.TestDefaultKeystoreCommonName + "-key-mgmt"
		}),
	)

	return kvmParts{
		tenant:              tenant,
		repo:                r,
		svcRegistry:         svcRegistry,
		tenantConfigManager: tenantConfigManager,
		certManager:         certManager,
		cmkAuditor:          cmkAuditor,
		keyConfigID:         keyConfig.ID,
	}
}

func setupKeyVersionManager(t *testing.T, landscape *config.Landscape) (*manager.KeyVersionManager, repo.Repo, string, uuid.UUID) {
	t.Helper()

	parts := setupKeyVersionManagerParts(t)

	return parts.manager(landscape), parts.repo, parts.tenant, parts.keyConfigID
}

func TestKeyVersionManager_List(t *testing.T) {
	t.Parallel()

	kvm, r, tenant, keyConfigID := setupKeyVersionManager(t, nil)
	ctx := testutils.CreateCtxWithTenant(tenant)

	t.Run("Should list key versions", func(t *testing.T) {
		keyID := uuid.New()
		key := testutils.NewKey(func(k *model.Key) {
			k.ID = keyID
			k.KeyVersions = []model.KeyVersion{
				*testutils.NewKeyVersion(func(kv *model.KeyVersion) {
					kv.KeyID = keyID
					kv.NativeID = "version-1"
				}),
				*testutils.NewKeyVersion(func(kv *model.KeyVersion) {
					kv.KeyID = keyID
					kv.NativeID = "version-2"
				}),
			}
		})
		testutils.CreateTestEntities(ctx, t, r, key)

		pagination := repo.Pagination{
			Skip:  constants.DefaultSkip,
			Top:   constants.DefaultTop,
			Count: true,
		}
		result, _, err := kvm.GetKeyVersions(ctx, key.ID, pagination)

		assert.NoError(t, err)
		assert.NotNil(t, result)
		assert.Len(t, result, len(key.KeyVersions))
	})

	t.Run("Should use created_at as tie-breaker when rotated_at is identical", func(t *testing.T) {
		keyID := uuid.New()

		sharedRotationTime := time.Date(2024, 1, 15, 10, 30, 0, 0, time.UTC)

		key := testutils.NewKey(func(k *model.Key) {
			k.ID = keyID
			k.KeyConfigurationID = keyConfigID
		})
		testutils.CreateTestEntities(ctx, t, r, key)

		_, err := kvm.CreateVersion(ctx, keyID, "version-1", &sharedRotationTime)
		require.NoError(t, err)

		_, err = kvm.CreateVersion(ctx, keyID, "version-2", &sharedRotationTime)
		require.NoError(t, err)

		version3, err := kvm.CreateVersion(ctx, keyID, "version-3", &sharedRotationTime)
		require.NoError(t, err)

		latest, err := kvm.GetLatestVersion(ctx, keyID)
		require.NoError(t, err)
		assert.NotNil(t, latest)

		pagination := repo.Pagination{
			Skip:  0,
			Top:   10,
			Count: true,
		}
		allVersions, count, err := kvm.GetKeyVersions(ctx, keyID, pagination)
		require.NoError(t, err)
		assert.Equal(t, 3, count)
		assert.Len(t, allVersions, 3)

		assert.Equal(t, version3.ID, latest.ID, "Latest should be version3 (most recently created)")
		assert.Equal(t, "version-3", latest.NativeID)
		assert.Equal(t, "version-3", allVersions[0].NativeID)

		latest2, err := kvm.GetLatestVersion(ctx, keyID)
		require.NoError(t, err)
		assert.Equal(t, latest.ID, latest2.ID, "GetLatestVersion should be deterministic")

		allVersions2, _, err := kvm.GetKeyVersions(ctx, keyID, pagination)
		require.NoError(t, err)
		assert.Equal(t, allVersions[0].ID, allVersions2[0].ID, "GetKeyVersions ordering should be deterministic")
	})

	t.Run("Should handle concurrent version creation gracefully", func(t *testing.T) {
		keyID := uuid.New()
		key := testutils.NewKey(func(k *model.Key) {
			k.ID = keyID
			k.KeyConfigurationID = keyConfigID
		})
		testutils.CreateTestEntities(ctx, t, r, key)

		nativeID := "concurrent-test-version-1"
		rotationTime := time.Date(2024, 1, 15, 10, 30, 0, 0, time.UTC)

		version1, err := kvm.CreateVersion(ctx, keyID, nativeID, &rotationTime)
		require.NoError(t, err)
		assert.NotNil(t, version1)
		assert.Equal(t, nativeID, version1.NativeID)
		assert.Equal(t, keyID, version1.KeyID)

		version2, err := kvm.CreateVersion(ctx, keyID, nativeID, &rotationTime)
		assert.NoError(t, err, "Concurrent creation should not fail")
		assert.NotNil(t, version2)
		assert.Equal(t, nativeID, version2.NativeID)
		assert.Equal(t, keyID, version2.KeyID)

		assert.Equal(t, version1.ID, version2.ID, "Should return existing version on duplicate")

		allVersions, count, err := kvm.GetKeyVersions(ctx, keyID, repo.Pagination{
			Skip:  0,
			Top:   10,
			Count: true,
		})
		assert.NoError(t, err)
		assert.Equal(t, 1, count, "Should have only one version")
		assert.Len(t, allVersions, 1)
		assert.Equal(t, version1.ID, allVersions[0].ID)
	})
}

func TestUpdateVersions(t *testing.T) {
	t.Parallel()

	kvm, r, tenant, keyConfigID := setupKeyVersionManager(t, nil)
	ctx := testutils.CreateCtxWithTenant(tenant)

	t.Run("Should create multiple versions", func(t *testing.T) {
		keyID := uuid.New()
		key := testutils.NewKey(func(k *model.Key) {
			k.ID = keyID
			k.KeyConfigurationID = keyConfigID
		})
		testutils.CreateTestEntities(ctx, t, r, key)

		creationTime1 := time.Date(2024, 1, 10, 10, 0, 0, 0, time.UTC).UTC()
		creationTime2 := time.Date(2024, 1, 11, 10, 0, 0, 0, time.UTC).UTC()

		versions := []keymanagement.KeyVersion{
			{ID: "v1", CreationTime: &creationTime1},
			{ID: "v2", CreationTime: &creationTime2},
		}

		err := kvm.UpdateVersions(ctx, keyID, versions)
		require.NoError(t, err)

		allVersions, count, err := kvm.GetKeyVersions(ctx, keyID, repo.Pagination{
			Skip:  constants.DefaultSkip,
			Top:   constants.DefaultTop,
			Count: true,
		})
		require.NoError(t, err)
		assert.Equal(t, 2, count)
		assert.Len(t, allVersions, 2)

		assert.Equal(t, "v2", allVersions[0].NativeID)
		assert.Equal(t, "v1", allVersions[1].NativeID)
		assert.Equal(t, creationTime2, allVersions[0].RotatedAt.UTC())
		assert.Equal(t, creationTime1, allVersions[1].RotatedAt.UTC())
	})

	t.Run("Should update version if existing", func(t *testing.T) {
		keyID := uuid.New()
		key := testutils.NewKey(func(k *model.Key) {
			k.ID = keyID
			k.KeyConfigurationID = keyConfigID
		})
		testutils.CreateTestEntities(ctx, t, r, key)

		creationTime := time.Date(2024, 2, 1, 10, 0, 0, 0, time.UTC)
		versions := []keymanagement.KeyVersion{
			{ID: "v1", CreationTime: &creationTime},
		}

		err := kvm.UpdateVersions(ctx, keyID, versions)
		require.NoError(t, err)

		updatedTime := time.Date(2025, 2, 1, 10, 0, 0, 0, time.UTC)
		updatedVersions := []keymanagement.KeyVersion{
			{ID: "v1", CreationTime: &updatedTime},
		}

		err = kvm.UpdateVersions(ctx, keyID, updatedVersions)
		require.NoError(t, err)

		allVersions, count, err := kvm.GetKeyVersions(ctx, keyID, repo.Pagination{
			Skip:  constants.DefaultSkip,
			Top:   constants.DefaultTop,
			Count: true,
		})

		require.NoError(t, err)
		assert.Equal(t, 1, count)
		assert.Len(t, allVersions, 1)
		assert.Equal(t, "v1", allVersions[0].NativeID)
		assert.Equal(t, updatedTime, allVersions[0].RotatedAt.UTC())
	})

	t.Run("Should create version with current time if empty", func(t *testing.T) {
		keyID := uuid.New()
		key := testutils.NewKey(func(k *model.Key) {
			k.ID = keyID
			k.KeyConfigurationID = keyConfigID
		})
		testutils.CreateTestEntities(ctx, t, r, key)

		before := time.Now().UTC().Truncate(time.Microsecond)
		versions := []keymanagement.KeyVersion{
			{ID: "v1"},
		}

		err := kvm.UpdateVersions(ctx, keyID, versions)
		require.NoError(t, err)
		after := time.Now().UTC().Truncate(time.Microsecond)

		allVersions, count, err := kvm.GetKeyVersions(ctx, keyID, repo.Pagination{
			Skip:  constants.DefaultSkip,
			Top:   constants.DefaultTop,
			Count: true,
		})
		require.NoError(t, err)
		assert.Equal(t, 1, count)
		assert.Len(t, allVersions, 1)
		assert.Equal(t, "v1", allVersions[0].NativeID)
		assert.False(t, allVersions[0].RotatedAt.Before(before), "RotatedAt should be >= before")
		assert.False(t, allVersions[0].RotatedAt.After(after), "RotatedAt should be <= after")
	})
}

func seedVersions(t *testing.T, kvm *manager.KeyVersionManager, ctx context.Context, keyID uuid.UUID, n int) {
	t.Helper()

	base := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	versions := make([]keymanagement.KeyVersion, n)
	for i := range n {
		rotated := base.Add(time.Duration(i) * time.Hour)
		versions[i] = keymanagement.KeyVersion{ID: fmt.Sprintf("v%d", i), CreationTime: &rotated}
	}

	require.NoError(t, kvm.UpdateVersions(ctx, keyID, versions))
}

func nativeIDs(versions []*model.KeyVersion) []string {
	ids := make([]string, len(versions))
	for i, v := range versions {
		ids[i] = v.NativeID
	}
	return ids
}

func TestEnforceVersionLimit(t *testing.T) {
	const provider = "AWS"

	parts := setupKeyVersionManagerParts(t)
	ctx := testutils.CreateCtxWithTenant(parts.tenant)

	newKeyWithVersions := func(t *testing.T, kvm *manager.KeyVersionManager, n int) *model.Key {
		t.Helper()
		key := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = parts.keyConfigID
			k.Provider = provider
		})
		testutils.CreateTestEntities(ctx, t, parts.repo, key)
		seedVersions(t, kvm, ctx, key.ID, n)
		return key
	}

	countVersions := func(t *testing.T, kvm *manager.KeyVersionManager, keyID uuid.UUID) ([]*model.KeyVersion, int) {
		t.Helper()
		versions, count, err := kvm.GetKeyVersions(ctx, keyID, repo.Pagination{
			Skip: 0, Top: repo.DefaultLimit, Count: true,
		})
		require.NoError(t, err)
		return versions, count
	}

	t.Run("evicts oldest beyond the limit and keeps the most recent", func(t *testing.T) {
		kvm := parts.manager(&config.Landscape{ProviderMaxKeyVersions: map[string]int{provider: 3}})
		key := newKeyWithVersions(t, kvm, 5)

		require.NoError(t, kvm.EnforceVersionLimit(ctx, key))

		versions, count := countVersions(t, kvm, key.ID)
		assert.Equal(t, 3, count)
		assert.Equal(t, []string{"v4", "v3", "v2"}, nativeIDs(versions))
	})

	t.Run("unlimited retains all versions", func(t *testing.T) {
		kvm := parts.manager(&config.Landscape{ProviderMaxKeyVersions: map[string]int{provider: config.UnlimitedKeyVersions}})
		key := newKeyWithVersions(t, kvm, 7)

		require.NoError(t, kvm.EnforceVersionLimit(ctx, key))

		_, count := countVersions(t, kvm, key.ID)
		assert.Equal(t, 7, count)
	})

	t.Run("unconfigured provider uses the built-in default limit", func(t *testing.T) {
		kvm := parts.manager(&config.Landscape{ProviderMaxKeyVersions: map[string]int{"GCP": 2}})
		key := newKeyWithVersions(t, kvm, config.DefaultMaxKeyVersions+2)

		require.NoError(t, kvm.EnforceVersionLimit(ctx, key))

		_, count := countVersions(t, kvm, key.ID)
		assert.Equal(t, config.DefaultMaxKeyVersions, count)
	})

	t.Run("landscape default is used when provider not in provider map", func(t *testing.T) {
		customDefault := 3
		kvm := parts.manager(&config.Landscape{DefaultMaxKeyVersions: &customDefault})
		key := newKeyWithVersions(t, kvm, 5)

		require.NoError(t, kvm.EnforceVersionLimit(ctx, key))

		_, count := countVersions(t, kvm, key.ID)
		assert.Equal(t, customDefault, count)
	})

	t.Run("nil landscape config skips eviction", func(t *testing.T) {
		kvm := parts.manager(nil)
		key := newKeyWithVersions(t, kvm, 8)

		require.NoError(t, kvm.EnforceVersionLimit(ctx, key))

		_, count := countVersions(t, kvm, key.ID)
		assert.Equal(t, 8, count)
	})

	t.Run("re-promoted version with recent timestamp survives eviction", func(t *testing.T) {
		kvm := parts.manager(&config.Landscape{ProviderMaxKeyVersions: map[string]int{provider: 3}})
		key := newKeyWithVersions(t, kvm, 5)

		require.NoError(t, kvm.EnforceVersionLimit(ctx, key))
		_, count := countVersions(t, kvm, key.ID)
		require.Equal(t, 3, count)

		promoted := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
		require.NoError(t, kvm.UpdateVersions(ctx, key.ID, []keymanagement.KeyVersion{
			{ID: "v0", CreationTime: &promoted},
		}))
		require.NoError(t, kvm.EnforceVersionLimit(ctx, key))

		versions, count := countVersions(t, kvm, key.ID)
		assert.Equal(t, 3, count)
		assert.Equal(t, "v0", versions[0].NativeID)
	})

	t.Run("primary version with old timestamp is never evicted", func(t *testing.T) {
		// Regression: re-promoted primary with an old RotatedAt must not be evicted.
		kvm := parts.manager(&config.Landscape{ProviderMaxKeyVersions: map[string]int{provider: 3}})
		key := newKeyWithVersions(t, kvm, 5)

		require.NoError(t, kvm.EnforceVersionLimit(ctx, key))
		_, count := countVersions(t, kvm, key.ID)
		require.Equal(t, 3, count)

		veryOld := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
		require.NoError(t, kvm.UpdateVersions(ctx, key.ID, []keymanagement.KeyVersion{
			{ID: "v0", CreationTime: &veryOld},
		}))

		nativeID := "v0"
		key.NativeID = &nativeID

		require.NoError(t, kvm.EnforceVersionLimit(ctx, key))

		versions, count := countVersions(t, kvm, key.ID)
		assert.Equal(t, 3, count)
		assert.Contains(t, nativeIDs(versions), "v0")
	})

	t.Run("converges in a single call when version count exceeds DefaultLimit", func(t *testing.T) {
		// Regression: must converge in one call, not leave stragglers past the old 100-version cap.
		kvm := parts.manager(&config.Landscape{ProviderMaxKeyVersions: map[string]int{provider: 3}})
		key := newKeyWithVersions(t, kvm, repo.DefaultLimit+5) // 105 versions

		require.NoError(t, kvm.EnforceVersionLimit(ctx, key))

		_, count := countVersions(t, kvm, key.ID)
		assert.Equal(t, 3, count)
	})
}

var errSimulatedVersionRepo = errors.New("simulated version repo failure")

type listErrorRepo struct {
	*repoMock.InMemoryRepository
}

func (r *listErrorRepo) List(_ context.Context, _ repo.Resource, _ any, _ repo.Query) error {
	return errSimulatedVersionRepo
}

type deleteErrorVersionRepo struct {
	*repoMock.InMemoryRepository
}

func (r *deleteErrorVersionRepo) List(_ context.Context, _ repo.Resource, result any, _ repo.Query) error {
	out, ok := result.(*[]*model.KeyVersion)
	if !ok {
		return nil
	}
	// Return two versions so that toDelete = len(versions) - limit = 2 - 1 = 1,
	// causing the delete loop to run and surface the simulated delete error.
	*out = []*model.KeyVersion{
		{ID: uuid.New(), NativeID: "v0"},
		{ID: uuid.New(), NativeID: "excess"},
	}
	return nil
}

func (r *deleteErrorVersionRepo) Delete(_ context.Context, _ repo.Resource, _ repo.Query) (bool, error) {
	return false, errSimulatedVersionRepo
}

// Count must match List's stub count so the probe doesn't short-circuit before Delete runs.
func (r *deleteErrorVersionRepo) Count(_ context.Context, _ repo.Resource, _ repo.Query) (int, error) {
	return 2, nil
}

func TestEnforceVersionLimitRepoErrors(t *testing.T) {
	landscape := &config.Landscape{ProviderMaxKeyVersions: map[string]int{"AWS": 1}}
	key := &model.Key{ID: uuid.New(), Provider: "AWS"}
	ctx := testutils.CreateCtxWithTenant(uuid.NewString())

	newKVM := func(r repo.Repo) *manager.KeyVersionManager {
		return manager.NewKeyVersionManager(r, nil, nil, nil, nil, landscape)
	}

	t.Run("surfaces list error", func(t *testing.T) {
		kvm := newKVM(&listErrorRepo{InMemoryRepository: repoMock.NewInMemoryRepository()})
		assert.ErrorIs(t, kvm.EnforceVersionLimit(ctx, key), errSimulatedVersionRepo)
	})

	t.Run("surfaces delete error", func(t *testing.T) {
		kvm := newKVM(&deleteErrorVersionRepo{InMemoryRepository: repoMock.NewInMemoryRepository()})
		assert.ErrorIs(t, kvm.EnforceVersionLimit(ctx, key), errSimulatedVersionRepo)
	})
}
