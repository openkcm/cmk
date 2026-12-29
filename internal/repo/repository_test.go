package repo_test

import (
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/openkcm/cmk/internal/model"
	"github.com/openkcm/cmk/internal/repo"
	"github.com/openkcm/cmk/internal/repo/sql"
	"github.com/openkcm/cmk/internal/testutils"
	cmkcontext "github.com/openkcm/cmk/utils/context"
)

var errProcessFailed = errors.New("process failed")

func TestGetKeyWithReplicas(t *testing.T) {
	db, tenants, _ := testutils.NewTestDB(t, testutils.TestDBConfig{})
	r := sql.NewRepository(db)
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenants[0])

	t.Run("Should get key with replicas", func(t *testing.T) {
		keyConfig := testutils.NewKeyConfig(func(*model.KeyConfiguration) {})
		key := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
			for _, region := range []string{"eu-west-1", "eu-central-1"} {
				k.ReplicaKeys = append(k.ReplicaKeys, *testutils.NewReplicaKey(func(replica *model.ReplicaKey) {
					replica.Region = region
				}))
			}
		})

		testutils.CreateTestEntities(ctx, t, r, keyConfig, key)
		params := testutils.NewImportParams(func(p *model.ImportParams) {
			p.KeyID = key.ID
			p.PublicKeyPEM = "cached-public-key"
			p.ProviderParameters = []byte(`{"token":"cached-token"}`)
			p.Expires = nil
		})
		testutils.CreateTestEntities(ctx, t, r, params)
		res, err := repo.GetKeyWithReplicasAndImport(ctx, r, key.ID)
		require.NoError(t, err)
		assert.ElementsMatch(t, key.ReplicaKeys, res.ReplicaKeys)
		require.NotNil(t, res.ImportParams)
		assert.Equal(t, params.KeyID, res.ImportParams.KeyID)
		assert.Equal(t, params.PublicKeyPEM, res.ImportParams.PublicKeyPEM)
		assert.Equal(t, params.WrappingAlg, res.ImportParams.WrappingAlg)
		assert.Equal(t, params.HashFunction, res.ImportParams.HashFunction)
		assert.JSONEq(t, string(params.ProviderParameters), string(res.ImportParams.ProviderParameters))
		assert.Nil(t, res.ImportParams.Expires)
	})
	t.Run("Should get key without replicas", func(t *testing.T) {
		keyConfig := testutils.NewKeyConfig(func(*model.KeyConfiguration) {})
		key := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
		})

		testutils.CreateTestEntities(ctx, t, r, keyConfig, key)
		res, err := repo.GetKeyWithReplicasAndImport(ctx, r, key.ID)
		require.NoError(t, err)
		require.NotNil(t, res)
		assert.Equal(t, key.ID, res.ID)
		assert.Empty(t, res.ReplicaKeys)
		assert.Nil(t, res.ImportParams)
	})
	t.Run("Should return not found on non existing key", func(t *testing.T) {
		res, err := repo.GetKeyWithReplicasAndImport(ctx, r, uuid.New())
		assert.ErrorIs(t, err, repo.ErrNotFound)
		assert.Nil(t, res)
	})
}

func TestConcurrency(t *testing.T) {
	tenantCount := 10
	itemPerTenant := 10
	db, tenants, _ := testutils.NewTestDB(
		t,
		testutils.TestDBConfig{CreateDatabase: true},
		testutils.WithGenerateTenants(tenantCount),
	)
	r := sql.NewRepository(db)

	wg := sync.WaitGroup{}
	wg.Add(itemPerTenant * len(tenants))

	itemsByTenant := map[string][]*testutils.TestModel{}

	// create uniques items for every tenant
	for _, tenant := range tenants {
		for range itemPerTenant {
			itemsByTenant[tenant] = append(itemsByTenant[tenant], &testutils.TestModel{
				ID:   uuid.New(),
				Name: uuid.NewString(),
			})
		}
	}

	// Add items for the tenants in concurrency
	for i := range itemPerTenant {
		for _, tenant := range tenants {
			go func() {
				defer wg.Done()

				err := r.Create(testutils.CreateCtxWithTenant(tenant), itemsByTenant[tenant][i])
				assert.NoError(t, err)
			}()
		}
	}

	wg.Wait()

	for i, tenant := range tenants {
		otherTenant := tenants[(i+1)%itemPerTenant]

		for j := range itemPerTenant {
			item := itemsByTenant[tenant][j]

			// Existing item
			res := testutils.TestModel{ID: item.ID}
			ok, err := r.First(testutils.CreateCtxWithTenant(tenant), &res, *repo.NewQuery())
			assert.NoError(t, err)
			assert.True(t, ok)
			assert.Equal(t, item.Name, res.Name)
			assert.Equal(t, item.ID, res.ID)

			// Non-Existing item
			ok, err = r.First(testutils.CreateCtxWithTenant(otherTenant), &res, *repo.NewQuery())
			assert.False(t, ok)
			assert.Error(t, err)
		}
	}
}

func TestProcessInBatch(t *testing.T) {
	db, tenants, _ := testutils.NewTestDB(t, testutils.TestDBConfig{CreateDatabase: true})
	tenant := tenants[0]
	ctx := testutils.CreateCtxWithTenant(tenant)
	r := sql.NewRepository(db)

	for range 7 {
		item := &testutils.TestModel{
			ID:   uuid.New(),
			Name: "batch_item_" + uuid.NewString(),
		}
		err := r.Create(ctx, item)
		assert.NoError(t, err)
	}

	t.Run("should process all items in single batch when total count is less than batch size", func(t *testing.T) {
		baseQuery := repo.NewQuery()
		batchSize := 10

		processedItems := []*testutils.TestModel{}
		processFunc := func(items []*testutils.TestModel) error {
			processedItems = append(processedItems, items...)
			return nil
		}

		// Act
		err := repo.ProcessInBatch[testutils.TestModel](ctx, r, baseQuery, batchSize, processFunc)

		// Verify
		assert.NoError(t, err)
		assert.Len(t, processedItems, 7)
	})

	t.Run("should process all items in multiple batches", func(t *testing.T) {
		baseQuery := repo.NewQuery()
		batchSize := 3

		processedItems := []*testutils.TestModel{}
		batchCount := 0
		processFunc := func(items []*testutils.TestModel) error {
			batchCount++

			processedItems = append(processedItems, items...)
			// Verify batch sizes 7 total 3 + 3 + 1
			if batchCount <= 2 {
				assert.Len(t, items, 3, "First two batches should have 3 items each")
			} else {
				assert.Len(t, items, 1, "Last batch should have 1 item")
			}

			return nil
		}

		// Act
		err := repo.ProcessInBatch[testutils.TestModel](ctx, r, baseQuery, batchSize, processFunc)

		// Verify
		assert.NoError(t, err)
		assert.Len(t, processedItems, 7)
		assert.Equal(t, 3, batchCount, "Should process in 3 batches")
	})

	t.Run("should handle empty result set", func(t *testing.T) {
		baseQuery := repo.NewQuery().Where(
			repo.NewCompositeKeyGroup(
				repo.NewCompositeKey().Where("name", "fake_value"),
			),
		)
		batchSize := 10

		processCallCount := 0
		processFunc := func(items []*testutils.TestModel) error {
			processCallCount++

			assert.Empty(t, items)

			return nil
		}

		// Act
		err := repo.ProcessInBatch[testutils.TestModel](ctx, r, baseQuery, batchSize, processFunc)

		// Verify
		assert.NoError(t, err)
		assert.Equal(t, 1, processCallCount, "check proccessFunc is called on no data")
	})
}

func TestProcessInBatchWithOptionsDeleteMode(t *testing.T) {
	db, tenants, _ := testutils.NewTestDB(t, testutils.TestDBConfig{CreateDatabase: true})
	tenant := tenants[0]
	ctx := testutils.CreateCtxWithTenant(tenant)
	r := sql.NewRepository(db)

	t.Run("should delete all items without skipping when DeleteMode is enabled", func(t *testing.T) {
		total := 7
		for range total {
			item := &testutils.TestModel{
				ID:   uuid.New(),
				Name: "delete_test_" + uuid.NewString(),
			}
			err := r.Create(ctx, item)
			assert.NoError(t, err)
		}

		baseQuery := repo.NewQuery()
		batchSize := 3

		processedItems := []*testutils.TestModel{}
		batchCount := 0
		processFunc := func(items []*testutils.TestModel) error {
			batchCount++
			processedItems = append(processedItems, items...)
			for _, item := range items {
				_, err := r.Delete(ctx, item, *repo.NewQuery())
				if err != nil {
					return err
				}
			}
			return nil
		}

		// Act with DeleteMode enabled
		err := repo.ProcessInBatchWithOptions[testutils.TestModel](
			ctx,
			r,
			baseQuery,
			batchSize,
			repo.BatchProcessOptions{DeleteMode: true},
			nil,
			processFunc,
		)

		// Verify
		assert.NoError(t, err)
		assert.Len(t, processedItems, total, "Should process all items")
		assert.Equal(t, 4, batchCount, "Should process in 4 batches (3+3+1+0) - delete mode"+
			" always processes one extra iteration to detect there are no more items.")

		// Verify all items were actually deleted
		count, err := r.Count(ctx, &testutils.TestModel{}, *baseQuery)
		assert.NoError(t, err)
		assert.Equal(t, 0, count, "All items should be deleted")
	})

	t.Run("should handle empty result set with DeleteMode enabled", func(t *testing.T) {
		baseQuery := repo.NewQuery().Where(
			repo.NewCompositeKeyGroup(
				repo.NewCompositeKey().Where("name", "nonexistent_value"),
			),
		)
		batchSize := 10

		processCallCount := 0
		processFunc := func(items []*testutils.TestModel) error {
			processCallCount++
			assert.Empty(t, items)
			return nil
		}

		// Act
		err := repo.ProcessInBatchWithOptions[testutils.TestModel](
			ctx,
			r,
			baseQuery,
			batchSize,
			repo.BatchProcessOptions{DeleteMode: true},
			nil,
			processFunc,
		)

		// Verify
		assert.NoError(t, err)
		assert.Equal(t, 1, processCallCount, "processFunc should be called once even with no data")
	})
}

func TestProcessInBatchWithOptionsIgnoreFailMode(t *testing.T) {
	db, tenants, _ := testutils.NewTestDB(t, testutils.TestDBConfig{CreateDatabase: true})
	tenant := tenants[0]
	ctx := testutils.CreateCtxWithTenant(tenant)
	r := sql.NewRepository(db)

	seed := func(t *testing.T, total int) {
		t.Helper()
		for range total {
			item := &testutils.TestModel{
				ID:   uuid.New(),
				Name: "ignorefail_test_" + uuid.NewString(),
			}
			assert.NoError(t, r.Create(ctx, item))
		}
	}

	t.Run("continues through all batches and returns the error when IgnoreFailMode is enabled", func(t *testing.T) {
		total := 5
		seed(t, total)

		batchCount := 0
		processFunc := func(_ []*testutils.TestModel) error {
			batchCount++
			return errProcessFailed
		}

		err := repo.ProcessInBatchWithOptions[testutils.TestModel](
			ctx, r, repo.NewQuery(), 2,
			repo.BatchProcessOptions{IgnoreFailMode: true},
			nil,
			processFunc,
		)

		assert.ErrorIs(t, err, errProcessFailed)
		assert.Equal(t, 3, batchCount, "should process every batch (2+2+1) despite each failing")
	})

	t.Run("stops on the first failing batch by default", func(t *testing.T) {
		batchCount := 0
		processFunc := func(_ []*testutils.TestModel) error {
			batchCount++
			return errProcessFailed
		}

		err := repo.ProcessInBatchWithOptions[testutils.TestModel](
			ctx, r, repo.NewQuery(), 2,
			repo.BatchProcessOptions{},
			nil,
			processFunc,
		)

		assert.ErrorIs(t, err, errProcessFailed)
		assert.Equal(t, 1, batchCount, "should stop after the first failing batch")
	})
}

func TestGetTenant(t *testing.T) {
	db, tenants, _ := testutils.NewTestDB(t, testutils.TestDBConfig{CreateDatabase: true})
	r := sql.NewRepository(db)

	t.Run("should return tenant when found", func(t *testing.T) {
		// Arrange
		tenantID := tenants[0]
		ctx := testutils.CreateCtxWithTenant(tenantID)

		// Act
		tenant, err := repo.GetTenant(ctx, r)

		// Assert
		assert.NoError(t, err)
		assert.NotNil(t, tenant)
		assert.Equal(t, tenantID, tenant.ID)
	})

	t.Run("should return ErrTenantNotFound when tenant does not exist", func(t *testing.T) {
		// Arrange
		nonExistentTenantID := uuid.NewString()
		ctx := testutils.CreateCtxWithTenant(nonExistentTenantID)

		// Act
		tenant, err := repo.GetTenant(ctx, r)

		// Assert
		assert.Error(t, err)
		assert.Nil(t, tenant)
		assert.ErrorIs(t, err, repo.ErrTenantNotFound)
	})

	t.Run("should return error when no tenant in context", func(t *testing.T) {
		// Arrange
		ctx := testutils.CreateCtxWithTenant("")

		// Act
		tenant, err := repo.GetTenant(ctx, r)

		// Assert
		assert.Error(t, err)
		assert.Nil(t, tenant)
	})
}
