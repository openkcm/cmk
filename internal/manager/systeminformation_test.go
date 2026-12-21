package manager_test

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/openkcm/plugin-sdk/api"
	"github.com/stretchr/testify/assert"

	"github.com/openkcm/cmk/internal/config"
	"github.com/openkcm/cmk/internal/manager"
	"github.com/openkcm/cmk/internal/model"
	"github.com/openkcm/cmk/internal/multitenancy"
	"github.com/openkcm/cmk/internal/pluginregistry/service/api/systeminformation"
	"github.com/openkcm/cmk/internal/pluginregistry/service/wrapper/system_information"
	"github.com/openkcm/cmk/internal/repo"
	"github.com/openkcm/cmk/internal/repo/sql"
	"github.com/openkcm/cmk/internal/testutils"
	"github.com/openkcm/cmk/internal/testutils/testplugins"
)

const (
	SystemRole   = "roleName"
	SystemRoleID = "roleID"
	SystemName   = "externalName"
)

func SetupSystemInfoManager(t *testing.T) (
	*manager.SystemInformation,
	*multitenancy.DB,
	string,
) {
	t.Helper()

	db, tenants, _ := testutils.NewTestDB(t, testutils.TestDBConfig{})
	dbRepository := sql.NewRepository(db)

	svcRegistry := testutils.NewTestPlugins()
	systemManager, err := manager.NewSystemInformationManager(
		dbRepository, nil,
		svcRegistry,
		&config.System{
			OptionalProperties: map[string]config.SystemProperty{
				SystemRole:   {},
				SystemRoleID: {},
				SystemName:   {},
			},
		},
	)
	assert.NoError(t, err)

	return systemManager, db, tenants[0]
}

func allFakeData(id string) map[string]string {
	return map[string]string{
		"externalName": fakeData(id, "external-name"),
		"roleID":       fakeData(id, "system-role-id"),
		"roleName":     fakeData(id, "system-role-name"),
	}
}

func roleFakeData(id string) map[string]string {
	return map[string]string{"roleID": fakeData(id, "system-role-id")}
}

func externalNameFakeData(id string) map[string]string {
	return map[string]string{"externalName": fakeData(id, "external-name")}
}

func fakeData(id, obj string) string {
	return id + obj
}

func fakeDataReturned(m map[string]func(ID string) map[string]string) func(ID string) map[string]string {
	return func(ID string) map[string]string {
		if fn, exists := m[ID]; exists {
			return fn(ID)
		}

		return allFakeData(ID)
	}
}

type PredictedResponseMock struct {
	ResponseFunc  func(ID string) map[string]string
	noResponseIDs []string

	mu      sync.Mutex
	visited []string
}

func (e *PredictedResponseMock) ServiceInfo() api.Info {
	panic("implement me")
}

func (e *PredictedResponseMock) GetSystemInfo(_ context.Context, req *systeminformation.GetSystemInfoRequest) (*systeminformation.GetSystemInfoResponse, error) {
	e.mu.Lock()
	e.visited = append(e.visited, req.ID)
	e.mu.Unlock()

	if slices.Contains(e.noResponseIDs, req.ID) {
		return &systeminformation.GetSystemInfoResponse{}, nil
	}

	return &systeminformation.GetSystemInfoResponse{
		Metadata: e.ResponseFunc(req.ID),
	}, nil
}

var _ systeminformation.SystemInformation = (*PredictedResponseMock)(nil)

func createSystemForTestsWithEmptyExternalData() *model.System {
	system := testutils.NewSystem(func(s *model.System) {
		s.Status = "DISCONNECTED"
	})

	return system
}

func createSystemForTests() *model.System {
	system := testutils.NewSystem(func(s *model.System) {
		s.Status = "DISCONNECTED"
		s.Properties = map[string]string{
			SystemRole:   "givenSystemRole",
			SystemRoleID: "givenSystemRoleID",
			SystemName:   "givenExternalName",
		}
	})

	return system
}

func TestNewSystemInformationManager(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		opts          []testplugins.RegistryOption
		expectedError error
	}{
		{
			name:          "NoPluginInCatalog",
			opts:          []testplugins.RegistryOption{testplugins.WithNoSystemInformation()},
			expectedError: system_information.ErrNotConfigured,
		},
		{
			name:          "ValidPluginInCatalog",
			opts:          nil,
			expectedError: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svcRegistry := testutils.NewTestPlugins(tt.opts...)
			cfg := config.System{
				OptionalProperties: map[string]config.SystemProperty{
					SystemRole:   {},
					SystemRoleID: {},
					SystemName:   {},
				},
			}

			_, err := manager.NewSystemInformationManager(nil, nil, svcRegistry, &cfg)
			if tt.expectedError != nil {
				assert.ErrorIs(t, err, tt.expectedError)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestUpdateSystemsDbError(t *testing.T) {
	t.Parallel()

	si, db, tenant := SetupSystemInfoManager(t)
	forced := testutils.NewDBErrorForced(db, ErrForced)
	forced.Register()
	t.Cleanup(func() {
		forced.Unregister()
	})

	err := si.UpdateSystems(testutils.CreateCtxWithTenant(tenant))
	assert.Error(t, err)
}

func TestUpdateNoSystems(t *testing.T) {
	t.Parallel()

	si, _, tenant := SetupSystemInfoManager(t)

	err := si.UpdateSystems(testutils.CreateCtxWithTenant(tenant))
	assert.NoError(t, err)
}

func TestUpdateSystems(t *testing.T) {
	t.Parallel()

	si, db, tenant := SetupSystemInfoManager(t)
	ctx := testutils.CreateCtxWithTenant(tenant)
	r := sql.NewRepository(db)

	firstSystem := createSystemForTests()
	secondSystem := createSystemForTestsWithEmptyExternalData()
	thirdSystem := createSystemForTestsWithEmptyExternalData()
	testutils.CreateTestEntities(ctx, t, r, firstSystem, secondSystem, thirdSystem)

	si.SetClient(&PredictedResponseMock{
		ResponseFunc: fakeDataReturned(map[string]func(ID string) map[string]string{
			firstSystem.Identifier:  roleFakeData,
			secondSystem.Identifier: externalNameFakeData,
		}),
		noResponseIDs: []string{thirdSystem.Identifier},
	})

	err := si.UpdateSystems(ctx)
	assert.NoError(t, err)

	firstSystemUpdated, err := repo.GetSystemByIDWithProperties(ctx, r, firstSystem.ID, repo.NewQuery())

	assert.NoError(t, err)
	assert.Equal(
		t,
		fakeData(firstSystem.Identifier, "system-role-id"),
		firstSystemUpdated.Properties[SystemRoleID],
	)
	assert.Equal(t, "givenExternalName", firstSystemUpdated.Properties[SystemName])
	assert.Equal(t, "givenSystemRole", firstSystemUpdated.Properties[SystemRole])

	secondSystemUpdated, err := repo.GetSystemByIDWithProperties(ctx, r, secondSystem.ID, repo.NewQuery())
	assert.NoError(t, err)
	assert.Empty(t, secondSystemUpdated.Properties[SystemRoleID])
	assert.Equal(
		t,
		fakeData(secondSystem.Identifier, "external-name"),
		secondSystemUpdated.Properties[SystemName],
	)
	assert.Empty(t, secondSystemUpdated.Properties[SystemRole])

	thirdSystemNotUpdated, err := repo.GetSystemByIDWithProperties(ctx, r, thirdSystem.ID, repo.NewQuery())
	assert.NoError(t, err)
	assert.Empty(t, thirdSystemNotUpdated.Properties[SystemRoleID])
	assert.Empty(t, thirdSystemNotUpdated.Properties[SystemName])
	assert.Empty(t, thirdSystemNotUpdated.Properties[SystemRole])
}

func TestUpdateSystemByExternalIDDbError(t *testing.T) {
	t.Parallel()

	si, db, tenant := SetupSystemInfoManager(t)
	ctx := testutils.CreateCtxWithTenant(tenant)
	forced := testutils.NewDBErrorForced(db, ErrForced)
	forced.Register()
	t.Cleanup(func() {
		forced.Unregister()
	})

	err := si.UpdateSystemByExternalID(ctx, "test-system-id")
	assert.ErrorIs(t, err, manager.ErrGettingSystem)
}

func TestUpdateSystemByExternalIDNoSystemInformation(t *testing.T) {
	t.Parallel()

	si, db, tenant := SetupSystemInfoManager(t)
	repository := sql.NewRepository(db)
	ctx := testutils.CreateCtxWithTenant(tenant)
	r := sql.NewRepository(db)

	system := createSystemForTestsWithEmptyExternalData()
	testutils.CreateTestEntities(ctx, t, r, system)

	err := si.UpdateSystemByExternalID(ctx, system.Identifier)
	assert.NoError(t, err)

	_, err = repository.First(ctx, system, *repo.NewQuery())
	assert.NoError(t, err)
	assert.Empty(t, system.Properties[SystemRole])
	assert.Empty(t, system.Properties[SystemName])
	assert.Empty(t, system.Properties[SystemRoleID])
}

func TestUpdateSystemByExternalIDNoSystem(t *testing.T) {
	t.Parallel()

	si, _, tenant := SetupSystemInfoManager(t)
	ctx := testutils.CreateCtxWithTenant(tenant)
	err := si.UpdateSystemByExternalID(ctx, "system-id")
	assert.ErrorIs(t, err, manager.ErrNoSystem)
}

func TestUpdateSystemByExternalID(t *testing.T) {
	t.Parallel()

	si, db, tenant := SetupSystemInfoManager(t)
	ctx := testutils.CreateCtxWithTenant(tenant)
	r := sql.NewRepository(db)

	system := createSystemForTestsWithEmptyExternalData()
	testutils.CreateTestEntities(ctx, t, r, system)

	si.SetClient(&PredictedResponseMock{ResponseFunc: allFakeData})

	err := si.UpdateSystemByExternalID(ctx, system.Identifier)
	assert.NoError(t, err)

	sys, err := repo.GetSystemByIDWithProperties(ctx, r, system.ID, repo.NewQuery())
	assert.NoError(t, err)
	assert.Equal(t, fakeData(sys.Identifier, "system-role-id"), sys.Properties[SystemRoleID])
	assert.Equal(t, fakeData(sys.Identifier, "external-name"), sys.Properties[SystemName])
	assert.Equal(t, fakeData(sys.Identifier, "system-role-name"), sys.Properties[SystemRole])
}

func TestUpdateSystemByExternalIDReplace(t *testing.T) {
	t.Parallel()

	si, db, tenant := SetupSystemInfoManager(t)
	ctx := testutils.CreateCtxWithTenant(tenant)
	r := sql.NewRepository(db)

	system := createSystemForTests()
	testutils.CreateTestEntities(ctx, t, r, system)

	si.SetClient(&PredictedResponseMock{ResponseFunc: roleFakeData})

	err := si.UpdateSystemByExternalID(ctx, system.Identifier)
	assert.NoError(t, err)

	sys, err := repo.GetSystemByIDWithProperties(ctx, r, system.ID, repo.NewQuery())
	assert.NoError(t, err)
	assert.Equal(t, fakeData(system.Identifier, "system-role-id"), sys.Properties[SystemRoleID])
	assert.Equal(t, "givenExternalName", sys.Properties[SystemName])
	assert.Equal(t, "givenSystemRole", sys.Properties[SystemRole])
}

// A failing system must not abort the sweep: every system is still visited and
// the error is surfaced.
func TestUpdateSystemsContinuesAfterFailure(t *testing.T) {
	t.Parallel()

	si, db, tenant := SetupSystemInfoManager(t)
	ctx := testutils.CreateCtxWithTenant(tenant)
	r := sql.NewRepository(db)

	firstSystem := createSystemForTestsWithEmptyExternalData()
	secondSystem := createSystemForTestsWithEmptyExternalData()
	testutils.CreateTestEntities(ctx, t, r, firstSystem, secondSystem)

	// Force every property Patch to fail so both systems error.
	forced := testutils.NewDBErrorForced(db, ErrForced).WithUpdate()
	forced.Register()
	t.Cleanup(forced.Unregister)

	mock := &PredictedResponseMock{ResponseFunc: allFakeData}
	si.SetClient(mock)

	err := si.UpdateSystems(ctx)
	assert.Error(t, err)

	assert.ElementsMatch(t,
		[]string{firstSystem.Identifier, secondSystem.Identifier},
		mock.visited,
	)
}
