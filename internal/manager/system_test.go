package manager_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/openkcm/common-sdk/pkg/commoncfg"
	"github.com/openkcm/orbital"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	systemgrpc "github.com/openkcm/api-sdk/proto/kms/api/cmk/registry/system/v1"
	regionpb "github.com/openkcm/api-sdk/proto/kms/api/cmk/types/v1"
	stduuid "uuid"

	cmkapi "github.com/openkcm/cmk/internal/api/cmk/generated"
	"github.com/openkcm/cmk/internal/auditor"
	"github.com/openkcm/cmk/internal/clients"
	"github.com/openkcm/cmk/internal/clients/registry/systems"
	"github.com/openkcm/cmk/internal/config"
	"github.com/openkcm/cmk/internal/constants"
	eventprocessor "github.com/openkcm/cmk/internal/event-processor"
	"github.com/openkcm/cmk/internal/manager"
	"github.com/openkcm/cmk/internal/model"
	"github.com/openkcm/cmk/internal/multitenancy"
	"github.com/openkcm/cmk/internal/repo"
	"github.com/openkcm/cmk/internal/repo/sql"
	"github.com/openkcm/cmk/internal/testutils"
	"github.com/openkcm/cmk/utils/odata"
)

func SetupSystemManager(t *testing.T, clientsFactory clients.Factory) (
	*manager.SystemManager,
	*multitenancy.DB,
	string,
) {
	t.Helper()

	db, tenants, dbCfg := testutils.NewTestDB(t, testutils.TestDBConfig{
		WithOrbital:    true,
		CreateDatabase: true,
	})

	cfg := &config.Config{
		Audit: commoncfg.Audit{
			Endpoint: "http://localhost:4318/v1/logs",
		},
		Database:     dbCfg,
		Certificates: config.Certificates{ValidityDays: config.MinCertificateValidityDays},
	}

	svcRegistry := testutils.NewTestPlugins()

	r := sql.NewRepository(db)

	if clientsFactory == nil {
		c, err := clients.NewFactory(&config.Config{})
		clientsFactory = c
		assert.NoError(t, err)
	}

	t.Cleanup(
		func() {
			assert.NoError(t, clientsFactory.Close())
		},
	)

	certManager := manager.NewCertificateManager(
		t.Context(), r, svcRegistry,
		cfg,
	)
	userManager := manager.NewUserManager(r, &auditor.Auditor{})
	tagManager := manager.NewTagManager(r)
	keyConfigManager := manager.NewKeyConfigManager(r, certManager, userManager, tagManager, nil, nil, cfg, nil)

	eventFactory, err := eventprocessor.NewEventFactory(t.Context(), cfg, r)
	require.NoError(t, err)

	systemManager := manager.NewSystemManager(
		t.Context(), r, nil,
		clientsFactory,
		eventFactory, svcRegistry,
		cfg,
		keyConfigManager,
		userManager,
		manager.NewTenantConfigManager(r, nil, nil, nil, nil, nil),
	)

	return systemManager, db, tenants[0]
}

func registerSystem(
	ctx context.Context, t *testing.T, systemService *systems.FakeService, externalID, region,
	sysType string, options ...func(*systemgrpc.RegisterSystemRequest),
) {
	t.Helper()

	req := &systemgrpc.RegisterSystemRequest{
		ExternalId:    externalID,
		L2KeyId:       "key123",
		Region:        region,
		Type:          sysType,
		HasL1KeyClaim: true,
	}

	// Apply any optional modifications
	for _, opt := range options {
		opt(req)
	}

	_, err := systemService.RegisterSystem(ctx, req)
	assert.NoError(t, err)
}

func TestNewSystemManager(t *testing.T) {
	t.Parallel()

	t.Run("Should create system manager", func(t *testing.T) {
		m, _, _ := SetupSystemManager(t, nil)

		assert.NotNil(t, m)
	})
}

func TestGetAllSystems(t *testing.T) {
	t.Parallel()

	groupID := uuid.NewString()

	m, db, tenant := SetupSystemManager(t, nil)
	ctx := testutils.CreateCtxWithTenant(tenant)
	ctx = testutils.InjectBusinessUserDataIntoContext(ctx, "test-user",
		[]string{"test-group1"})
	r := sql.NewRepository(db)

	testGroup := testutils.NewGroup(func(g *model.Group) {
		g.IAMIdentifier = groupID
	})

	keyConfig := testutils.NewKeyConfig(
		func(k *model.KeyConfiguration) {
			k.AdminGroupID = testGroup.ID
			k.AdminGroup = *testGroup
		},
	)

	system1 := testutils.NewSystem(
		func(s *model.System) {
			s.KeyConfigurationID = &keyConfig.ID
			s.KeyConfigurationName = &keyConfig.Name
			s.Properties = map[string]string{
				"a": "b",
				"b": "c",
			}
		},
	)
	system2 := testutils.NewSystem(func(_ *model.System) {})

	testutils.CreateTestEntities(
		ctx,
		t,
		r,
		system1,
		system2,
		keyConfig,
	)

	t.Run("Should get all systems", func(t *testing.T) {
		expected := []*model.System{system1, system2}
		filter := manager.SystemFilter{
			Skip:  constants.DefaultSkip,
			Top:   constants.DefaultTop,
			Count: true,
		}
		allSystems, total, err := m.GetAllSystems(ctx, filter)
		assert.NoError(t, err)
		assert.ElementsMatch(t, expected, allSystems)
		assert.Equal(t, len(expected), total)
	})
	t.Run("Should fail to get all systems", func(t *testing.T) {
		forced := testutils.NewDBErrorForced(db, ErrForced)
		forced.Register()
		t.Cleanup(
			func() {
				forced.Unregister()
			},
		)

		filter := manager.SystemFilter{
			Skip:  constants.DefaultSkip,
			Top:   constants.DefaultTop,
			Count: true,
		}
		allSystems, total, err := m.GetAllSystems(ctx, filter)
		assert.Nil(t, allSystems)
		assert.Equal(t, 0, total)
		assert.ErrorIs(t, err, manager.ErrQuerySystemList)
	})

	t.Run("Should get all systems filtered by keyConfigID", func(t *testing.T) {
		expected := []*model.System{system1}

		filter := manager.SystemFilter{
			KeyConfigID: keyConfig.ID,
			Skip:        constants.DefaultSkip,
			Top:         constants.DefaultTop,
			Count:       true,
		}
		allSystems, total, err := m.GetAllSystems(ctx, filter)
		assert.NoError(t, err)
		assert.Equal(t, expected, allSystems)
		assert.Equal(t, len(expected), total)
	})
	t.Run("Should fail to get all systems filtered by keyConfigID", func(t *testing.T) {
		forced := testutils.NewDBErrorForced(db, ErrForced)
		forced.Register()
		t.Cleanup(
			func() {
				forced.Unregister()
			},
		)

		filter := manager.SystemFilter{
			KeyConfigID: keyConfig.ID,
			Skip:        constants.DefaultSkip,
			Top:         constants.DefaultTop,
			Count:       true,
		}
		allSystems, total, err := m.GetAllSystems(ctx, filter)
		assert.Nil(t, allSystems)
		assert.Equal(t, 0, total)
		assert.ErrorIs(t, err, manager.ErrKeyConfigurationNotFound)
	})
}

func TestGetAllSystemsFiltered(t *testing.T) {
	t.Parallel()

	m, db, tenant := SetupSystemManager(t, nil)
	ctx := testutils.CreateCtxWithTenant(tenant)
	ctx = testutils.InjectBusinessUserDataIntoContext(ctx, "test-user", []string{"test-group"})
	r := sql.NewRepository(db)

	system1 := testutils.NewSystem(
		func(s *model.System) {
			s.Region = "Region1"
			s.Type = "SYSTEM"
		},
	)

	expected1 := []*model.System{system1}

	testutils.CreateTestEntities(
		ctx,
		t,
		r,
		system1,
	)

	t.Run("Should get all systems filtered by region", func(t *testing.T) {
		filter := manager.SystemFilter{
			Region: "Region1",
			Skip:   constants.DefaultSkip,
			Top:    constants.DefaultTop,
			Count:  true,
		}
		allSystems, total, err := m.GetAllSystems(ctx, filter)

		assert.NoError(t, err)
		assert.Equal(t, expected1, allSystems)
		assert.Equal(t, 1, total)
	})

	t.Run("Should get all systems filtered by type", func(t *testing.T) {
		filter := manager.SystemFilter{
			Type:  "SYSTEM",
			Skip:  constants.DefaultSkip,
			Top:   constants.DefaultTop,
			Count: true,
		}
		allSystems, total, err := m.GetAllSystems(ctx, filter)

		assert.NoError(t, err)
		assert.Equal(t, expected1, allSystems)
		assert.Equal(t, 1, total)
	})

	t.Run("Should fail to get systems filtered by region", func(t *testing.T) {
		filter := manager.SystemFilter{
			Region: "RegionInvalid",
			Skip:   constants.DefaultSkip,
			Top:    constants.DefaultTop,
			Count:  true,
		}
		allSystems, total, err := m.GetAllSystems(ctx, filter)
		assert.NoError(t, err)
		assert.Empty(t, allSystems)
		assert.Equal(t, 0, total)
	})
	t.Run("Should fail to get systems filtered by type", func(t *testing.T) {
		filter := manager.SystemFilter{
			Type:  "TypeInvalid",
			Skip:  constants.DefaultSkip,
			Top:   constants.DefaultTop,
			Count: true,
		}
		allSystems, total, err := m.GetAllSystems(ctx, filter)
		assert.NoError(t, err)
		assert.Empty(t, allSystems)
		assert.Equal(t, 0, total)
	})
}

func TestGetAllSystemsOrderByIdentifier(t *testing.T) {
	t.Parallel()

	m, db, tenant := SetupSystemManager(t, nil)
	ctx := testutils.CreateCtxWithTenant(tenant)
	ctx = testutils.InjectBusinessUserDataIntoContext(ctx, "test-user", []string{"test-group"})
	r := sql.NewRepository(db)

	// Create systems with identifiers in non-alphabetical order
	system1 := testutils.NewSystem(
		func(s *model.System) {
			s.Identifier = "system-charlie"
			s.Region = "us-east-2"
		},
	)
	system2 := testutils.NewSystem(
		func(s *model.System) {
			s.Identifier = "system-alpha"
			s.Region = "us-east-1"
		},
	)
	system3 := testutils.NewSystem(
		func(s *model.System) {
			s.Identifier = "system-bravo"
			s.Region = "us-east-1"
		},
	)

	testutils.CreateTestEntities(
		ctx,
		t,
		r,
		system1,
		system2,
		system3,
	)

	t.Run("Should get all systems ordered by identifier ascending", func(t *testing.T) {
		filter := manager.SystemFilter{
			Skip:  constants.DefaultSkip,
			Top:   constants.DefaultTop,
			Count: true,
		}
		allSystems, total, err := m.GetAllSystems(ctx, filter)
		assert.NoError(t, err)
		assert.Equal(t, 3, total)
		require.Len(t, allSystems, 3)

		// Verify the systems are ordered by identifier in ascending order
		assert.Equal(t, "system-alpha", allSystems[0].Identifier)
		assert.Equal(t, "system-bravo", allSystems[1].Identifier)
		assert.Equal(t, "system-charlie", allSystems[2].Identifier)
	})

	t.Run("Should get filtered systems ordered by identifier ascending", func(t *testing.T) {
		filter := manager.SystemFilter{
			Region: "us-east-1",
			Skip:   constants.DefaultSkip,
			Top:    constants.DefaultTop,
			Count:  true,
		}
		allSystems, total, err := m.GetAllSystems(ctx, filter)
		assert.NoError(t, err)
		assert.Equal(t, 2, total)
		require.Len(t, allSystems, 2)

		// Verify the systems are ordered by identifier in ascending order
		assert.Equal(t, "system-alpha", allSystems[0].Identifier)
		assert.Equal(t, "system-bravo", allSystems[1].Identifier)
	})

	t.Run("Should get all systems ordered by identifier ascending for second user", func(t *testing.T) {
		ctx2 := testutils.InjectBusinessUserDataIntoContext(ctx, "other-user", []string{"test-group"})
		filter := manager.SystemFilter{
			Skip:  constants.DefaultSkip,
			Top:   constants.DefaultTop,
			Count: true,
		}
		allSystems, total, err := m.GetAllSystems(ctx2, filter)
		assert.NoError(t, err)
		assert.Equal(t, 3, total)
		require.Len(t, allSystems, 3)

		assert.Equal(t, "system-alpha", allSystems[0].Identifier, "First result should be system-alpha")
		assert.Equal(t, "system-bravo", allSystems[1].Identifier, "Second result should be system-bravo")
		assert.Equal(t, "system-charlie", allSystems[2].Identifier, "Third result should be system-charlie")
	})

	t.Run("Should honor $orderby override descending", func(t *testing.T) {
		orderby := "identifier desc"
		params := odata.New(
			odata.WithPagination(nil, nil, nil),
			odata.WithOrder(&orderby, odata.OrderToRepoMap{"identifier": {DBName: repo.IdentifierField}}),
		)

		allSystems, _, err := m.GetAllSystems(ctx, params)
		assert.NoError(t, err)
		require.Len(t, allSystems, 3)

		assert.Equal(t, "system-charlie", allSystems[0].Identifier)
		assert.Equal(t, "system-bravo", allSystems[1].Identifier)
		assert.Equal(t, "system-alpha", allSystems[2].Identifier)
	})
}

func TestGetSystemByID(t *testing.T) {
	t.Parallel()

	m, db, tenant := SetupSystemManager(t, nil)
	ctx := testutils.CreateCtxWithTenant(tenant)
	ctx = testutils.InjectBusinessUserDataIntoContext(ctx, "test-user", []string{"test-group2"})
	r := sql.NewRepository(db)

	testGroup := testutils.NewGroup(
		func(g *model.Group) {
			g.IAMIdentifier = "test-group2"
		},
	)
	keyConfig := testutils.NewKeyConfig(
		func(k *model.KeyConfiguration) {
			k.AdminGroupID = testGroup.ID
			k.AdminGroup = *testGroup
		},
	)
	systemFailed := testutils.NewSystem(
		func(s *model.System) {
			s.KeyConfigurationID = &keyConfig.ID
			s.KeyConfigurationName = &keyConfig.Name
			s.Properties = map[string]string{
				"a": "b",
				"b": "c",
			}
			s.ErrorCode = "errorCode"
			s.ErrorMessage = "errorMessage"
		},
	)
	system := testutils.NewSystem(func(s *model.System) {
		s.KeyConfigurationID = &keyConfig.ID
		s.KeyConfigurationName = &keyConfig.Name
	})
	event := testutils.NewEvent(func(e *model.Event) {
		e.Identifier = systemFailed.ID.String()
		e.ErrorCode = "errorCode"
		e.ErrorMessage = "errorMessage"
	})

	testutils.CreateTestEntities(ctx, t, r, systemFailed, system, keyConfig, event)

	t.Run("Should get system by id and loaded fields with failed status", func(t *testing.T) {
		actualSystem, err := m.GetSystemByID(ctx, systemFailed.ID)

		assert.Equal(t, systemFailed, actualSystem)
		assert.NoError(t, err)
	})

	t.Run("Should get system by id and loaded fields an empty error fields on non failed", func(t *testing.T) {
		actualSystem, err := m.GetSystemByID(ctx, system.ID)

		assert.Equal(t, system, actualSystem)
		assert.NoError(t, err)
	})

	t.Run("Should fail on getting system with non-existing id", func(t *testing.T) {
		actualSystem, err := m.GetSystemByID(ctx, uuid.New())

		assert.Nil(t, actualSystem)
		assert.ErrorIs(t, err, manager.ErrGettingSystemByID)
	})
}

func TestGetRecoveryAction(t *testing.T) {
	t.Parallel()

	m, db, tenant := SetupSystemManager(t, nil)
	ctx := testutils.CreateCtxWithTenant(tenant)
	r := sql.NewRepository(db)

	t.Run("Should set all false on system that has not triggered actions", func(t *testing.T) {
		sys := testutils.NewSystem(
			func(s *model.System) {
				s.Status = cmkapi.SystemStatusFAILED
			},
		)
		testutils.CreateTestEntities(ctx, t, r, sys)
		res, err := m.GetRecoveryActions(ctx, sys.ID)
		assert.Equal(t, cmkapi.SystemRecoveryAction{
			CanRetry:  false,
			CanCancel: false,
		}, res)
		assert.NoError(t, err)
	})

	t.Run("Should error on db failure", func(t *testing.T) {
		sys := testutils.NewSystem(
			func(s *model.System) {
				s.Status = cmkapi.SystemStatusFAILED
			},
		)
		testutils.CreateTestEntities(ctx, t, r, sys)

		forced := testutils.NewDBErrorForced(db, ErrForced)
		forced.Register()
		t.Cleanup(
			func() {
				forced.Unregister()
			},
		)

		res, err := m.GetRecoveryActions(ctx, sys.ID)
		assert.Equal(t, cmkapi.SystemRecoveryAction{
			CanRetry:  false,
			CanCancel: false,
		}, res)
		assert.Error(t, err)
	})

	t.Run("Should have cancel and retry as false if system status is not failed", func(t *testing.T) {
		sys := testutils.NewSystem(
			func(s *model.System) {
				s.Status = cmkapi.SystemStatusCONNECTED
			},
		)
		testutils.CreateTestEntities(ctx, t, r, sys, &model.Event{
			Identifier:         sys.ID.String(),
			PreviousItemStatus: "",
			Data:               json.RawMessage("{}"),
		})

		res, err := m.GetRecoveryActions(ctx, sys.ID)
		assert.NoError(t, err)
		assert.Equal(t, cmkapi.SystemRecoveryAction{
			CanRetry:  false,
			CanCancel: false,
		}, res)
	})
}

func TestRecoveryActionsKeyValidationErrors(t *testing.T) {
	t.Parallel()

	m, db, tenant := SetupSystemManager(t, nil)
	ctx := testutils.CreateCtxWithTenant(tenant)
	ctx = testutils.InjectBusinessUserDataIntoContext(ctx, "key-admin", []string{"key-admin-group"})
	r := sql.NewRepository(db)
	group := testutils.NewGroup(func(g *model.Group) {
		g.IAMIdentifier = "key-admin-group"
	})
	keyConfig := testutils.NewKeyConfig(func(kc *model.KeyConfiguration) {
		kc.AdminGroupID = group.ID
		kc.AdminGroup = *group
	})
	key := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfig.ID
		k.State = cmkapi.KeyStateDISABLED
	})
	keyConfig.PrimaryKeyID = &key.ID
	testutils.CreateTestEntities(ctx, t, r, group, key, keyConfig)

	t.Run("Should error when the source key configuration is not found", func(t *testing.T) {
		sys := testutils.NewSystem(func(s *model.System) {
			s.Status = cmkapi.SystemStatusFAILED
			s.KeyConfigurationID = new(uuid.New())
		})
		testutils.CreateTestEntities(ctx, t, r, sys, &model.Event{
			Identifier: sys.ID.String(),
			Type:       eventprocessor.JobTypeSystemUnlink.String(),
			Data:       json.RawMessage("{}"),
		})

		res, err := m.GetRecoveryActions(ctx, sys.ID)
		assert.ErrorIs(t, err, manager.ErrGettingKeyConfigByID)
		assert.ErrorIs(t, err, repo.ErrNotFound)
		assert.False(t, res.CanRetry)
		assert.False(t, res.CanCancel)
	})

	t.Run("Should error when the target key configuration is not found", func(t *testing.T) {
		sys := testutils.NewSystem(func(s *model.System) {
			s.Status = cmkapi.SystemStatusFAILED
			s.TargetKeyConfigurationID = new(uuid.New())
		})
		testutils.CreateTestEntities(ctx, t, r, sys, &model.Event{
			Identifier: sys.ID.String(),
			Type:       eventprocessor.JobTypeSystemUnlink.String(),
			Data:       json.RawMessage("{}"),
		})

		res, err := m.GetRecoveryActions(ctx, sys.ID)
		assert.ErrorIs(t, err, manager.ErrGettingKeyConfigByID)
		assert.ErrorIs(t, err, repo.ErrNotFound)
		assert.False(t, res.CanRetry)
		assert.False(t, res.CanCancel)
	})

	t.Run("Should block recovery actions when the source primary key is disabled", func(t *testing.T) {
		sys := testutils.NewSystem(func(s *model.System) {
			s.Status = cmkapi.SystemStatusFAILED
			s.KeyConfigurationID = &keyConfig.ID
		})
		testutils.CreateTestEntities(ctx, t, r, sys, &model.Event{
			Identifier: sys.ID.String(),
			Type:       eventprocessor.JobTypeSystemUnlink.String(),
			Data:       json.RawMessage("{}"),
		})

		res, err := m.GetRecoveryActions(ctx, sys.ID)
		assert.NoError(t, err)
		assert.False(t, res.CanRetry)
		assert.False(t, res.CanCancel)
		err = m.SendRecoveryActions(ctx, sys.ID, cmkapi.SystemRecoveryActionBodyActionRETRY)
		assert.ErrorIs(t, err, manager.ErrKeyIsNotEnabled)
		err = m.SendRecoveryActions(ctx, sys.ID, cmkapi.SystemRecoveryActionBodyActionCANCEL)
		assert.ErrorIs(t, err, manager.ErrKeyIsNotEnabled)
	})

	t.Run("Should block recovery actions when the target primary key is disabled", func(t *testing.T) {
		sys := testutils.NewSystem(func(s *model.System) {
			s.Status = cmkapi.SystemStatusFAILED
			s.TargetKeyConfigurationID = &keyConfig.ID
		})
		testutils.CreateTestEntities(ctx, t, r, sys, &model.Event{
			Identifier: sys.ID.String(),
			Type:       eventprocessor.JobTypeSystemUnlink.String(),
			Data:       json.RawMessage("{}"),
		})

		res, err := m.GetRecoveryActions(ctx, sys.ID)
		assert.NoError(t, err)
		assert.False(t, res.CanRetry)
		assert.False(t, res.CanCancel)
		err = m.SendRecoveryActions(ctx, sys.ID, cmkapi.SystemRecoveryActionBodyActionRETRY)
		assert.ErrorIs(t, err, manager.ErrKeyIsNotEnabled)
		err = m.SendRecoveryActions(ctx, sys.ID, cmkapi.SystemRecoveryActionBodyActionCANCEL)
		assert.ErrorIs(t, err, manager.ErrKeyIsNotEnabled)
	})
}

func TestGetRecoveryActionAuthorisation(t *testing.T) {
	t.Parallel()

	m, db, tenant := SetupSystemManager(t, nil)
	r := sql.NewRepository(db)

	// Create admin and non-admin users
	group := testutils.NewGroup(func(g *model.Group) {
		g.IAMIdentifier = "admin-group"
	})
	nonAdminGroup := testutils.NewGroup(func(g *model.Group) {
		g.IAMIdentifier = "non-admin-group"
	})

	// Create two key configs with different admin groups
	keyConfigID1 := uuid.New()
	keyConfigID2 := uuid.New()

	// Create keys for both configs
	key1 := testutils.NewKey(func(k *model.Key) {
		k.ID = keyConfigID1
		k.KeyConfigurationID = keyConfigID1
	})

	key2 := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfigID2
	})

	keyConfig1 := testutils.NewKeyConfig(func(k *model.KeyConfiguration) {
		k.PrimaryKeyID = &key1.ID
		k.ID = keyConfigID1
		k.AdminGroupID = group.ID
		k.AdminGroup = *group
	})

	keyConfig2 := testutils.NewKeyConfig(func(k *model.KeyConfiguration) {
		k.PrimaryKeyID = &key2.ID
		k.ID = keyConfigID2
		k.AdminGroupID = nonAdminGroup.ID
		k.AdminGroup = *nonAdminGroup
	})

	adminCtx := testutils.CreateCtxWithTenant(tenant)
	adminCtx = testutils.InjectBusinessUserDataIntoContext(adminCtx, "admin-user", []string{"admin-group"})

	nonAdminCtx := testutils.CreateCtxWithTenant(tenant)
	nonAdminCtx = testutils.InjectBusinessUserDataIntoContext(nonAdminCtx, "non-admin-user", []string{"non-admin-group"})

	testutils.CreateTestEntities(adminCtx, t, r, key1, key2, keyConfig1, keyConfig2)

	t.Run("SYSTEM_UNLINK: admin can retry and cancel", func(t *testing.T) {
		sys := testutils.NewSystem(func(s *model.System) {
			s.Status = cmkapi.SystemStatusFAILED
			s.KeyConfigurationID = &keyConfig1.ID
			s.TargetKeyConfigurationID = &keyConfig2.ID
		})

		jobData := eventprocessor.SystemActionJobData{
			SystemID:  sys.ID.String(),
			TenantID:  tenant,
			KeyIDFrom: key1.ID.String(),
		}
		data, _ := json.Marshal(jobData)

		testutils.CreateTestEntities(adminCtx, t, r, sys, &model.Event{
			Identifier: sys.ID.String(),
			Type:       eventprocessor.JobTypeSystemUnlink.String(),
			Data:       data,
		})

		res, err := m.GetRecoveryActions(adminCtx, sys.ID)
		assert.NoError(t, err)
		assert.True(t, res.CanRetry, "Key Admin should be able to retry SYSTEM_UNLINK")
		assert.True(t, res.CanCancel, "SYSTEM_UNLINK should allow cancel")
	})

	t.Run("SYSTEM_UNLINK: non-admin cannot retry but can cancel", func(t *testing.T) {
		sys := testutils.NewSystem(func(s *model.System) {
			s.Status = cmkapi.SystemStatusFAILED
		})

		jobData := eventprocessor.SystemActionJobData{
			SystemID:  sys.ID.String(),
			TenantID:  tenant,
			KeyIDFrom: key1.ID.String(),
		}
		data, _ := json.Marshal(jobData)

		testutils.CreateTestEntities(nonAdminCtx, t, r, sys, &model.Event{
			Identifier: sys.ID.String(),
			Type:       eventprocessor.JobTypeSystemUnlink.String(),
			Data:       data,
		})

		res, err := m.GetRecoveryActions(nonAdminCtx, sys.ID)
		assert.NoError(t, err)
		assert.False(t, res.CanRetry, "Non-admin should not be able to retry SYSTEM_UNLINK")
		assert.True(t, res.CanCancel, "SYSTEM_UNLINK should allow cancel")
	})

	t.Run("SYSTEM_SWITCH with set_primary_key: admin can retry, cannot cancel", func(t *testing.T) {
		sys := testutils.NewSystem(func(s *model.System) {
			s.Status = cmkapi.SystemStatusFAILED
		})

		jobData := eventprocessor.SystemActionJobData{
			SystemID:  sys.ID.String(),
			TenantID:  tenant,
			KeyIDTo:   key1.ID.String(),
			KeyIDFrom: key2.ID.String(),
		}
		data, _ := json.Marshal(jobData)

		testutils.CreateTestEntities(adminCtx, t, r, sys, &model.Event{
			Identifier: sys.ID.String(),
			Type:       eventprocessor.JobTypeSystemSwitchNewPK.String(),
			Data:       data,
		})

		res, err := m.GetRecoveryActions(adminCtx, sys.ID)
		assert.NoError(t, err)
		assert.True(t, res.CanRetry, "Key Admin should be able to retry set_primary_key")
		assert.False(t, res.CanCancel, "set_primary_key should not allow cancel")
	})

	t.Run("SYSTEM_SWITCH with set_primary_key: non-admin cannot retry or cancel", func(t *testing.T) {
		sys := testutils.NewSystem(func(s *model.System) {
			s.Status = cmkapi.SystemStatusFAILED
		})

		jobData := eventprocessor.SystemActionJobData{
			SystemID:  sys.ID.String(),
			TenantID:  tenant,
			KeyIDTo:   key1.ID.String(),
			KeyIDFrom: key2.ID.String(),
		}
		data, _ := json.Marshal(jobData)

		testutils.CreateTestEntities(nonAdminCtx, t, r, sys, &model.Event{
			Identifier: sys.ID.String(),
			Type:       eventprocessor.JobTypeSystemSwitchNewPK.String(),
			Data:       data,
		})

		res, err := m.GetRecoveryActions(nonAdminCtx, sys.ID)
		assert.NoError(t, err)
		assert.False(t, res.CanRetry, "Non-admin should not be able to retry set_primary_key")
		assert.False(t, res.CanCancel, "set_primary_key should not allow cancel")
	})

	t.Run("SYSTEM_SWITCH regular: admin can retry and cancel", func(t *testing.T) {
		sys := testutils.NewSystem(func(s *model.System) {
			s.Status = cmkapi.SystemStatusFAILED
		})

		jobData := eventprocessor.SystemActionJobData{
			SystemID:  sys.ID.String(),
			TenantID:  tenant,
			KeyIDTo:   key2.ID.String(),
			KeyIDFrom: key1.ID.String(),
			Trigger:   "", // Empty trigger = regular switch
		}
		data, _ := json.Marshal(jobData)

		testutils.CreateTestEntities(adminCtx, t, r, sys, &model.Event{
			Identifier: sys.ID.String(),
			Type:       eventprocessor.JobTypeSystemSwitch.String(),
			Data:       data,
		})

		res, err := m.GetRecoveryActions(adminCtx, sys.ID)
		assert.NoError(t, err)
		assert.True(t, res.CanRetry, "Key Admin of SOURCE config should be able to retry switch")
		assert.True(t, res.CanCancel, "Regular switch should allow cancel")
	})

	t.Run("SYSTEM_SWITCH regular: non-admin cannot retry but can cancel", func(t *testing.T) {
		sys := testutils.NewSystem(func(s *model.System) {
			s.Status = cmkapi.SystemStatusFAILED
		})

		jobData := eventprocessor.SystemActionJobData{
			SystemID:  sys.ID.String(),
			TenantID:  tenant,
			KeyIDTo:   key2.ID.String(),
			KeyIDFrom: key1.ID.String(),
			Trigger:   "", // Empty trigger = regular switch
		}
		data, _ := json.Marshal(jobData)

		testutils.CreateTestEntities(nonAdminCtx, t, r, sys, &model.Event{
			Identifier: sys.ID.String(),
			Type:       eventprocessor.JobTypeSystemSwitch.String(),
			Data:       data,
		})

		res, err := m.GetRecoveryActions(nonAdminCtx, sys.ID)
		assert.NoError(t, err)
		assert.False(t, res.CanRetry, "Non-admin of SOURCE config should not be able to retry switch")
		assert.True(t, res.CanCancel, "Regular switch should allow cancel")
	})

	t.Run("SYSTEM_LINK: admin can retry and cancel", func(t *testing.T) {
		sys := testutils.NewSystem(func(s *model.System) {
			s.Status = cmkapi.SystemStatusFAILED
		})

		jobData := eventprocessor.SystemActionJobData{
			SystemID: sys.ID.String(),
			TenantID: tenant,
			KeyIDTo:  key1.ID.String(),
		}
		data, _ := json.Marshal(jobData)

		testutils.CreateTestEntities(adminCtx, t, r, sys, &model.Event{
			Identifier: sys.ID.String(),
			Type:       eventprocessor.JobTypeSystemLink.String(),
			Data:       data,
		})

		res, err := m.GetRecoveryActions(adminCtx, sys.ID)
		assert.NoError(t, err)
		assert.True(t, res.CanRetry, "Key Admin should be able to retry SYSTEM_LINK")
		assert.True(t, res.CanCancel, "SYSTEM_LINK should allow cancel")
	})

	t.Run("SYSTEM_LINK: non-admin cannot retry but can cancel", func(t *testing.T) {
		sys := testutils.NewSystem(func(s *model.System) {
			s.Status = cmkapi.SystemStatusFAILED
		})

		jobData := eventprocessor.SystemActionJobData{
			SystemID: sys.ID.String(),
			TenantID: tenant,
			KeyIDTo:  key1.ID.String(),
		}
		data, _ := json.Marshal(jobData)

		testutils.CreateTestEntities(nonAdminCtx, t, r, sys, &model.Event{
			Identifier: sys.ID.String(),
			Type:       eventprocessor.JobTypeSystemLink.String(),
			Data:       data,
		})

		res, err := m.GetRecoveryActions(nonAdminCtx, sys.ID)
		assert.NoError(t, err)
		assert.False(t, res.CanRetry, "Non-admin should not be able to retry SYSTEM_LINK")
		assert.True(t, res.CanCancel, "SYSTEM_LINK should allow cancel")
	})
}

func TestSendRecoveryAction(t *testing.T) {
	t.Parallel()

	m, db, tenant := SetupSystemManager(t, nil)
	ctx := testutils.CreateCtxWithTenant(tenant)
	ctx = testutils.InjectBusinessUserDataIntoContext(ctx, "test-user", []string{"test-group4"})
	r := sql.NewRepository(db)

	t.Run("Should error if user not in groups", func(t *testing.T) {
		keyConfig := testutils.NewKeyConfig(func(kc *model.KeyConfiguration) {})
		sys := testutils.NewSystem(
			func(s *model.System) {
				s.Status = cmkapi.SystemStatusFAILED
				s.KeyConfigurationID = new(keyConfig.ID)
			},
		)
		ctx := testutils.CreateCtxWithTenant(tenant)
		ctx = testutils.InjectBusinessUserDataIntoContext(ctx, "test-user", []string{uuid.NewString()})
		testutils.CreateTestEntities(ctx, t, r, sys)
		err := m.SendRecoveryActions(ctx, sys.ID, cmkapi.SystemRecoveryActionBodyActionCANCEL)
		assert.ErrorIs(t, err, manager.ErrKeyConfigurationNotAllowed)
	})

	t.Run("Should cancel action", func(t *testing.T) {
		key := testutils.NewKey(func(_ *model.Key) {})
		keyConfig := testutils.NewKeyConfig(func(kc *model.KeyConfiguration) {
			kc.PrimaryKeyID = &key.ID
		})
		sys := testutils.NewSystem(
			func(s *model.System) {
				s.Status = cmkapi.SystemStatusFAILED
				s.TargetKeyConfigurationID = &keyConfig.ID
			},
		)
		testutils.CreateTestEntities(
			ctx, t, r, key, keyConfig, sys, &model.Event{
				Identifier:         sys.ID.String(),
				PreviousItemStatus: string(cmkapi.SystemStatusCONNECTED),
				Data:               json.RawMessage("{}"),
			},
		)

		err := m.SendRecoveryActions(ctx, sys.ID, cmkapi.SystemRecoveryActionBodyActionCANCEL)
		assert.NoError(t, err)

		expected := *sys
		expected.Status = cmkapi.SystemStatusCONNECTED
		expected.TargetKeyConfigurationID = nil
		expected.Properties = nil

		sys = &model.System{ID: sys.ID}
		_, err = r.First(ctx, sys, *repo.NewQuery())
		assert.NoError(t, err)

		assert.Equal(t, expected, *sys)
	})

	t.Run("Should error on cancel if there are no previous actions", func(t *testing.T) {
		sys := testutils.NewSystem(
			func(s *model.System) {
				s.Status = cmkapi.SystemStatusFAILED
			},
		)

		err := m.SendRecoveryActions(ctx, sys.ID, cmkapi.SystemRecoveryActionBodyActionCANCEL)
		assert.ErrorIs(t, err, repo.ErrNotFound)
	})

	keyConfigID := uuid.New()
	key := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfigID
	})
	testGroup := testutils.NewGroup(
		func(g *model.Group) {
			g.IAMIdentifier = "test-group4"
		},
	)
	keyConfig := testutils.NewKeyConfig(
		func(k *model.KeyConfiguration) {
			k.ID = keyConfigID
			k.PrimaryKeyID = &key.ID
			k.AdminGroupID = testGroup.ID
			k.AdminGroup = *testGroup
		},
	)
	testutils.CreateTestEntities(ctx, t, r, key, keyConfig)

	t.Run("Should error on retry with system status not failed", func(t *testing.T) {
		groupIdentifier := uuid.NewString()
		ctx := testutils.InjectBusinessUserDataIntoContext(ctx, "test-user", []string{groupIdentifier})
		key := testutils.NewKey(func(k *model.Key) {
			k.State = cmkapi.KeyStateENABLED
		})

		testGroup := testutils.NewGroup(
			func(g *model.Group) {
				g.IAMIdentifier = groupIdentifier
			},
		)

		keyConfig := testutils.NewKeyConfig(func(kc *model.KeyConfiguration) {
			kc.PrimaryKeyID = new(key.ID)
			kc.AdminGroup = *testGroup
			kc.AdminGroupID = testGroup.ID
		})
		system := testutils.NewSystem(func(s *model.System) {
			s.KeyConfigurationID = new(keyConfig.ID)
		})
		testutils.CreateTestEntities(ctx, t, r, key, testGroup, keyConfig, system)

		_, err := m.LinkSystemAction(
			ctx, system.ID, cmkapi.SystemPatch{
				KeyConfigurationID: keyConfig.ID,
			},
		)
		assert.NoError(t, err)

		err = m.SendRecoveryActions(ctx, system.ID, cmkapi.SystemRecoveryActionBodyActionRETRY)
		assert.ErrorIs(t, err, manager.ErrRetryNonFailedSystem)
	})

	t.Run("Should error on retry without previous event", func(t *testing.T) {
		system := testutils.NewSystem(
			func(s *model.System) {
				s.Status = cmkapi.SystemStatusFAILED
			},
		)
		testutils.CreateTestEntities(ctx, t, r, system)

		err := m.SendRecoveryActions(ctx, system.ID, cmkapi.SystemRecoveryActionBodyActionRETRY)
		assert.ErrorIs(t, err, eventprocessor.ErrNoPreviousEvent)
	})

	sucessRetry := func(t *testing.T, ctx context.Context, system *model.System) {
		t.Helper()

		_, err := r.First(ctx, system, *repo.NewQuery())
		assert.NoError(t, err)

		// System set to processing on retry
		assert.Equal(t, cmkapi.SystemStatusPROCESSING, system.Status)
	}

	tests := []struct {
		name      string
		eventType eventprocessor.JobType
		f         func(t *testing.T, ctx context.Context, system *model.System)
	}{
		{
			name:      "should retry link event",
			eventType: eventprocessor.JobTypeSystemLink,
			f:         sucessRetry,
		},
		{
			name:      "should retry switch event",
			eventType: eventprocessor.JobTypeSystemSwitch,
			f:         sucessRetry,
		},
		{
			name:      "should retry unlink event",
			eventType: eventprocessor.JobTypeSystemUnlink,
			f:         sucessRetry,
		},
		{
			name:      "should fail on second retry",
			eventType: eventprocessor.JobTypeSystemUnlink,
			f: func(t *testing.T, ctx context.Context, system *model.System) {
				t.Helper()

				err := m.SendRecoveryActions(ctx, system.ID, cmkapi.SystemRecoveryActionBodyActionRETRY)
				assert.ErrorIs(t, err, manager.ErrRetryNonFailedSystem)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			system := testutils.NewSystem(
				func(s *model.System) {
					s.Status = cmkapi.SystemStatusFAILED
				},
			)
			testutils.CreateTestEntities(ctx, t, r, system)
			// Represent task failure
			err := r.Create(
				ctx, &model.Event{
					Identifier: system.ID.String(),
					Type:       tt.eventType.String(),
					Data:       []byte("{}"),
				},
			)
			assert.NoError(t, err)
			err = db.WithTenant(
				ctx, "orbital", func(tx *multitenancy.DB) error {
					job := orbital.Job{
						ID:         stduuid.New(),
						ExternalID: system.ID.String(),
						Data:       []byte("{}"),
						Type:       tt.eventType.String(),
						Status:     orbital.JobStatusFailed,
					}

					return tx.Table("jobs").Create(&job).Error
				},
			)
			assert.NoError(t, err)
			err = m.SendRecoveryActions(ctx, system.ID, cmkapi.SystemRecoveryActionBodyActionRETRY)
			assert.NoError(t, err)
			tt.f(t, ctx, system)
		})
	}
}

func TestSelectEvent(t *testing.T) {
	t.Parallel()

	m, db, tenant := SetupSystemManager(t, nil)
	ctx := testutils.CreateCtxWithTenant(tenant)
	ctx = testutils.InjectBusinessUserDataIntoContext(ctx, "test-user", []string{"test-group"})
	r := sql.NewRepository(db)

	t.Run("Should LINK if new system", func(t *testing.T) {
		keyConfig := testutils.NewKeyConfig(
			func(k *model.KeyConfiguration) {},
		)

		testutils.CreateTestEntities(ctx, t, r, keyConfig)
		system := testutils.NewSystem(func(_ *model.System) {})
		event, err := m.SelectEvent(ctx, system, keyConfig)
		assert.Equal(t, eventprocessor.JobTypeSystemLink.String(), event.Name)
		assert.NoError(t, err)
	})

	t.Run("Should send SWITCH if the old key config doesnt match new key config", func(t *testing.T) {
		// given
		oldKeyConfigID := uuid.New()
		key := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = oldKeyConfigID
		})
		oldKeyConfig := testutils.NewKeyConfig(func(k *model.KeyConfiguration) {
			k.PrimaryKeyID = &key.ID
		})
		newKeyConfig := testutils.NewKeyConfig(func(k *model.KeyConfiguration) {})
		testutils.CreateTestEntities(ctx, t, r, key, oldKeyConfig, newKeyConfig)

		system := testutils.NewSystem(func(s *model.System) {
			s.KeyConfigurationID = &oldKeyConfig.ID
		})

		// when
		event, err := m.SelectEvent(ctx, system, newKeyConfig)

		// then
		assert.Equal(t, eventprocessor.JobTypeSystemSwitch.String(), event.Name)
		assert.NoError(t, err)
	})

	t.Run("Should send LINK if old key config same as new", func(t *testing.T) {
		// given
		keyConfig := testutils.NewKeyConfig(
			func(k *model.KeyConfiguration) {
			},
		)
		testutils.CreateTestEntities(ctx, t, r, keyConfig)

		system := testutils.NewSystem(
			func(s *model.System) {
				s.KeyConfigurationID = &keyConfig.ID
			},
		)

		// when
		event, err := m.SelectEvent(ctx, system, keyConfig)

		// then
		assert.Equal(t, eventprocessor.JobTypeSystemLink.String(), event.Name)
		assert.NoError(t, err)
	})
}

func TestLinkSystemAction(t *testing.T) {
	t.Parallel()

	m, db, tenant := SetupSystemManager(t, nil)
	ctx := testutils.CreateCtxWithTenant(tenant)
	ctx = testutils.InjectBusinessUserDataIntoContext(ctx, "test-user", []string{"test-group"})
	r := sql.NewRepository(db)

	keyConfigID := uuid.New()
	keyConfigID2 := uuid.New()
	key := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfigID
	})
	key2 := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfigID2
	})
	testGroup := testutils.NewGroup(
		func(g *model.Group) {
			g.IAMIdentifier = "test-group"
		},
	)
	keyConfig := testutils.NewKeyConfig(
		func(k *model.KeyConfiguration) {
			k.PrimaryKeyID = &key.ID
			k.ID = keyConfigID
			k.AdminGroupID = testGroup.ID
			k.AdminGroup = *testGroup
		},
	)
	keyConfig2 := testutils.NewKeyConfig(
		func(k *model.KeyConfiguration) {
			k.ID = keyConfigID2
			k.PrimaryKeyID = &key2.ID
			k.AdminGroupID = testGroup.ID
			k.AdminGroup = *testGroup
		},
	)

	allSystems := []*model.System{
		testutils.NewSystem(
			func(s *model.System) {
				s.KeyConfigurationID = &keyConfig.ID
			},
		),
		testutils.NewSystem(
			func(s *model.System) {
				s.KeyConfigurationID = &keyConfig.ID
				s.Status = cmkapi.SystemStatusFAILED
			},
		),
		testutils.NewSystem(
			func(s *model.System) {
				s.KeyConfigurationID = &keyConfig.ID
				s.Status = cmkapi.SystemStatusPROCESSING
			},
		),
	}

	testutils.CreateTestEntities(ctx, t, r, key, key2, keyConfig, keyConfig2)

	for i := range allSystems {
		testutils.CreateTestEntities(ctx, t, r, allSystems[i])
	}

	system := allSystems[0]
	systemFailed := allSystems[1]
	systemProcessing := allSystems[2]

	t.Run("Should update system link", func(t *testing.T) {
		expected := system
		expected.Status = cmkapi.SystemStatusPROCESSING
		expected.KeyConfigurationName = &keyConfig.Name
		expected.TargetKeyConfigurationID = &keyConfig.ID

		actualSystem, err := m.LinkSystemAction(
			ctx, system.ID, cmkapi.SystemPatch{
				KeyConfigurationID: keyConfig.ID,
			},
		)

		assert.NoError(t, err)
		assert.Equal(t, expected, actualSystem)
	})

	t.Run("Should not be able to update system in failed state", func(t *testing.T) {
		_, err := m.LinkSystemAction(
			ctx, systemFailed.ID, cmkapi.SystemPatch{
				KeyConfigurationID: keyConfig.ID,
			},
		)

		assert.ErrorIs(t, err, manager.ErrLinkSystemProcessingOrFailed)
	})

	t.Run("Should not be able to update system in processing state", func(t *testing.T) {
		_, err := m.LinkSystemAction(
			ctx, systemProcessing.ID, cmkapi.SystemPatch{
				KeyConfigurationID: keyConfig.ID,
			},
		)

		assert.ErrorIs(t, err, manager.ErrLinkSystemProcessingOrFailed)
	})

	t.Run("Should fail on updating non-existing system", func(t *testing.T) {
		id := uuid.New()
		actualSystem, err := m.LinkSystemAction(ctx, id, cmkapi.SystemPatch{KeyConfigurationID: keyConfig.ID})

		assert.Nil(t, actualSystem)
		assert.ErrorIs(t, err, manager.ErrGettingSystemByID)
	})

	t.Run("Should fail on updating system", func(t *testing.T) {
		forced := testutils.NewDBErrorForced(db, ErrForced).WithUpdate()
		forced.WithUpdate().Register()
		t.Cleanup(
			func() {
				forced.Unregister()
			},
		)

		actualSystem, err := m.LinkSystemAction(
			ctx, system.ID, cmkapi.SystemPatch{
				KeyConfigurationID: keyConfig.ID,
			},
		)

		assert.Nil(t, actualSystem)
		assert.ErrorIs(t, err, manager.ErrUpdateSystem)
	})

	tests := []struct {
		name           string
		setupKeyConfig func(group *model.Group) (*model.KeyConfiguration, *model.Key)
	}{
		{
			name: "Should fail link without pkey",
			setupKeyConfig: func(group *model.Group) (*model.KeyConfiguration, *model.Key) {
				return testutils.NewKeyConfig(func(kc *model.KeyConfiguration) {
					kc.PrimaryKeyID = nil
					kc.AdminGroupID = group.ID
					kc.AdminGroup = *group
				}), testutils.NewKey(func(_ *model.Key) {})
			},
		},
		{
			name: "Should fail link pkey disabled",
			setupKeyConfig: func(group *model.Group) (*model.KeyConfiguration, *model.Key) {
				keyConfigID := uuid.New()
				key := testutils.NewKey(func(k *model.Key) {
					k.State = cmkapi.KeyStateDISABLED
					k.KeyConfigurationID = keyConfigID
				})
				return testutils.NewKeyConfig(func(kc *model.KeyConfiguration) {
					kc.ID = keyConfigID
					kc.PrimaryKeyID = &key.ID
					kc.AdminGroupID = group.ID
					kc.AdminGroup = *group
				}), key
			},
		},
		{
			name: "Should fail link pkey forbidden",
			setupKeyConfig: func(group *model.Group) (*model.KeyConfiguration, *model.Key) {
				keyConfigID := uuid.New()
				key := testutils.NewKey(func(k *model.Key) {
					k.State = cmkapi.KeyStateFORBIDDEN
					k.KeyConfigurationID = keyConfigID
				})
				return testutils.NewKeyConfig(func(kc *model.KeyConfiguration) {
					kc.ID = keyConfigID
					kc.PrimaryKeyID = new(key.ID)
					kc.AdminGroupID = group.ID
					kc.AdminGroup = *group
				}), key
			},
		},
		{
			name: "Should fail link pkey unknown",
			setupKeyConfig: func(group *model.Group) (*model.KeyConfiguration, *model.Key) {
				keyConfigID := uuid.New()
				key := testutils.NewKey(func(k *model.Key) {
					k.State = cmkapi.KeyStateUNKNOWN
					k.KeyConfigurationID = keyConfigID
				})
				return testutils.NewKeyConfig(func(kc *model.KeyConfiguration) {
					kc.ID = keyConfigID
					kc.PrimaryKeyID = new(key.ID)
					kc.AdminGroupID = group.ID
					kc.AdminGroup = *group
				}), key
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, db, tenant := SetupSystemManager(t, nil)
			ctx := testutils.CreateCtxWithTenant(tenant)
			ctx = testutils.InjectBusinessUserDataIntoContext(ctx, "test-user", []string{"test-group"})

			r := sql.NewRepository(db)
			testGroup := testutils.NewGroup(
				func(g *model.Group) {
					g.IAMIdentifier = "test-group"
				},
			)

			keyConfig, key := tt.setupKeyConfig(testGroup)
			system := testutils.NewSystem(
				func(s *model.System) {
					s.KeyConfigurationID = &keyConfig.ID
					s.KeyConfigurationName = &keyConfig.Name
				},
			)

			testutils.CreateTestEntities(ctx, t, r, system, key, keyConfig)
			_, err := m.LinkSystemAction(
				ctx, system.ID, cmkapi.SystemPatch{
					KeyConfigurationID: keyConfig.ID,
				},
			)

			if keyConfig.PrimaryKeyID == nil {
				assert.ErrorIs(t, err, manager.ErrSystemActionNoPrimaryKey)
			} else {
				assert.ErrorIs(t, err, manager.ErrKeyIsNotEnabled)
			}
		})
	}
}

func TestUnlinkSystemAction(t *testing.T) {
	t.Parallel()

	logger := testutils.SetupLoggerWithBuffer()
	systemService := systems.NewFakeService(logger)
	_, grpcClient := testutils.NewGRPCSuite(
		t,
		func(s *grpc.Server) {
			systemgrpc.RegisterServiceServer(s, systemService)
		},
	)

	clientsFactory, err := clients.NewFactory(
		&config.Config{
			Services: config.Services{
				Registry: &commoncfg.GRPCClient{
					Enabled: true,
					Address: grpcClient.Target(),
					SecretRef: &commoncfg.SecretRef{
						Type: commoncfg.InsecureSecretType,
					},
				},
			},
		},
	)
	assert.NoError(t, err)
	t.Cleanup(
		func() {
			assert.NoError(t, clientsFactory.Close())
		},
	)

	m, db, tenant := SetupSystemManager(t, clientsFactory)
	ctx := testutils.CreateCtxWithTenant(tenant)
	ctx = testutils.InjectBusinessUserDataIntoContext(ctx, "test-user", []string{"test-group2"})
	r := sql.NewRepository(db)

	testGroup := testutils.NewGroup(
		func(g *model.Group) {
			g.IAMIdentifier = "test-group2"
		},
	)

	keyConfigID := uuid.New()
	key := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfigID
	})
	keyConfig := testutils.NewKeyConfig(
		func(k *model.KeyConfiguration) {
			k.ID = keyConfigID
			k.PrimaryKeyID = &key.ID
			k.AdminGroupID = testGroup.ID
			k.AdminGroup = *testGroup
		},
	)
	region := regionpb.Region_REGION_EU.String()
	sysType := "SYSTEM"

	testutils.CreateTestEntities(ctx, t, r, key, keyConfig)

	t.Run("Should delete system link - state failed", func(t *testing.T) {
		systemUnderTest := &model.System{
			ID:                 uuid.New(),
			Identifier:         uuid.New().String(),
			KeyConfigurationID: &keyConfig.ID,
			Region:             region,
			Type:               sysType,
			Status:             cmkapi.SystemStatusFAILED,
		}
		testutils.CreateTestEntities(ctx, t, r, systemUnderTest)
		registerSystem(
			ctx, t, systemService, systemUnderTest.Identifier, systemUnderTest.Region, systemUnderTest.Type,
		)
		err := m.UnlinkSystemAction(ctx, systemUnderTest.ID, "")
		assert.NoError(t, err)
	})

	t.Run("Should not delete system link blocked state connecting", func(t *testing.T) {
		systemUnderTest := &model.System{
			ID:                 uuid.New(),
			Identifier:         uuid.New().String(),
			KeyConfigurationID: &keyConfig.ID,
			Region:             region,
			Type:               sysType,
			Status:             cmkapi.SystemStatusPROCESSING,
		}
		testutils.CreateTestEntities(ctx, t, r, systemUnderTest)
		registerSystem(
			ctx, t, systemService, systemUnderTest.Identifier, systemUnderTest.Region, systemUnderTest.Type,
		)
		err := m.UnlinkSystemAction(ctx, systemUnderTest.ID, "")
		assert.ErrorIs(t, err, manager.ErrUnlinkSystemProcessing)
	})

	t.Run("Should error on delete system link with empty keyConfigurationID", func(t *testing.T) {
		system := &model.System{
			ID:                 uuid.New(),
			Identifier:         uuid.NewString(),
			Region:             "us-west-2",
			Type:               "SYSTEM",
			KeyConfigurationID: nil,
		}
		err := r.Create(ctx, system)
		assert.NoError(t, err)

		err = m.UnlinkSystemAction(ctx, system.ID, "")
		assert.ErrorIs(t, err, manager.ErrUpdateSystem)
	})

	t.Run("Should error on delete system link with non-existing system", func(t *testing.T) {
		system := &model.System{
			ID:                 uuid.New(),
			Identifier:         uuid.New().String(),
			KeyConfigurationID: nil,
		}
		err := m.UnlinkSystemAction(ctx, system.ID, "")
		assert.ErrorIs(t, err, manager.ErrGettingSystemByID)
	})
}

func TestRefreshSystems(t *testing.T) {
	t.Parallel()

	logger := testutils.SetupLoggerWithBuffer()
	systemService := systems.NewFakeService(logger)
	_, grpcClient := testutils.NewGRPCSuite(
		t,
		func(s *grpc.Server) {
			systemgrpc.RegisterServiceServer(s, systemService)
		},
	)

	clientsFactory, err := clients.NewFactory(
		&config.Config{
			Services: config.Services{
				Registry: &commoncfg.GRPCClient{
					Enabled: true,
					Address: grpcClient.Target(),
					SecretRef: &commoncfg.SecretRef{
						Type: commoncfg.InsecureSecretType,
					},
				},
			},
			ContextModels: config.ContextModels{
				System: config.System{
					Type: config.SystemProperty{
						Enum: []string{"system", "subaccount"},
					},
				},
			},
		},
	)
	assert.NoError(t, err)
	t.Cleanup(
		func() {
			assert.NoError(t, clientsFactory.Close())
		},
	)

	m, db, tenant := SetupSystemManager(t, clientsFactory)
	ctx := testutils.CreateCtxWithTenant(tenant)
	ctx = testutils.InjectBusinessUserDataIntoContext(ctx, "test-user", []string{"test-group"})
	r := sql.NewRepository(db)

	existingSystem := &model.System{
		ID:         uuid.New(),
		Identifier: uuid.New().String(),
		Region:     regionpb.Region_REGION_EU.String(),
		Type:       "SYSTEM",
	}
	testutils.CreateTestEntities(ctx, t, r, existingSystem)

	t.Run("No systems in registry - systems in DB deleted", func(t *testing.T) {
		// Act
		m.RefreshSystemsData(ctx)
		// Verify

		count, err := r.Count(
			ctx, &model.System{}, *repo.NewQuery().Where(
				repo.NewCompositeKeyGroup(
					repo.NewCompositeKey().
						Where(
							repo.IdentifierField, existingSystem.Identifier,
						),
				),
			),
		)
		assert.NoError(t, err)
		assert.Equal(t, 0, count)
	})

	t.Run("No systems for current tenant in registry - systems in DB deleted", func(t *testing.T) {
		// Prepare
		foreignSystem := &model.System{
			ID:         uuid.New(),
			Identifier: uuid.New().String(),
			Region:     regionpb.Region_REGION_US.String(),
			Type:       "SYSTEM",
		}
		registerSystem(
			ctx, t, systemService, foreignSystem.Identifier, foreignSystem.Region, foreignSystem.Type,
			func(req *systemgrpc.RegisterSystemRequest) {
				req.TenantId = "OtherTenant"
			},
		)
		// Act
		m.RefreshSystemsData(ctx)
		// Verify

		count, err := r.Count(ctx, &model.System{}, *repo.NewQuery())
		assert.NoError(t, err)
		assert.Equal(t, 0, count)
	})

	t.Run("System from different tenant is not created, as it is not returned by registry", func(t *testing.T) {
		// Prepare
		externalID := uuid.NewString()
		registerSystem(
			ctx, t, systemService, externalID, regionpb.Region_REGION_EU.String(),
			"SYSTEM",
			func(req *systemgrpc.RegisterSystemRequest) {
				req.TenantId = "DIFFERENT_TENANT"
			},
		)
		// Act
		m.RefreshSystemsData(ctx)
		// Verify
		sys := &model.System{}
		found, err := r.First(
			ctx,
			sys,
			*repo.NewQuery().Where(
				repo.NewCompositeKeyGroup(
					repo.NewCompositeKey().
						Where(repo.IdentifierField, externalID),
				),
			),
		)
		assert.False(t, found)
		assert.Error(t, err)
	})

	t.Run("New system returned by the registry with empty SIS metadata", func(t *testing.T) {
		externalID := uuid.New().String()
		region := regionpb.Region_REGION_US.String()
		systemType := "SUBACCOUNT"
		registerSystem(
			ctx, t, systemService, externalID, region, systemType,
			func(req *systemgrpc.RegisterSystemRequest) {
				req.TenantId = tenant
			},
		)
		require.True(t, m.RefreshSystemsData(ctx))

		count, err := r.Count(ctx, &model.System{}, *repo.NewQuery())
		assert.NoError(t, err)
		assert.Equal(t, 1, count)

		foundSystem := &model.System{}
		_, err = r.First(
			ctx,
			foundSystem,
			*repo.NewQuery().Where(
				repo.NewCompositeKeyGroup(
					repo.NewCompositeKey().
						Where(repo.IdentifierField, externalID),
				),
			),
		)
		assert.NoError(t, err)
		assert.Equal(t, externalID, foundSystem.Identifier)
		assert.Equal(t, systemType, foundSystem.Type)
		assert.Equal(t, region, foundSystem.Region)
	})

	t.Run("Same System in a different region returned by the registry - two different systems in DB", func(t *testing.T) {
		// Prepare
		testutils.CreateTestEntities(ctx, t, r, existingSystem)

		existingSystemsCount, _ := r.Count(ctx, &model.System{}, *repo.NewQuery())
		registerSystem(
			ctx, t, systemService, existingSystem.Identifier, existingSystem.Region, existingSystem.Type,
			func(req *systemgrpc.RegisterSystemRequest) {
				req.TenantId = tenant
			},
		)

		externalID := uuid.New().String()
		region := regionpb.Region_REGION_US.String()
		systemType := "SUBACCOUNT"
		registerSystem(
			ctx, t, systemService, externalID, region, systemType,
			func(req *systemgrpc.RegisterSystemRequest) {
				req.TenantId = tenant
			},
		)
		require.True(t, m.RefreshSystemsData(ctx))

		count, err := r.Count(ctx, &model.System{}, *repo.NewQuery())
		assert.NoError(t, err)
		assert.Equal(t, existingSystemsCount+1, count)

		var allSystems []*model.System
		err = r.List(ctx, &model.System{}, &allSystems, *repo.NewQuery())
		assert.NoError(t, err)

		for _, sys := range allSystems {
			if sys.Identifier == existingSystem.Identifier {
				if sys.Region == existingSystem.Region {
					assert.Equal(t, existingSystem.Type, sys.Type)
					assert.Equal(t, existingSystem.ID, sys.ID)
				} else {
					assert.Equal(t, region, sys.Region)
					assert.Equal(t, systemType, sys.Type)
					assert.NotEqual(t, existingSystem.ID, sys.ID)
				}
			}
		}
	})
}

func TestGetFilters(t *testing.T) {
	t.Parallel()

	groupID := uuid.NewString()
	m, db, tenant := SetupSystemManager(t, nil)
	ctx := testutils.CreateCtxWithTenant(tenant)
	ctx = testutils.InjectBusinessUserDataIntoContext(ctx, "test-user",
		[]string{groupID})
	r := sql.NewRepository(db)

	testGroup := testutils.NewGroup(func(g *model.Group) {
		g.IAMIdentifier = groupID
	})

	testGroup1 := testutils.NewGroup(func(g *model.Group) {
		g.IAMIdentifier = uuid.NewString()
	})

	keyConfig1 := testutils.NewKeyConfig(func(k *model.KeyConfiguration) {
		k.Name = "kcName1"
		k.AdminGroup = *testGroup
	})
	keyConfig2 := testutils.NewKeyConfig(func(k *model.KeyConfiguration) {
		k.Name = "kcName2"
		k.AdminGroup = *testGroup1
	})

	system1 := testutils.NewSystem(func(s *model.System) {
		s.Type = "SYSTEM"
		s.Region = "region1"
		s.KeyConfigurationID = &keyConfig1.ID
	})

	system2 := testutils.NewSystem(func(s *model.System) {
		s.Type = "SUBACCOUNT"
		s.Region = "region2"
		s.KeyConfigurationID = &keyConfig2.ID
	})

	// Repeated type and region, should not create new entries
	system3 := testutils.NewSystem(func(s *model.System) {
		s.Type = "SYSTEM"
		s.Region = "region1"
		s.KeyConfigurationID = &keyConfig1.ID
	})

	testutils.CreateTestEntities(ctx, t, r, keyConfig1, keyConfig2, system1, system2, system3)

	t.Run("Should get filters", func(t *testing.T) {
		filters, err := m.GetFilters(ctx)
		assert.NoError(t, err)

		assert.Len(t, *filters.Type, 2)
		assert.Contains(t, *filters.Type, system1.Type)
		assert.Contains(t, *filters.Type, system2.Type)

		assert.Len(t, *filters.Region, 2)
		assert.Contains(t, *filters.Region, system1.Region)
		assert.Contains(t, *filters.Region, system2.Region)

		assert.Len(t, *filters.KeyConfigurationName, 2)
		assert.Contains(t, *filters.KeyConfigurationName, keyConfig1.Name)
		assert.Contains(t, *filters.KeyConfigurationName, keyConfig2.Name)
	})
}
