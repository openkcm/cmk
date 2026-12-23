package manager_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/openkcm/common-sdk/pkg/commoncfg"
	"github.com/openkcm/plugin-sdk/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	tenantpb "github.com/openkcm/api-sdk/proto/kms/api/cmk/registry/tenant/v1"

	cmkapi "github.com/openkcm/cmk/internal/api/cmk/generated"
	"github.com/openkcm/cmk/internal/config"
	"github.com/openkcm/cmk/internal/constants"
	"github.com/openkcm/cmk/internal/manager"
	"github.com/openkcm/cmk/internal/model"
	"github.com/openkcm/cmk/internal/multitenancy"
	"github.com/openkcm/cmk/internal/pluginregistry/service/api/keystoremanagement"
	"github.com/openkcm/cmk/internal/repo"
	"github.com/openkcm/cmk/internal/repo/sql"
	"github.com/openkcm/cmk/internal/testutils"
	"github.com/openkcm/cmk/internal/testutils/testplugins"
)

var ErrForced = errors.New("forced")

func SetupTenantConfigManager(t *testing.T, opts ...testplugins.RegistryOption) (*manager.TenantConfigManager,
	*multitenancy.DB, string,
) {
	t.Helper()

	db, tenants, _ := testutils.NewTestDB(t, testutils.TestDBConfig{})

	r := sql.NewRepository(db)
	svcRegistry := testutils.NewTestPlugins(opts...)

	cfg := &config.Config{
		Certificates: config.Certificates{
			RootCertURL:  TestCertURL,
			ValidityDays: config.MinCertificateValidityDays,
		},
	}
	tenantManager := manager.NewTenantConfigManager(r, svcRegistry, cfg, nil, manager.NewFeatureFlags(nil, nil, nil), manager.NewSystemGroup(r))

	return tenantManager, db, tenants[0]
}

// SetupTenantConfigManagerWithRole creates a test tenant with a specific role
func SetupTenantConfigManagerWithRole(t *testing.T, role string, opts ...testplugins.RegistryOption) (*manager.TenantConfigManager,
	*multitenancy.DB, string,
) {
	t.Helper()

	db, tenants, _ := testutils.NewTestDB(t, testutils.TestDBConfig{}, testutils.WithTenantRole(model.TenantRole(role)))

	r := sql.NewRepository(db)
	svcRegistry := testutils.NewTestPlugins(opts...)
	tenantManager := manager.NewTenantConfigManager(r, svcRegistry, nil, nil, nil, nil)

	return tenantManager, db, tenants[0]
}

func TestNewTenantConfigManager(t *testing.T) {
	t.Parallel()

	m, _, _ := SetupTenantConfigManager(t)

	assert.NotNil(t, m)
}

// TestGetDefaultKeystore tests the GetDefaultKeystore method
func TestGetDefaultKeystore(t *testing.T) {
	t.Parallel()

	t.Run("DefaultKeystore tenant config not exists, get from pool", func(t *testing.T) {
		// Arrange
		configManager, db, tenant := SetupTenantConfigManager(t)
		// Add a keystore configuration to the pool
		ctx := testutils.CreateCtxWithTenant(tenant)
		r := sql.NewRepository(db)

		// Create a fresh keystore config for this test to avoid pollution from other tests
		expectedLocalityID := uuid.NewString()
		localKsConfig := testutils.NewKeystore(func(k *model.Keystore) {
			keystoreConfig := testutils.NewKeystoreConfig(func(cfg *model.KeystoreConfig) {
				cfg.RoleManagementConfig.LocalityID = expectedLocalityID
			})
			configBytes, marshalErr := json.Marshal(keystoreConfig)
			assert.NoError(t, marshalErr)
			k.Config = configBytes
		})
		testutils.CreateTestEntities(ctx, t, r, localKsConfig)

		// Act
		keystore, err := configManager.GetKeystoreConfig(ctx)

		// Assert
		assert.NoError(t, err)
		assert.NotNil(t, keystore)
		assert.Equal(t, expectedLocalityID, keystore.RoleManagementConfig.LocalityID)
		assert.NotEmpty(t, keystore.RoleManagementConfig.CommonName)
		assert.NotEmpty(t, keystore.RoleManagementConfig.AccessData)
	})

	t.Run("Config Exists", func(t *testing.T) {
		// Arrange
		configManager, _, tenant := SetupTenantConfigManager(t)
		ctx := testutils.CreateCtxWithTenant(tenant)

		err := configManager.SetKeystoreConfig(ctx, &model.KeystoreConfig{
			RoleManagementConfig: model.ManagementConfig{
				LocalityID: testutils.TestLocalityID,
				CommonName: testutils.TestDefaultKeystoreCommonName,
				AccessData: model.KeystoreAccessData{
					"roleArn":        testutils.TestRoleArn,
					"trustAnchorArn": testutils.TestTrustAnchorArn,
					"profileArn":     testutils.TestProfileArn,
				},
			},
		})
		assert.NoError(t, err)

		// Act
		keystore, err := configManager.GetKeystoreConfig(testutils.CreateCtxWithTenant(tenant))

		// Assert
		assert.NoError(t, err)
		assert.Equal(t, testutils.TestLocalityID, keystore.RoleManagementConfig.LocalityID)
		assert.Equal(t, testutils.TestDefaultKeystoreCommonName, keystore.RoleManagementConfig.CommonName)
		assert.Equal(t, testutils.TestRoleArn, keystore.RoleManagementConfig.AccessData["roleArn"])
		assert.Equal(t, testutils.TestTrustAnchorArn, keystore.RoleManagementConfig.AccessData["trustAnchorArn"])
		assert.Equal(t, testutils.TestProfileArn, keystore.RoleManagementConfig.AccessData["profileArn"])
	})
}

func TestSetDefaultKeystore(t *testing.T) {
	t.Parallel()

	t.Run("DefaultKeystore tenant config not exists, set default keystore", func(t *testing.T) {
		// Arrange
		configManager, _, tenant := SetupTenantConfigManager(t)
		ctx := testutils.CreateCtxWithTenant(tenant)

		// Act
		err := configManager.SetTenantConfig(
			ctx,
			testutils.NewKeystoreConfig(func(_ *model.KeystoreConfig) {}),
		)

		// Assert
		assert.NoError(t, err)
		keystore, err := configManager.GetKeystoreConfig(ctx)
		assert.NoError(t, err)

		assert.Equal(t, testutils.TestLocalityID, keystore.RoleManagementConfig.LocalityID)
		assert.Equal(t, testutils.TestDefaultKeystoreCommonName, keystore.RoleManagementConfig.CommonName)
		assert.Equal(t, testutils.TestRoleArn, keystore.RoleManagementConfig.AccessData["roleArn"])
		assert.Equal(t, testutils.TestTrustAnchorArn, keystore.RoleManagementConfig.AccessData["trustAnchorArn"])
		assert.Equal(t, testutils.TestProfileArn, keystore.RoleManagementConfig.AccessData["profileArn"])
	})

	t.Run("Update existing default keystore config", func(t *testing.T) {
		// Arrange
		configManager, _, tenant := SetupTenantConfigManager(t)
		ctx := testutils.CreateCtxWithTenant(tenant)
		err := configManager.SetTenantConfig(
			ctx,
			testutils.NewKeystoreConfig(func(_ *model.KeystoreConfig) {}),
		)
		assert.NoError(t, err)

		newLocalityID := uuid.NewString()
		newRoleArn := "arn:aws:iam::123456789012:role/ExampleRoleUpdated"
		newTrustAnchorID := "arn:aws:rolesanywhere:eu-west-2:123456789012:trust-anchor/" + uuid.NewString()
		newProfileArn := "arn:aws:rolesanywhere:eu-west-2:123456789012:profile/" + uuid.NewString()

		// Act
		err = configManager.SetTenantConfig(ctx, testutils.NewKeystoreConfig(func(kc *model.KeystoreConfig) {
			kc.RoleManagementConfig.LocalityID = newLocalityID
			kc.RoleManagementConfig.CommonName = testutils.TestDefaultKeystoreCommonName
			kc.RoleManagementConfig.AccessData = map[string]any{
				"roleArn":        newRoleArn,
				"trustAnchorArn": newTrustAnchorID,
				"profileArn":     newProfileArn,
			}
		}))

		// Assert
		assert.NoError(t, err)
		keystore, err := configManager.GetKeystoreConfig(ctx)
		assert.NoError(t, err)
		assert.NotNil(t, keystore)

		assert.Equal(t, newLocalityID, keystore.RoleManagementConfig.LocalityID)
		assert.Equal(t, testutils.TestDefaultKeystoreCommonName, keystore.RoleManagementConfig.CommonName)
		assert.Equal(t, newRoleArn, keystore.RoleManagementConfig.AccessData["roleArn"])
		assert.Equal(t, newTrustAnchorID, keystore.RoleManagementConfig.AccessData["trustAnchorArn"])
		assert.Equal(t, newProfileArn, keystore.RoleManagementConfig.AccessData["profileArn"])
	})
}

func TestGetTenantsKeystore(t *testing.T) {
	t.Parallel()

	t.Run("Should get tenant keystores with hyok", func(t *testing.T) {
		m, _, tenant := SetupTenantConfigManager(t,
			testplugins.WithKeyManagement(testplugins.Name, testplugins.NewTestKeyManagement(true, false)))
		res, err := m.GetTenantsKeystores(testutils.CreateCtxWithTenant(tenant))
		assert.NoError(t, err)
		// flags == nil → backward-compat: HYOK ungated, so provider is returned
		assert.NotEmpty(t, res.HYOK)
	})

	t.Run("Should get tenant keystores with no hyok providers", func(t *testing.T) {
		m, _, tenant := SetupTenantConfigManager(t,
			testplugins.WithKeyManagement(testplugins.Name, testplugins.NewTestKeyManagement(false, true)))
		res, err := m.GetTenantsKeystores(testutils.CreateCtxWithTenant(tenant))
		assert.NoError(t, err)
		assert.Empty(t, res.HYOK)
		assert.False(t, res.AllowBYOK)
	})

	t.Run("Should keep BYOK disabled when feature gate is missing", func(t *testing.T) {
		m, _, tenant := SetupTenantConfigManager(t)
		res, err := m.GetTenantsKeystores(testutils.CreateCtxWithTenant(tenant))
		assert.NoError(t, err)
		assert.False(t, res.AllowBYOK)
	})

	t.Run("Should enable BYOK when enable_byok_test flag is true", func(t *testing.T) {
		_, db, tenant := SetupTenantConfigManager(t)
		r := sql.NewRepository(db)
		m := manager.NewTenantConfigManager(r, testutils.NewTestPlugins(), flagsEnabledCfg(), nil,
			newTestFlags(flagsEnabledCfg(), testutils.NewTestPlugins(), map[string]bool{"enable_byok_test": true}), nil)
		res, err := m.GetTenantsKeystores(testutils.CreateCtxWithTenant(tenant))
		assert.NoError(t, err)
		assert.True(t, res.AllowBYOK)
	})

	t.Run("BYOK allowed, no stored keystore: regions from config", func(t *testing.T) {
		_, db, tenant := SetupTenantConfigManager(t)
		r := sql.NewRepository(db)

		cfg := &config.Config{
			KeystorePool: config.KeystorePool{
				SupportedRegions: testutils.SupportedRegionsSlice(),
				DefaultRegion:    "eu-west-1",
			},
		}
		cfg.FeatureFlags.Enabled = true
		m := manager.NewTenantConfigManager(r, testutils.NewTestPlugins(), cfg, nil,
			newTestFlags(cfg, testutils.NewTestPlugins(), map[string]bool{"enable_byok_test": true}), nil)
		res, err := m.GetTenantsKeystores(testutils.CreateCtxWithTenant(tenant))
		assert.NoError(t, err)
		assert.Equal(t, testutils.SupportedRegions, res.BYOK.SupportedRegions)
		assert.Equal(t, cfg.KeystorePool.DefaultRegion, res.BYOK.DefaultRegion)
	})

	t.Run("BYOK disabled, no stored keystore", func(t *testing.T) {
		_, db, tenant := SetupTenantConfigManager(t)
		r := sql.NewRepository(db)
		m := manager.NewTenantConfigManager(r, nil, &config.Config{}, nil, manager.NewFeatureFlags(nil, nil, nil), nil)
		res, err := m.GetTenantsKeystores(testutils.CreateCtxWithTenant(tenant))
		assert.NoError(t, err)
		assert.Nil(t, res.BYOK.SupportedRegions)
	})

	t.Run("BYOK allowed, no regions configured", func(t *testing.T) {
		_, db, tenant := SetupTenantConfigManager(t)
		m := manager.NewTenantConfigManager(sql.NewRepository(db), testutils.NewTestPlugins(), flagsEnabledCfg(), nil,
			newTestFlags(flagsEnabledCfg(), testutils.NewTestPlugins(), map[string]bool{"enable_byok_test": true}), nil)
		res, err := m.GetTenantsKeystores(testutils.CreateCtxWithTenant(tenant))
		assert.NoError(t, err)
		assert.Empty(t, res.BYOK.SupportedRegions)
	})

	t.Run("stored keystore: regions from config", func(t *testing.T) {
		configManager, db, tenant := SetupTenantConfigManager(t)
		ctx := testutils.CreateCtxWithTenant(tenant)

		err := configManager.SetKeystoreConfig(ctx, testutils.NewKeystoreConfig(func(k *model.KeystoreConfig) {
			k.SupportedRegions = testutils.SupportedRegions
		}))
		assert.NoError(t, err)

		cfg := &config.Config{
			KeystorePool: config.KeystorePool{
				SupportedRegions: testutils.SupportedRegionsSlice(),
				DefaultRegion:    "eu-west-1",
			},
		}
		cfg.FeatureFlags.Enabled = true
		m := manager.NewTenantConfigManager(sql.NewRepository(db), testutils.NewTestPlugins(), cfg, nil,
			newTestFlags(cfg, testutils.NewTestPlugins(), map[string]bool{"enable_byok_test": true}), nil)
		res, err := m.GetTenantsKeystores(ctx)
		assert.NoError(t, err)
		assert.Equal(t, testutils.SupportedRegions, res.BYOK.SupportedRegions)
		assert.Equal(t, cfg.KeystorePool.DefaultRegion, res.BYOK.DefaultRegion)
	})

	t.Run("BYOK disabled when flag missing even with default provider plugin", func(t *testing.T) {
		_, db, tenant := SetupTenantConfigManager(t)
		// Registry has default keystore plugin but no flags set
		m := manager.NewTenantConfigManager(sql.NewRepository(db), testutils.NewTestPlugins(), nil, nil, manager.NewFeatureFlags(nil, nil, nil), nil)
		res, err := m.GetTenantsKeystores(testutils.CreateCtxWithTenant(tenant))
		assert.NoError(t, err)
		assert.False(t, res.AllowBYOK)
	})

	t.Run("HYOK providers returned only for enabled flags", func(t *testing.T) {
		_, db, tenant := SetupTenantConfigManager(t)
		m := manager.NewTenantConfigManager(sql.NewRepository(db), testutils.NewTestPlugins(), flagsEnabledCfg(), nil,
			newTestFlags(flagsEnabledCfg(), testutils.NewTestPlugins(), map[string]bool{"enable_hyok_test": true}), nil)
		res, err := m.GetTenantsKeystores(testutils.CreateCtxWithTenant(tenant))
		assert.NoError(t, err)
		assert.True(t, res.HYOK.Allow)
		assert.Contains(t, res.HYOK.Provider, testplugins.Name)
	})

	t.Run("HYOK empty when enable_hyok flag is absent", func(t *testing.T) {
		_, db, tenant := SetupTenantConfigManager(t)
		// Feature flags enabled but flag absent → BooleanValue returns defaultValue (false)
		m := manager.NewTenantConfigManager(sql.NewRepository(db), testutils.NewTestPlugins(), flagsEnabledCfg(), nil, newTestFlags(flagsEnabledCfg(), testutils.NewTestPlugins(), map[string]bool{}), nil)
		res, err := m.GetTenantsKeystores(testutils.CreateCtxWithTenant(tenant))
		assert.NoError(t, err)
		assert.Empty(t, res.HYOK.Provider)
		assert.False(t, res.HYOK.Allow)
	})
}

func TestUpdateWorkflowConfig(t *testing.T) {
	t.Parallel()

	// Helper to setup config for a tenant
	setupConfig := func(t *testing.T,
		mgr *manager.TenantConfigManager, ctx context.Context, cfg *model.WorkflowConfig,
	) {
		t.Helper()
		_, err := mgr.SetWorkflowConfig(ctx, cfg)
		assert.NoError(t, err)
	}

	t.Run("Should update workflow config with partial update", func(t *testing.T) {
		configManager, _, tenant := SetupTenantConfigManager(t)
		ctx := testutils.CreateCtxWithTenant(tenant)
		setupConfig(t, configManager, ctx, testutils.NewDefaultWorkflowConfig(true))

		result, err := configManager.UpdateWorkflowConfig(ctx, &cmkapi.TenantWorkflowConfiguration{
			RequiredApprovals: new(3),
		})

		assert.NoError(t, err)
		assert.NotNil(t, result)
		assert.True(t, result.Enabled)
		assert.Equal(t, 3, result.RequiredApprovals)
		assert.Equal(t, 30, result.RetentionPeriodDays)
	})

	t.Run("Should update multiple fields at once", func(t *testing.T) {
		configManager, _, tenant := SetupTenantConfigManager(t)
		ctx := testutils.CreateCtxWithTenant(tenant)
		setupConfig(t, configManager, ctx, testutils.NewDefaultWorkflowConfig(true))

		result, err := configManager.UpdateWorkflowConfig(ctx, &cmkapi.TenantWorkflowConfiguration{
			RequiredApprovals:   new(3),
			RetentionPeriodDays: new(30),
		})

		assert.NoError(t, err)
		assert.NotNil(t, result)
		assert.True(t, result.Enabled)
		assert.Equal(t, 3, result.RequiredApprovals)
		assert.Equal(t, 30, result.RetentionPeriodDays)
		assert.Equal(t, 7, result.ExpiryPeriodDays)
	})

	t.Run("Should fail when retention period is less than minimum", func(t *testing.T) {
		configManager, _, tenant := SetupTenantConfigManager(t)
		ctx := testutils.CreateCtxWithTenant(tenant)
		setupConfig(t, configManager, ctx, testutils.NewDefaultWorkflowConfig(true))

		result, err := configManager.UpdateWorkflowConfig(ctx, &cmkapi.TenantWorkflowConfiguration{
			RetentionPeriodDays: new(0),
		})

		assert.Error(t, err)
		assert.Nil(t, result)
		assert.ErrorIs(t, err, manager.ErrRetentionLessThanMinimum)
	})

	t.Run("Should fail when retention period exceeds maximum", func(t *testing.T) {
		configManager, _, tenant := SetupTenantConfigManager(t)
		ctx := testutils.CreateCtxWithTenant(tenant)
		setupConfig(t, configManager, ctx, testutils.NewDefaultWorkflowConfig(true))

		result, err := configManager.UpdateWorkflowConfig(ctx, &cmkapi.TenantWorkflowConfiguration{
			RetentionPeriodDays: new(31),
		})

		assert.Error(t, err)
		assert.Nil(t, result)
		assert.ErrorIs(t, err, manager.ErrRetentionExceedsMaximum)
	})

	t.Run("Should fail when defaultExpiryPeriodDays exceeds maxExpiryPeriodDays", func(t *testing.T) {
		configManager, _, tenant := SetupTenantConfigManager(t)
		ctx := testutils.CreateCtxWithTenant(tenant)
		setupConfig(t, configManager, ctx, testutils.NewDefaultWorkflowConfig(true))

		result, err := configManager.UpdateWorkflowConfig(ctx, &cmkapi.TenantWorkflowConfiguration{
			ExpiryPeriodDays:           new(15),
			MaxAllowedExpiryPeriodDays: new(10),
		})

		assert.Error(t, err)
		assert.Nil(t, result)
		assert.ErrorIs(t, err, manager.ErrExpiryExceedsMax)
	})

	t.Run("Should succeed when defaultExpiryPeriodDays equals maxExpiryPeriodDays", func(t *testing.T) {
		configManager, _, tenant := SetupTenantConfigManager(t)
		ctx := testutils.CreateCtxWithTenant(tenant)
		setupConfig(t, configManager, ctx, testutils.NewDefaultWorkflowConfig(true))

		result, err := configManager.UpdateWorkflowConfig(ctx, &cmkapi.TenantWorkflowConfiguration{
			ExpiryPeriodDays:           new(7),
			MaxAllowedExpiryPeriodDays: new(7),
		})

		assert.NoError(t, err)
		assert.NotNil(t, result)
		assert.Equal(t, 7, result.ExpiryPeriodDays)
		assert.Equal(t, 7, result.MaxAllowedExpiryPeriodDays)
	})

	t.Run("Should fail when minimumApprovals is less than 2", func(t *testing.T) {
		configManager, _, tenant := SetupTenantConfigManager(t)
		ctx := testutils.CreateCtxWithTenant(tenant)
		setupConfig(t, configManager, ctx, testutils.NewDefaultWorkflowConfig(true))

		result, err := configManager.UpdateWorkflowConfig(ctx, &cmkapi.TenantWorkflowConfiguration{
			RequiredApprovals: new(1),
		})

		assert.Error(t, err)
		assert.Nil(t, result)
		assert.ErrorIs(t, err, manager.ErrMinimumApprovalsTooLow)
	})

	t.Run("Should fail when minimumApprovals exceeds maximum", func(t *testing.T) {
		configManager, _, tenant := SetupTenantConfigManager(t)
		ctx := testutils.CreateCtxWithTenant(tenant)
		setupConfig(t, configManager, ctx, testutils.NewDefaultWorkflowConfig(true))

		result, err := configManager.UpdateWorkflowConfig(ctx, &cmkapi.TenantWorkflowConfiguration{
			RequiredApprovals: new(6),
		})

		assert.Error(t, err)
		assert.Nil(t, result)
		assert.ErrorIs(t, err, manager.ErrMinimumApprovalsTooHigh)
	})

	t.Run("Should succeed when minimumApprovals equals 2", func(t *testing.T) {
		configManager, _, tenant := SetupTenantConfigManager(t)
		ctx := testutils.CreateCtxWithTenant(tenant)
		setupConfig(t, configManager, ctx, testutils.NewDefaultWorkflowConfig(true))

		result, err := configManager.UpdateWorkflowConfig(ctx, &cmkapi.TenantWorkflowConfiguration{
			RequiredApprovals: new(2),
		})

		assert.NoError(t, err)
		assert.NotNil(t, result)
		assert.Equal(t, 2, result.MinAllowedApprovals)
	})

	t.Run("Should create default config when updating non-existent config", func(t *testing.T) {
		configManager, _, tenant := SetupTenantConfigManager(t)
		ctx := testutils.CreateCtxWithTenant(tenant)

		result, err := configManager.UpdateWorkflowConfig(ctx, &cmkapi.TenantWorkflowConfiguration{
			Enabled: new(true),
		})

		assert.NoError(t, err)
		assert.NotNil(t, result)
		assert.True(t, result.Enabled)
	})

	t.Run("Should handle nil update gracefully", func(t *testing.T) {
		configManager, _, tenant := SetupTenantConfigManager(t)
		ctx := testutils.CreateCtxWithTenant(tenant)
		setupConfig(t, configManager, ctx, testutils.NewDefaultWorkflowConfig(true))

		result, err := configManager.UpdateWorkflowConfig(ctx, nil)

		assert.NoError(t, err)
		assert.NotNil(t, result)
		assert.True(t, result.Enabled)
		assert.Equal(t, 2, result.MinAllowedApprovals)
		assert.Equal(t, 30, result.RetentionPeriodDays)
	})

	t.Run("Role-based enable/disable validation", func(t *testing.T) {
		tests := []struct {
			name          string
			role          string
			initialState  bool
			targetState   bool
			shouldSucceed bool
		}{
			{"ROLE_LIVE cannot disable", "ROLE_LIVE", true, false, false},
			{"ROLE_TEST can enable", "ROLE_TEST", false, true, true},
			{"ROLE_TEST can disable", "ROLE_TEST", true, false, true},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				var configManager *manager.TenantConfigManager
				var tenant string

				if tt.role == tenantpb.Role_ROLE_TEST.String() {
					configManager, _, tenant = SetupTenantConfigManagerWithRole(t, tt.role)
				} else {
					configManager, _, tenant = SetupTenantConfigManager(t)
				}

				ctx := testutils.CreateCtxWithTenant(tenant)
				setupConfig(t, configManager, ctx, testutils.NewDefaultWorkflowConfig(tt.initialState))

				result, err := configManager.UpdateWorkflowConfig(ctx, &cmkapi.TenantWorkflowConfiguration{
					Enabled: new(tt.targetState),
				})

				if tt.shouldSucceed {
					assert.NoError(t, err)
					assert.NotNil(t, result)
					assert.Equal(t, tt.targetState, result.Enabled)
				} else {
					assert.Error(t, err)
					assert.Nil(t, result)
					assert.ErrorIs(t, err, manager.ErrWorkflowEnableDisableNotAllowed)
				}
			})
		}

		t.Run("ROLE_LIVE can update other fields without changing Enabled", func(t *testing.T) {
			configManager, _, tenant := SetupTenantConfigManager(t)
			ctx := testutils.CreateCtxWithTenant(tenant)
			setupConfig(t, configManager, ctx, testutils.NewDefaultWorkflowConfig(true))

			result, err := configManager.UpdateWorkflowConfig(ctx, &cmkapi.TenantWorkflowConfiguration{
				RequiredApprovals:   new(5),
				RetentionPeriodDays: new(30),
			})

			assert.NoError(t, err)
			assert.NotNil(t, result)
			assert.True(t, result.Enabled)
			assert.Equal(t, 5, result.RequiredApprovals)
			assert.Equal(t, 30, result.RetentionPeriodDays)
		})

		t.Run("ROLE_TEST can update Enabled with other fields simultaneously", func(t *testing.T) {
			configManager, _, tenant := SetupTenantConfigManagerWithRole(t,
				tenantpb.Role_ROLE_TEST.String())
			ctx := testutils.CreateCtxWithTenant(tenant)
			setupConfig(t, configManager, ctx, testutils.NewDefaultWorkflowConfig(false))

			result, err := configManager.UpdateWorkflowConfig(ctx, &cmkapi.TenantWorkflowConfiguration{
				Enabled:             new(true),
				RequiredApprovals:   new(4),
				RetentionPeriodDays: new(30),
			})

			assert.NoError(t, err)
			assert.NotNil(t, result)
			assert.True(t, result.Enabled)
			assert.Equal(t, 4, result.RequiredApprovals)
			assert.Equal(t, 30, result.RetentionPeriodDays)
		})

		t.Run("Setting same Enabled value does not trigger role validation", func(t *testing.T) {
			configManager, _, tenant := SetupTenantConfigManager(t)
			ctx := testutils.CreateCtxWithTenant(tenant)
			setupConfig(t, configManager, ctx, testutils.NewDefaultWorkflowConfig(true))

			result, err := configManager.UpdateWorkflowConfig(ctx, &cmkapi.TenantWorkflowConfiguration{
				Enabled:           new(true),
				RequiredApprovals: new(3),
			})

			assert.NoError(t, err)
			assert.NotNil(t, result)
			assert.True(t, result.Enabled)
			assert.Equal(t, 3, result.RequiredApprovals)
		})
	})
}

// capturingKeystoreManagement wraps a TestKeystoreManagement and records every
// GrantTrust call so tests can assert on the Subject and Type values passed.
type capturingKeystoreManagement struct {
	inner          *testplugins.TestKeystoreManagement
	grantCalls     []*keystoremanagement.GrantTrustRequest
	removeCalls    []*keystoremanagement.RemoveTrustRequest
	renewCalls     []*keystoremanagement.RenewKeystoreRequest
	reconcileCalls []*keystoremanagement.ReconcilePermissionsRequest
}

var _ keystoremanagement.KeystoreManagement = (*capturingKeystoreManagement)(nil)

func newCapturingKeystoreManagement() *capturingKeystoreManagement {
	return &capturingKeystoreManagement{inner: testplugins.NewTestKeystoreManagement()}
}

func (c *capturingKeystoreManagement) ServiceInfo() api.Info {
	return c.inner.ServiceInfo()
}

func (c *capturingKeystoreManagement) CreateKeystore(
	ctx context.Context, req *keystoremanagement.CreateKeystoreRequest,
) (*keystoremanagement.CreateKeystoreResponse, error) {
	return c.inner.CreateKeystore(ctx, req)
}

func (c *capturingKeystoreManagement) DeleteKeystore(
	ctx context.Context, req *keystoremanagement.DeleteKeystoreRequest,
) (*keystoremanagement.DeleteKeystoreResponse, error) {
	return c.inner.DeleteKeystore(ctx, req)
}

func (c *capturingKeystoreManagement) GrantTrust(
	ctx context.Context, req *keystoremanagement.GrantTrustRequest,
) (*keystoremanagement.GrantTrustResponse, error) {
	c.grantCalls = append(c.grantCalls, req)
	return c.inner.GrantTrust(ctx, req)
}

func (c *capturingKeystoreManagement) RemoveTrust(
	ctx context.Context, req *keystoremanagement.RemoveTrustRequest,
) (*keystoremanagement.RemoveTrustResponse, error) {
	c.removeCalls = append(c.removeCalls, req)
	return c.inner.RemoveTrust(ctx, req)
}

func (c *capturingKeystoreManagement) RenewKeystore(
	ctx context.Context, req *keystoremanagement.RenewKeystoreRequest,
) (*keystoremanagement.RenewKeystoreResponse, error) {
	c.renewCalls = append(c.renewCalls, req)
	return c.inner.RenewKeystore(ctx, req)
}

func (c *capturingKeystoreManagement) ReconcilePermissions(
	ctx context.Context, req *keystoremanagement.ReconcilePermissionsRequest,
) (*keystoremanagement.ReconcilePermissionsResponse, error) {
	c.reconcileCalls = append(c.reconcileCalls, req)
	return c.inner.ReconcilePermissions(ctx, req)
}

// grantCallsOfType returns GrantTrust calls matching the given TrustType.
func (c *capturingKeystoreManagement) grantCallsOfType(
	trustType keystoremanagement.TrustType,
) []*keystoremanagement.GrantTrustRequest {
	var out []*keystoremanagement.GrantTrustRequest
	for _, call := range c.grantCalls {
		if call.Type == trustType {
			out = append(out, call)
		}
	}
	return out
}

// setupTenantConfigManagerWithCerts creates a TenantConfigManager backed by a
// CertificateManager so that ensureKeystoreProvisioned is exercised.
// It also pre-persists a role-management certificate so that
// getDefaultKeystoreClientCert finds it without triggering IssueCertificate
// (the test issuer returns an empty chain).
// cfg is the config to use; if nil, a default is created.
func setupTenantConfigManagerWithCerts(
	t *testing.T,
	cfg *config.Config,
	opts ...testplugins.RegistryOption,
) (*manager.TenantConfigManager, *multitenancy.DB, string) {
	t.Helper()

	db, tenants, _ := testutils.NewTestDB(t, testutils.TestDBConfig{})
	r := sql.NewRepository(db)
	svcRegistry := testutils.NewTestPlugins(opts...)

	if cfg == nil {
		cfg = &config.Config{
			Certificates: config.Certificates{
				RootCertURL:  testutils.TestCertURL,
				ValidityDays: config.MinCertificateValidityDays,
			},
		}
	}

	// Ensure getCryptoCertificates returns an empty list (so syncCryptoAccessData
	// exits early) without failing on "no credential found".
	if cfg.CryptoLayer.CertX509Trusts.Source == "" {
		cfg.CryptoLayer.CertX509Trusts = commoncfg.SourceRef{
			Source: commoncfg.EmbeddedSourceValue,
			Value:  "[]",
		}
	}

	certManager := manager.NewCertificateManager(t.Context(), r, svcRegistry, cfg)
	tenantConfigManager := manager.NewTenantConfigManager(r, svcRegistry, cfg, certManager, nil, nil)

	// Pre-persist a role-management cert so getDefaultKeystoreClientCert doesn't
	// attempt to call IssueCertificate (the test stub returns an empty chain).
	ctx := testutils.CreateCtxWithTenant(tenants[0])
	roleManagementCert := testutils.NewCertificate(func(c *model.Certificate) {
		c.Purpose = model.CertificatePurposeRoleManagement
		c.CommonName = testutils.TestDefaultKeystoreCommonName
	})
	testutils.CreateTestEntities(ctx, t, r, roleManagementCert)

	return tenantConfigManager, db, tenants[0]
}

// storeKsConfig persists ks as the tenant's default keystore config (flat rows).
func storeKsConfig(t *testing.T, db *multitenancy.DB, tenant string, ks *model.KeystoreConfig) {
	t.Helper()
	r := sql.NewRepository(db)
	ctx := testutils.CreateCtxWithTenant(tenant)
	m := manager.NewTenantConfigManager(r, testutils.NewTestPlugins(), &config.Config{}, nil, nil, nil)
	require.NoError(t, m.SetKeystoreConfig(ctx, ks))
}

func TestEnsureKeystoreProvisioned(t *testing.T) {
	t.Parallel()

	const testPrefix = "test_prefix_"

	cfg := &config.Config{
		Certificates: config.Certificates{
			RootCertURL:             testutils.TestCertURL,
			ValidityDays:            config.MinCertificateValidityDays,
			DefaultTenantCertPrefix: testPrefix,
		},
	}

	t.Run("skips GrantTrust(MANAGEMENT) when KeyManagementConfig already set", func(t *testing.T) {
		// Arrange: create a keystore config that already has KeyManagementConfig.LocalityID set.
		capture := newCapturingKeystoreManagement()
		m, db, tenant := setupTenantConfigManagerWithCerts(
			t, cfg,
			testplugins.WithKeystoreManagement(testplugins.Name, capture),
		)
		ctx := testutils.CreateCtxWithTenant(tenant)

		// Use a full ksConfig (both RoleManagementConfig and KeyManagementConfig set).
		storeKsConfig(t, db, tenant, testutils.NewKeystoreConfig(func(_ *model.KeystoreConfig) {}))

		// Act
		_, err := m.GetKeystoreConfig(ctx)
		require.NoError(t, err)

		// Assert: no MANAGEMENT GrantTrust call should have been made.
		mgmtCalls := capture.grantCallsOfType(keystoremanagement.TrustTypeManagement)
		assert.Empty(t, mgmtCalls, "expected no GrantTrust(MANAGEMENT) call when KeyManagementConfig already provisioned")
	})

	t.Run("calls GrantTrust(MANAGEMENT) with Subject=prefix+tenantID when KeyManagementConfig missing", func(t *testing.T) {
		// Arrange: store a ksConfig with empty KeyManagementConfig (only RoleManagementConfig set).
		capture := newCapturingKeystoreManagement()
		m, db, tenant := setupTenantConfigManagerWithCerts(
			t, cfg,
			testplugins.WithKeystoreManagement(testplugins.Name, capture),
		)
		ctx := testutils.CreateCtxWithTenant(tenant)

		ksWithoutKeyMgmt := testutils.NewKeystoreConfig(func(kc *model.KeystoreConfig) {
			kc.KeyManagementConfig = model.ManagementConfig{} // clear it
		})
		storeKsConfig(t, db, tenant, ksWithoutKeyMgmt)

		// Act
		_, err := m.GetKeystoreConfig(ctx)
		require.NoError(t, err)

		// Assert: exactly one MANAGEMENT call with Subject == prefix+tenantID.
		mgmtCalls := capture.grantCallsOfType(keystoremanagement.TrustTypeManagement)
		require.Len(t, mgmtCalls, 1)
		assert.Equal(t, keystoremanagement.TrustTypeManagement, mgmtCalls[0].Type)
		assert.Equal(t, testPrefix+manager.DefaultKeystoreCertInfix+tenant, mgmtCalls[0].Subject)
	})

	t.Run("stores KeyManagementConfig with correct CommonName after GrantTrust(MANAGEMENT)", func(t *testing.T) {
		// Arrange
		capture := newCapturingKeystoreManagement()
		m, db, tenant := setupTenantConfigManagerWithCerts(
			t, cfg,
			testplugins.WithKeystoreManagement(testplugins.Name, capture),
		)
		ctx := testutils.CreateCtxWithTenant(tenant)

		ksWithoutKeyMgmt := testutils.NewKeystoreConfig(func(kc *model.KeystoreConfig) {
			kc.KeyManagementConfig = model.ManagementConfig{}
		})
		storeKsConfig(t, db, tenant, ksWithoutKeyMgmt)

		// Act
		result, err := m.GetKeystoreConfig(ctx)
		require.NoError(t, err)

		// Assert: the returned config has the expected CommonName.
		expectedCN := testPrefix + manager.DefaultKeystoreCertInfix + tenant
		assert.Equal(t, expectedCN, result.KeyManagementConfig.CommonName)
		assert.NotEmpty(t, result.KeyManagementConfig.LocalityID)
	})
}

// cryptoCertCfg returns a *config.Config whose CryptoLayer contains one CryptoCert
// named "crypto-cert-1" with CN prefix "crypto_", embedded as inline YAML.
func cryptoCertCfg() *config.Config {
	yamlVal := "- name: crypto-cert-1\n  subject:\n    commonNamePrefix: crypto_\n"
	return &config.Config{
		Certificates: config.Certificates{
			RootCertURL:             testutils.TestCertURL,
			ValidityDays:            config.MinCertificateValidityDays,
			DefaultTenantCertPrefix: "test_prefix_",
		},
		CryptoLayer: config.CryptoLayer{
			CertX509Trusts: commoncfg.SourceRef{
				Source: commoncfg.EmbeddedSourceValue,
				Value:  yamlVal,
			},
		},
	}
}

func TestSyncCryptoAccessData(t *testing.T) {
	t.Parallel()

	const certName = "crypto-cert-1"

	t.Run("skips GrantTrust(CRYPTO) when subject already matches", func(t *testing.T) {
		capture := newCapturingKeystoreManagement()
		cfg := cryptoCertCfg()
		m, db, tenant := setupTenantConfigManagerWithCerts(
			t, cfg,
			testplugins.WithKeystoreManagement(testplugins.Name, capture),
		)
		ctx := testutils.CreateCtxWithTenant(tenant)

		// Pre-populate CryptoAccessData with the correct subject so no sync needed.
		// The subject is formatted as pkix.Name.String(), e.g. "CN=crypto_<tenant>".
		expectedSubject := "CN=crypto_" + tenant
		ksConfig := testutils.NewKeystoreConfig(func(kc *model.KeystoreConfig) {
			kc.CryptoAccessData = map[string]model.CryptoConfig{
				certName: {Subject: expectedSubject, AccessData: model.KeystoreAccessData{}},
			}
		})
		storeKsConfig(t, db, tenant, ksConfig)

		_, err := m.GetKeystoreConfig(ctx)
		require.NoError(t, err)

		cryptoCalls := capture.grantCallsOfType(keystoremanagement.TrustTypeCrypto)
		assert.Empty(t, cryptoCalls, "expected no GrantTrust(CRYPTO) call when subject already matches")
		assert.Empty(t, capture.removeCalls, "expected no RemoveTrust call when subject already matches")
	})

	t.Run("calls GrantTrust(CRYPTO) when entry missing", func(t *testing.T) {
		capture := newCapturingKeystoreManagement()
		cfg := cryptoCertCfg()
		m, db, tenant := setupTenantConfigManagerWithCerts(
			t, cfg,
			testplugins.WithKeystoreManagement(testplugins.Name, capture),
		)
		ctx := testutils.CreateCtxWithTenant(tenant)

		// Store ksConfig with no CryptoAccessData.
		ksConfig := testutils.NewKeystoreConfig(func(kc *model.KeystoreConfig) {
			kc.CryptoAccessData = nil
		})
		storeKsConfig(t, db, tenant, ksConfig)

		_, err := m.GetKeystoreConfig(ctx)
		require.NoError(t, err)

		cryptoCalls := capture.grantCallsOfType(keystoremanagement.TrustTypeCrypto)
		require.Len(t, cryptoCalls, 1, "expected exactly one GrantTrust(CRYPTO) call")
		assert.Equal(t, keystoremanagement.TrustTypeCrypto, cryptoCalls[0].Type)
		assert.Equal(t, "CN=crypto_"+tenant, cryptoCalls[0].Subject)
		assert.Empty(t, capture.removeCalls, "expected no RemoveTrust call when entry is new")
	})

	t.Run("skips GrantTrust(CRYPTO) when entry already exists regardless of subject", func(t *testing.T) {
		capture := newCapturingKeystoreManagement()
		cfg := cryptoCertCfg()
		m, db, tenant := setupTenantConfigManagerWithCerts(
			t, cfg,
			testplugins.WithKeystoreManagement(testplugins.Name, capture),
		)
		ctx := testutils.CreateCtxWithTenant(tenant)

		// Store ksConfig with an existing entry (even with a different subject).
		ksConfig := testutils.NewKeystoreConfig(func(kc *model.KeystoreConfig) {
			kc.CryptoAccessData = map[string]model.CryptoConfig{
				certName: {Subject: "old_subject", AccessData: model.KeystoreAccessData{}},
			}
		})
		storeKsConfig(t, db, tenant, ksConfig)

		_, err := m.GetKeystoreConfig(ctx)
		require.NoError(t, err)

		assert.Empty(t, capture.removeCalls, "expected no RemoveTrust call")
		assert.Empty(t, capture.grantCallsOfType(keystoremanagement.TrustTypeCrypto), "expected no GrantTrust(CRYPTO) call when entry already exists")
	})

	t.Run("triggers ReconcilePermissions when plugin version > stored version", func(t *testing.T) {
		capture := newCapturingKeystoreManagement()
		km := testplugins.NewTestKeyManagement(true, true).
			WithRequiredPermissions(2, []string{"kms:Encrypt", "kms:Decrypt"})
		m, db, tenant := setupTenantConfigManagerWithCerts(
			t, nil,
			testplugins.WithKeystoreManagement(testplugins.Name, capture),
			testplugins.WithKeyManagement(testplugins.Name, km),
		)
		ctx := testutils.CreateCtxWithTenant(tenant)

		// Stored version is 0 (default), plugin reports version 2.
		storeKsConfig(t, db, tenant, testutils.NewKeystoreConfig(func(_ *model.KeystoreConfig) {}))

		_, err := m.GetKeystoreConfig(ctx)
		require.NoError(t, err)

		require.Len(t, capture.reconcileCalls, 1, "expected exactly one ReconcilePermissions call")
		assert.Equal(t, uint32(2), capture.reconcileCalls[0].PermissionVersion)
		assert.Equal(t, []string{"kms:Encrypt", "kms:Decrypt"}, capture.reconcileCalls[0].Permissions)
	})

	t.Run("skips ReconcilePermissions when plugin version == stored version", func(t *testing.T) {
		capture := newCapturingKeystoreManagement()
		km := testplugins.NewTestKeyManagement(true, true).
			WithRequiredPermissions(1, []string{"kms:Encrypt"})
		m, db, tenant := setupTenantConfigManagerWithCerts(
			t, nil,
			testplugins.WithKeystoreManagement(testplugins.Name, capture),
			testplugins.WithKeyManagement(testplugins.Name, km),
		)
		ctx := testutils.CreateCtxWithTenant(tenant)

		// Stored version already matches the plugin version.
		storeKsConfig(t, db, tenant, testutils.NewKeystoreConfig(func(kc *model.KeystoreConfig) {
			kc.PermissionVersion = 1
		}))

		_, err := m.GetKeystoreConfig(ctx)
		require.NoError(t, err)

		assert.Empty(t, capture.reconcileCalls, "expected no ReconcilePermissions call when version unchanged")
	})

	t.Run("persists updated PermissionVersion after successful reconciliation", func(t *testing.T) {
		capture := newCapturingKeystoreManagement()
		km := testplugins.NewTestKeyManagement(true, true).
			WithRequiredPermissions(3, []string{"kms:GenerateDataKey"})
		m, db, tenant := setupTenantConfigManagerWithCerts(
			t, nil,
			testplugins.WithKeystoreManagement(testplugins.Name, capture),
			testplugins.WithKeyManagement(testplugins.Name, km),
		)
		ctx := testutils.CreateCtxWithTenant(tenant)

		storeKsConfig(t, db, tenant, testutils.NewKeystoreConfig(func(_ *model.KeystoreConfig) {}))

		_, err := m.GetKeystoreConfig(ctx)
		require.NoError(t, err)

		// Verify the reconciliation was called.
		require.Len(t, capture.reconcileCalls, 1)

		// Read back stored config and verify PermissionVersion was persisted.
		r := sql.NewRepository(db)
		readManager := manager.NewTenantConfigManager(r, testutils.NewTestPlugins(), &config.Config{}, nil, nil, nil)
		stored, found, err := readManager.GetStoredDefaultKeystoreConfig(ctx)
		require.NoError(t, err)
		require.True(t, found)
		assert.Equal(t, uint32(3), stored.PermissionVersion)
	})
}

// TestSetWorkflowConfig_FlatRoundTrip verifies SetWorkflowConfig writes flat
// rows and GetWorkflowConfig reads them back without consulting the legacy blob.
func TestSetWorkflowConfig_FlatRoundTrip(t *testing.T) {
	t.Parallel()

	m, _, tenant := SetupTenantConfigManager(t)
	ctx := testutils.CreateCtxWithTenant(tenant)

	wc := &model.WorkflowConfig{
		Enabled:                       true,
		MinAllowedApprovals:           2,
		RequiredApprovals:             2,
		MaxAllowedApprovals:           constants.MaxAllowedApprovals,
		RetentionPeriodDays:           30,
		MinAllowedRetentionPeriodDays: constants.MinRetentionPeriodDays,
		MaxAllowedRetentionPeriodDays: constants.MaxRetentionPeriodDays,
		ExpiryPeriodDays:              7,
		MaxAllowedExpiryPeriodDays:    7,
	}

	stored, err := m.SetWorkflowConfig(ctx, wc)
	assert.NoError(t, err)
	assert.Equal(t, wc, stored)

	got, err := m.GetWorkflowConfig(ctx)
	assert.NoError(t, err)
	assert.Equal(t, wc, got)
}

// TestSetDefaultKeystore_ClearsOmittedOptionalFields ensures whole-object
// replace semantics: optional fields present in a previous write must not
// linger as stale flat rows after a subsequent write that omits them.
func TestSetDefaultKeystore_ClearsOmittedOptionalFields(t *testing.T) {
	t.Parallel()

	m, _, tenant := SetupTenantConfigManager(t)
	ctx := testutils.CreateCtxWithTenant(tenant)

	full := &model.KeystoreConfig{
		RoleManagementConfig: model.ManagementConfig{
			LocalityID: "loc-1",
			CommonName: "cn-1",
			AccessData: model.KeystoreAccessData{"roleArn": "arn:initial"},
		},
		CryptoAccessData: map[string]model.CryptoConfig{
			"cert-a": {Subject: "/CN=a", AccessData: model.KeystoreAccessData{"k": "v"}},
		},
		SupportedRegions: map[string]config.Region{"eu-west-1": {Name: "eu-west-1", TechnicalName: "eu-west-1"}},
	}
	err := m.SetKeystoreConfig(ctx, full)
	assert.NoError(t, err)

	// Overwrite with a config that omits optional fields. Previous values must
	// not bleed through.
	minimal := &model.KeystoreConfig{
		RoleManagementConfig: model.ManagementConfig{
			LocalityID: "loc-2",
			CommonName: "cn-2",
		},
	}
	err = m.SetKeystoreConfig(ctx, minimal)
	assert.NoError(t, err)

	got, found, err := m.GetStoredDefaultKeystoreConfig(ctx)
	assert.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, "loc-2", got.RoleManagementConfig.LocalityID)
	assert.Equal(t, "cn-2", got.RoleManagementConfig.CommonName)
	assert.Nil(t, got.RoleManagementConfig.AccessData)
	assert.Empty(t, got.CryptoAccessData)
	assert.Empty(t, got.SupportedRegions)
}

// TestSetDefaultKeystore_FlatRoundTrip writes a full KeystoreConfig (including
// AccessData, CryptoAccessData and SupportedRegions) and reads it back,
// verifying all fields survive the flat-row roundtrip.
func TestSetDefaultKeystore_FlatRoundTrip(t *testing.T) {
	t.Parallel()

	m, _, tenant := SetupTenantConfigManager(t)
	ctx := testutils.CreateCtxWithTenant(tenant)

	ks := &model.KeystoreConfig{
		RoleManagementConfig: model.ManagementConfig{
			LocalityID: "loc-role",
			CommonName: "role-mgmt-cn",
			AccessData: model.KeystoreAccessData{
				"paramA": "role-val-a",
				"paramB": "role-val-b",
				"paramC": "role-val-c",
			},
		},
		KeyManagementConfig: model.ManagementConfig{
			LocalityID: "loc-key",
			CommonName: "key-mgmt-cn",
			AccessData: model.KeystoreAccessData{
				"paramA": "key-val-a",
				"paramB": "key-val-b",
				"paramC": "key-val-c",
			},
		},
		CryptoAccessData: map[string]model.CryptoConfig{
			"landscape-a": {
				Subject: "/CN=crypto-cert",
				AccessData: model.KeystoreAccessData{
					"paramA": "crypto-val-a",
				},
			},
		},
		SupportedRegions: map[string]config.Region{
			"region-a":  {Name: "region-name-a", TechnicalName: "region-a"},
			"eu-west-1": {Name: "Europe (Ireland)", TechnicalName: "eu-west-1"},
		},
	}

	require.NoError(t, m.SetTenantConfig(ctx, ks))

	got, found, err := m.GetStoredDefaultKeystoreConfig(ctx)
	require.NoError(t, err)
	require.True(t, found)

	assert.Equal(t, ks.RoleManagementConfig.LocalityID, got.RoleManagementConfig.LocalityID)
	assert.Equal(t, ks.RoleManagementConfig.CommonName, got.RoleManagementConfig.CommonName)
	assert.Equal(t, ks.RoleManagementConfig.AccessData["paramA"], got.RoleManagementConfig.AccessData["paramA"])
	assert.Equal(t, ks.RoleManagementConfig.AccessData["paramB"], got.RoleManagementConfig.AccessData["paramB"])
	assert.Equal(t, ks.RoleManagementConfig.AccessData["paramC"], got.RoleManagementConfig.AccessData["paramC"])

	assert.Equal(t, ks.KeyManagementConfig.LocalityID, got.KeyManagementConfig.LocalityID)
	assert.Equal(t, ks.KeyManagementConfig.CommonName, got.KeyManagementConfig.CommonName)
	assert.Equal(t, ks.KeyManagementConfig.AccessData["paramA"], got.KeyManagementConfig.AccessData["paramA"])

	require.Contains(t, got.CryptoAccessData, "landscape-a")
	assert.Equal(t, ks.CryptoAccessData["landscape-a"].Subject, got.CryptoAccessData["landscape-a"].Subject)
	assert.Equal(t, ks.CryptoAccessData["landscape-a"].AccessData["paramA"], got.CryptoAccessData["landscape-a"].AccessData["paramA"])

	require.Len(t, got.SupportedRegions, 2)
}

func TestValidateWorkflowConfig(t *testing.T) {
	t.Parallel()

	valid := func() *model.WorkflowConfig {
		return &model.WorkflowConfig{
			MinAllowedApprovals:           constants.MinAllowedApprovals,
			RequiredApprovals:             constants.MinAllowedApprovals,
			MaxAllowedApprovals:           constants.MaxAllowedApprovals,
			RetentionPeriodDays:           constants.DefaultRetentionPeriodDays,
			MinAllowedRetentionPeriodDays: constants.MinRetentionPeriodDays,
			MaxAllowedRetentionPeriodDays: constants.MaxRetentionPeriodDays,
			ExpiryPeriodDays:              constants.DefaultExpiryPeriodDays,
			MaxAllowedExpiryPeriodDays:    constants.MaxAllowedExpiryPeriodDays,
		}
	}

	t.Run("valid config passes", func(t *testing.T) {
		require.NoError(t, manager.ValidateWorkflowConfig(valid()))
	})

	tests := []struct {
		name    string
		mutate  func(*model.WorkflowConfig)
		wantErr error
	}{
		{"retention below min", func(c *model.WorkflowConfig) {
			c.RetentionPeriodDays = constants.MinRetentionPeriodDays - 1
		}, manager.ErrRetentionLessThanMinimum},
		{"retention above max", func(c *model.WorkflowConfig) {
			c.RetentionPeriodDays = constants.MaxRetentionPeriodDays + 1
		}, manager.ErrRetentionExceedsMaximum},
		{"default expiry exceeds max", func(c *model.WorkflowConfig) {
			c.ExpiryPeriodDays = c.MaxAllowedExpiryPeriodDays + 1
		}, manager.ErrExpiryExceedsMax},
		{"minimum approvals too low", func(c *model.WorkflowConfig) {
			c.RequiredApprovals = constants.MinAllowedApprovals - 1
		}, manager.ErrMinimumApprovalsTooLow},
		{"minimum approvals too high", func(c *model.WorkflowConfig) {
			c.RequiredApprovals = constants.MaxAllowedApprovals + 1
		}, manager.ErrMinimumApprovalsTooHigh},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := valid()
			tt.mutate(c)
			require.ErrorIs(t, manager.ValidateWorkflowConfig(c), tt.wantErr)
		})
	}
}

func TestGetTenantLimits(t *testing.T) {
	t.Parallel()

	t.Run("returns cluster defaults when no overrides stored", func(t *testing.T) {
		_, db, tenant := SetupTenantConfigManager(t)
		ctx := testutils.CreateCtxWithTenant(tenant)
		r := sql.NewRepository(db)

		cfg := &config.Config{Tenant: config.Tenant{SystemLimit: 50, KeyLimit: 10, KeyConfigLimit: 5}}
		m := manager.NewTenantConfigManager(r, testutils.NewTestPlugins(), cfg, nil, nil, nil)

		limits, err := m.GetTenantLimits(ctx)

		require.NoError(t, err)
		assert.Equal(t, cfg.Tenant.SystemLimit, *limits.Systems)
		assert.Equal(t, cfg.Tenant.KeyLimit, *limits.Keys)
		assert.Equal(t, cfg.Tenant.KeyConfigLimit, *limits.KeyConfigs)
	})

	t.Run("returns both overrides from DB in a single fetch", func(t *testing.T) {
		_, db, tenant := SetupTenantConfigManager(t)
		ctx := testutils.CreateCtxWithTenant(tenant)
		r := sql.NewRepository(db)

		testutils.WriteTenantConfig(ctx, t, r, model.TenantLimits{
			Systems:    new(99),
			Keys:       new(7),
			KeyConfigs: new(33),
		})

		cfg := &config.Config{Tenant: config.Tenant{SystemLimit: 50, KeyLimit: 10, KeyConfigLimit: 5}}
		m := manager.NewTenantConfigManager(r, testutils.NewTestPlugins(), cfg, nil, nil, nil)

		limits, err := m.GetTenantLimits(ctx)

		require.NoError(t, err)
		assert.Equal(t, 99, *limits.Systems)
		assert.Equal(t, 7, *limits.Keys)
		assert.Equal(t, 33, *limits.KeyConfigs)
	})
}

func TestGetTenantConfigByType_Pagination(t *testing.T) {
	t.Parallel()

	t.Run("fetches all rows when count exceeds DefaultLimit", func(t *testing.T) {
		_, db, tenant := SetupTenantConfigManager(t)
		ctx := testutils.CreateCtxWithTenant(tenant)
		r := sql.NewRepository(db)

		// KeystoreConfig.SupportedRegions is a map — writing 101 entries produces
		// more than DefaultLimit (100) flat rows, exercising the batch paging path.
		regions := make(map[string]config.Region, repo.DefaultLimit+1)
		for i := range repo.DefaultLimit + 1 {
			key := fmt.Sprintf("region-%d", i)
			regions[key] = config.Region{Name: key, TechnicalName: key}
		}
		testutils.WriteTenantConfig(ctx, t, r, &model.KeystoreConfig{SupportedRegions: regions})

		m := manager.NewTenantConfigManager(r, testutils.NewTestPlugins(), &config.Config{}, nil, nil, nil)

		got, found, err := m.GetStoredDefaultKeystoreConfig(ctx)
		require.NoError(t, err)
		require.True(t, found)
		assert.Len(t, got.SupportedRegions, repo.DefaultLimit+1)
	})
}

func TestSetSystemGroupsConfig(t *testing.T) {
	t.Parallel()

	t.Run("persists config when Enabled unchanged (no-op on groups)", func(t *testing.T) {
		m, _, tenant := SetupTenantConfigManager(t)
		ctx := testutils.CreateCtxWithTenant(tenant)

		result, err := m.SetSystemGroupsConfig(ctx, &model.SystemGroupConfig{Enabled: false, WarnCoverage: true})

		require.NoError(t, err)
		require.NotNil(t, result)
		assert.False(t, result.Enabled)
		assert.True(t, result.WarnCoverage)

		got, err := m.GetSystemGroupingConfig(ctx)
		require.NoError(t, err)
		assert.False(t, got.Enabled)
		assert.True(t, got.WarnCoverage)
	})

	t.Run("enables system groups: creates groups then persists config", func(t *testing.T) {
		m, _, tenant := SetupTenantConfigManager(t)
		ctx := testutils.CreateCtxWithTenant(tenant)

		result, err := m.SetSystemGroupsConfig(ctx, &model.SystemGroupConfig{Enabled: true, WarnCoverage: false})

		require.NoError(t, err)
		require.NotNil(t, result)
		assert.True(t, result.Enabled)

		got, err := m.GetSystemGroupingConfig(ctx)
		require.NoError(t, err)
		assert.True(t, got.Enabled)
	})

	t.Run("disables system groups: deletes groups and persists config", func(t *testing.T) {
		m, _, tenant := SetupTenantConfigManager(t)
		ctx := testutils.CreateCtxWithTenant(tenant)

		// Enable first so toggling off is a real change.
		_, err := m.SetSystemGroupsConfig(ctx, &model.SystemGroupConfig{Enabled: true})
		require.NoError(t, err)

		result, err := m.SetSystemGroupsConfig(ctx, &model.SystemGroupConfig{Enabled: false})

		require.NoError(t, err)
		require.NotNil(t, result)
		assert.False(t, result.Enabled)

		got, err := m.GetSystemGroupingConfig(ctx)
		require.NoError(t, err)
		assert.False(t, got.Enabled)
	})

	t.Run("returns default config when none stored yet", func(t *testing.T) {
		m, _, tenant := SetupTenantConfigManager(t)
		ctx := testutils.CreateCtxWithTenant(tenant)

		got, err := m.GetSystemGroupingConfig(ctx)

		require.NoError(t, err)
		assert.False(t, got.Enabled)
		assert.False(t, got.WarnCoverage)
	})
}

func TestSetTenantLimit(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{Tenant: config.Tenant{SystemLimit: 50, KeyLimit: 10, KeyConfigLimit: 5}}

	t.Run("Should write, get back from config on nil and overwrite", func(t *testing.T) {
		_, db, tenant := SetupTenantConfigManager(t)
		ctx := testutils.CreateCtxWithTenant(tenant)
		m := manager.NewTenantConfigManager(sql.NewRepository(db), testutils.NewTestPlugins(), cfg, nil, nil, nil)

		limits, err := m.SetTenantLimits(ctx, &model.TenantLimits{Systems: new(99), Keys: new(7), KeyConfigs: new(33)})
		require.NoError(t, err)
		assert.Equal(t, 99, *limits.Systems)
		assert.Equal(t, 7, *limits.Keys)
		assert.Equal(t, 33, *limits.KeyConfigs)
		limits, err = m.SetTenantLimits(ctx, &model.TenantLimits{Keys: new(9)})
		require.NoError(t, err)
		assert.Equal(t, cfg.Tenant.SystemLimit, *limits.Systems)
		assert.Equal(t, 9, *limits.Keys)
		assert.Equal(t, cfg.Tenant.KeyConfigLimit, *limits.KeyConfigs)

		res, err := m.GetTenantLimits(ctx)
		require.NoError(t, err)
		assert.Equal(t, cfg.Tenant.SystemLimit, *res.Systems)
		assert.Equal(t, 9, *res.Keys)
		assert.Equal(t, cfg.Tenant.KeyConfigLimit, *res.KeyConfigs)
	})
}

func TestReconcilePermissionsFailureCases(t *testing.T) {
	t.Run("returns error when GetRequiredPermissions fails", func(t *testing.T) {
		km := testplugins.NewTestKeyManagement(true, true).
			WithGetRequiredPermissionsError(ErrForced)
		m, db, tenant := setupTenantConfigManagerWithCerts(
			t, nil,
			testplugins.WithKeyManagement(testplugins.Name, km),
		)
		ctx := testutils.CreateCtxWithTenant(tenant)
		storeKsConfig(t, db, tenant, testutils.NewKeystoreConfig(func(_ *model.KeystoreConfig) {}))

		_, err := m.GetKeystoreConfig(ctx)

		require.Error(t, err)
		assert.ErrorContains(t, err, "GetRequiredPermissions")
	})

	t.Run("returns error when ReconcilePermissions fails", func(t *testing.T) {
		capture := newCapturingKeystoreManagement()
		capture.inner.WithReconcilePermissionsError(ErrForced)
		km := testplugins.NewTestKeyManagement(true, true).
			WithRequiredPermissions(5, []string{"kms:Encrypt"})
		m, db, tenant := setupTenantConfigManagerWithCerts(
			t, nil,
			testplugins.WithKeystoreManagement(testplugins.Name, capture),
			testplugins.WithKeyManagement(testplugins.Name, km),
		)
		ctx := testutils.CreateCtxWithTenant(tenant)
		storeKsConfig(t, db, tenant, testutils.NewKeystoreConfig(func(_ *model.KeystoreConfig) {}))

		_, err := m.GetKeystoreConfig(ctx)

		require.Error(t, err)
		assert.ErrorContains(t, err, "ReconcilePermissions")
	})

	t.Run("PermissionVersion not updated on ReconcilePermissions failure", func(t *testing.T) {
		capture := newCapturingKeystoreManagement()
		capture.inner.WithReconcilePermissionsError(ErrForced)
		km := testplugins.NewTestKeyManagement(true, true).
			WithRequiredPermissions(7, []string{"kms:Encrypt"})
		m, db, tenant := setupTenantConfigManagerWithCerts(
			t, nil,
			testplugins.WithKeystoreManagement(testplugins.Name, capture),
			testplugins.WithKeyManagement(testplugins.Name, km),
		)
		ctx := testutils.CreateCtxWithTenant(tenant)
		storeKsConfig(t, db, tenant, testutils.NewKeystoreConfig(func(_ *model.KeystoreConfig) {}))

		_, err := m.GetKeystoreConfig(ctx)
		require.Error(t, err)

		// The stored PermissionVersion must remain 0 — the failed reconcile must not persist.
		r := sql.NewRepository(db)
		readManager := manager.NewTenantConfigManager(r, testutils.NewTestPlugins(), &config.Config{}, nil, nil, nil)
		stored, found, readErr := readManager.GetStoredDefaultKeystoreConfig(ctx)
		require.NoError(t, readErr)
		require.True(t, found)
		assert.Equal(t, uint32(0), stored.PermissionVersion)
	})
}

func TestGrantTrustFailureCases(t *testing.T) {
	cfg := &config.Config{
		Certificates: config.Certificates{
			RootCertURL:             testutils.TestCertURL,
			ValidityDays:            config.MinCertificateValidityDays,
			DefaultTenantCertPrefix: "test_prefix_",
		},
	}

	t.Run("returns error when GrantTrust(MANAGEMENT) fails", func(t *testing.T) {
		capture := newCapturingKeystoreManagement()
		capture.inner.WithGrantTrustError(ErrForced)
		m, db, tenant := setupTenantConfigManagerWithCerts(
			t, cfg,
			testplugins.WithKeystoreManagement(testplugins.Name, capture),
		)
		ctx := testutils.CreateCtxWithTenant(tenant)

		// Store a config with no KeyManagementConfig so provisionKeyManagementRole is triggered.
		storeKsConfig(t, db, tenant, testutils.NewKeystoreConfig(func(kc *model.KeystoreConfig) {
			kc.KeyManagementConfig = model.ManagementConfig{}
		}))

		_, err := m.GetKeystoreConfig(ctx)

		require.Error(t, err)
		assert.ErrorIs(t, err, manager.ErrGrantTrustFailed)
	})

	t.Run("returns error when GrantTrust(CRYPTO) fails", func(t *testing.T) {
		capture := newCapturingKeystoreManagement()
		capture.inner.WithGrantTrustError(ErrForced)

		cryptoCfg := cryptoCertCfg()

		m, db, tenant := setupTenantConfigManagerWithCerts(
			t, cryptoCfg,
			testplugins.WithKeystoreManagement(testplugins.Name, capture),
		)
		ctx := testutils.CreateCtxWithTenant(tenant)

		// Store a config with no CryptoAccessData so syncCert triggers GrantTrust(CRYPTO).
		storeKsConfig(t, db, tenant, testutils.NewKeystoreConfig(func(kc *model.KeystoreConfig) {
			kc.CryptoAccessData = nil
		}))

		_, err := m.GetKeystoreConfig(ctx)

		require.Error(t, err)
		assert.ErrorIs(t, err, manager.ErrGrantTrustFailed)
	})
}

func TestGetDefaultClientFailureCases(t *testing.T) {
	// All cases exercise getDefaultClient via GetKeystoreConfig with a CertificateManager
	// present so that ensureKeystoreProvisioned runs and calls the client lookup methods.

	t.Run("KeyManagementList error propagates through keystore management client lookup", func(t *testing.T) {
		capture := newCapturingKeystoreManagement()
		m, db, tenant := setupTenantConfigManagerWithCerts(
			t, nil,
			testplugins.WithKeystoreManagement(testplugins.Name, capture),
			testplugins.WithKeyManagementListError(ErrForced),
		)
		ctx := testutils.CreateCtxWithTenant(tenant)
		storeKsConfig(t, db, tenant, testutils.NewKeystoreConfig(func(_ *model.KeystoreConfig) {}))

		_, err := m.GetKeystoreConfig(ctx)

		require.Error(t, err)
		assert.ErrorIs(t, err, manager.ErrGetDefaultKeystore)
	})

	t.Run("empty plugin list returns ErrGetDefaultKeystore", func(t *testing.T) {
		capture := newCapturingKeystoreManagement()
		m, db, tenant := setupTenantConfigManagerWithCerts(
			t, nil,
			testplugins.WithKeystoreManagement(testplugins.Name, capture),
			testplugins.WithNoKeyManagement(),
		)
		ctx := testutils.CreateCtxWithTenant(tenant)
		storeKsConfig(t, db, tenant, testutils.NewKeystoreConfig(func(_ *model.KeystoreConfig) {}))

		_, err := m.GetKeystoreConfig(ctx)

		require.Error(t, err)
		assert.ErrorIs(t, err, manager.ErrGetDefaultKeystore)
	})

	t.Run("plugin present but no default_keystore tag returns ErrGetDefaultKeystore", func(t *testing.T) {
		capture := newCapturingKeystoreManagement()
		// isDefault=false → no default_keystore tag on the plugin.
		km := testplugins.NewTestKeyManagement(false, false)
		m, db, tenant := setupTenantConfigManagerWithCerts(
			t, nil,
			testplugins.WithKeystoreManagement(testplugins.Name, capture),
			testplugins.WithKeyManagement(testplugins.Name, km),
		)
		ctx := testutils.CreateCtxWithTenant(tenant)
		storeKsConfig(t, db, tenant, testutils.NewKeystoreConfig(func(_ *model.KeystoreConfig) {}))

		_, err := m.GetKeystoreConfig(ctx)

		require.Error(t, err)
		assert.ErrorIs(t, err, manager.ErrGetDefaultKeystore)
	})

	t.Run("plugin has default_keystore tag but name not in clients map returns ErrGetDefaultKeystore", func(t *testing.T) {
		capture := newCapturingKeystoreManagement()
		// Plugin's ServiceInfo().Name() returns "TEST" but it is registered under a
		// different map key, so the clients["TEST"] lookup in getDefaultClient fails.
		// WithNoKeyManagement clears the default "TEST" entry first so only the
		// miskeyed plugin remains in the list.
		km := testplugins.NewTestKeyManagement(true, true)
		m, db, tenant := setupTenantConfigManagerWithCerts(
			t, nil,
			testplugins.WithKeystoreManagement(testplugins.Name, capture),
			testplugins.WithNoKeyManagement(),
			testplugins.WithKeyManagement("other-key", km),
		)
		ctx := testutils.CreateCtxWithTenant(tenant)
		storeKsConfig(t, db, tenant, testutils.NewKeystoreConfig(func(_ *model.KeystoreConfig) {}))

		_, err := m.GetKeystoreConfig(ctx)

		require.Error(t, err)
		assert.ErrorIs(t, err, manager.ErrGetDefaultKeystore)
	})
}
