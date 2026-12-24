package manager_test

import (
	"context"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/openkcm/common-sdk/pkg/commoncfg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	cmkapi "github.com/openkcm/cmk/internal/api/cmk/generated"
	"github.com/openkcm/cmk/internal/auditor"
	authz_loader "github.com/openkcm/cmk/internal/authz/loader"
	authz_repo "github.com/openkcm/cmk/internal/authz/repo"
	"github.com/openkcm/cmk/internal/config"
	"github.com/openkcm/cmk/internal/constants"
	eventprocessor "github.com/openkcm/cmk/internal/event-processor"
	"github.com/openkcm/cmk/internal/event-processor/proto"
	"github.com/openkcm/cmk/internal/manager"
	"github.com/openkcm/cmk/internal/model"
	"github.com/openkcm/cmk/internal/multitenancy"
	cmkpluginregistry "github.com/openkcm/cmk/internal/pluginregistry"
	"github.com/openkcm/cmk/internal/repo"
	repoMock "github.com/openkcm/cmk/internal/repo/mock"
	"github.com/openkcm/cmk/internal/repo/sql"
	"github.com/openkcm/cmk/internal/testutils"
	cmkcontext "github.com/openkcm/cmk/utils/context"
	"github.com/openkcm/cmk/utils/crypto"
	"github.com/openkcm/cmk/utils/odata"
)

func kcParams(pagination repo.Pagination, orderby *string) repo.Params {
	var top *int
	if pagination.Top > 0 {
		top = &pagination.Top
	}

	return odata.New(
		odata.WithPagination(&pagination.Skip, top, &pagination.Count),
		odata.WithOrder(orderby, odata.OrderToRepoMap{
			"name":      {DBName: repo.NameField},
			"createdAt": {DBName: repo.CreatedField},
			"createdBy": {DBName: repo.CreatorIDField},
		}),
	)
}

var (
	testAdminGroupIAM = "KMS_test_admin_group"
	adminGroup        = testutils.NewGroup(func(g *model.Group) {
		g.IAMIdentifier = testAdminGroupIAM
		g.Role = constants.KeyAdminRole
	})

	keyConfigWithAdminGroup = testutils.NewKeyConfig(func(kc *model.KeyConfiguration) {
		kc.AdminGroupID = adminGroup.ID
		kc.AdminGroup = *adminGroup
	})
	CreatorName   = "bob@"
	CreatorID     = uuid.NewString()
	cryptoSubject = config.CryptoCertSubject{
		Locality:           []string{},
		OrganizationalUnit: []string{},
		Organization:       []string{},
		Country:            []string{},
		CommonNamePrefix:   "test_",
	}
	TestCertURL = "https://aia.pki.co.test.com/aia/TEST%20Cloud%20Root%20CA.crt"
)

func SetupKeyConfigManager(tb testing.TB) (*manager.KeyConfigManager, *multitenancy.DB, string) {
	tb.Helper()

	db, tenants, dbCfg := testutils.NewTestDB(tb, testutils.TestDBConfig{
		WithOrbital: true,
	})
	r := sql.NewRepository(db)

	cryptoCerts := []config.CryptoCert{
		{
			Name:    "crypto-1",
			Subject: cryptoSubject,
			RootCA:  TestCertURL,
		},
	}

	bytes, err := yaml.Marshal(cryptoCerts)
	assert.NoError(tb, err)

	cfg := &config.Config{
		Certificates: config.Certificates{
			RootCertURL:  TestCertURL,
			ValidityDays: config.MinCertificateValidityDays,
		},
		CryptoLayer: config.CryptoLayer{
			CertX509Trusts: commoncfg.SourceRef{
				Source: commoncfg.EmbeddedSourceValue,
				Value:  string(bytes),
			},
		},
		Database: dbCfg,
	}
	cmkAuditor := auditor.New(tb.Context(), cfg)

	svcRegistry, err := cmkpluginregistry.New(tb.Context(), cfg)
	assert.NoError(tb, err)

	certManager := manager.NewCertificateManager(tb.Context(), r, svcRegistry, cfg)

	authzRepoLoader := authz_loader.NewRepoAuthzLoader(tb.Context(),
		r, &config.Config{})

	authzRepo := authz_repo.NewAuthzRepo(r, authzRepoLoader)

	userManager := manager.NewUserManager(authzRepo, cmkAuditor)
	rlm := manager.NewResourceLabelManager(authzRepo)
	tagManager := manager.NewTagManager(rlm)

	eventFactory, err := eventprocessor.NewEventFactory(tb.Context(), cfg, r)
	assert.NoError(tb, err)

	m := manager.NewKeyConfigManager(r, certManager, userManager, tagManager, cmkAuditor, eventFactory, cfg, nil)

	return m, db, tenants[0]
}

func TestNewKeyConfigManager(t *testing.T) {
	t.Parallel()

	t.Run("Should create key config manager", func(t *testing.T) {
		m, _, _ := SetupKeyConfigManager(t)
		assert.NotNil(t, m)
	})
}

func TestGetKeyConfigurations(t *testing.T) {
	t.Parallel()

	m, db, tenant := SetupKeyConfigManager(t)
	assert.NotNil(t, m)
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	r := sql.NewRepository(db)

	expected := []*model.KeyConfiguration{
		testutils.NewKeyConfig(func(c *model.KeyConfiguration) {
			c.AdminGroupID = adminGroup.ID
			c.AdminGroup = *adminGroup
		}),
		testutils.NewKeyConfig(func(c *model.KeyConfiguration) {
			c.AdminGroupID = adminGroup.ID
			c.AdminGroup = *adminGroup
		}),
	}

	for _, i := range expected {
		testutils.CreateTestEntities(ctx, t, r, i)
	}

	t.Run("Should get key configuration - IAM filter", func(t *testing.T) {
		ctxWithGroups := testutils.InjectBusinessUserDataIntoContext(
			ctx,
			"example-user",
			[]string{testAdminGroupIAM, "some_other_group"},
		)

		ctxWithGroups = cmkcontext.InjectRequestID(ctxWithGroups, uuid.NewString())

		pagination := repo.Pagination{
			Skip:  constants.DefaultSkip,
			Top:   constants.DefaultTop,
			Count: true,
		}
		actual, total, err := m.GetKeyConfigurations(ctxWithGroups, manager.KeyConfigFilter{Params: kcParams(pagination, nil)})
		assert.NoError(t, err)
		assert.Equal(t, len(expected), total)

		expectedNamesByID := make(map[uuid.UUID]string, len(expected))
		for _, e := range expected {
			expectedNamesByID[e.ID] = e.Name
		}

		for _, a := range actual {
			name, ok := expectedNamesByID[a.ID]
			assert.True(t, ok)
			assert.Equal(t, name, a.Name)
		}
	})

	t.Run("Should get key configurations - Auditor read", func(t *testing.T) {
		testAuditorGroupIAM := "KMS_test_auditor_group"
		auditorGroup := testutils.NewGroup(func(g *model.Group) {
			g.IAMIdentifier = testAuditorGroupIAM
			g.Role = constants.TenantAuditorRole
		})

		ctx := testutils.InjectBusinessUserDataIntoContext(
			ctx,
			"example-user",
			[]string{testAuditorGroupIAM, "some_other_group"},
		)

		ctx = cmkcontext.InjectRequestID(ctx, uuid.NewString())

		testutils.CreateTestEntities(ctx, t, r, auditorGroup)
		pagination := repo.Pagination{
			Skip:  constants.DefaultSkip,
			Top:   constants.DefaultTop,
			Count: true,
		}
		actual, total, err := m.GetKeyConfigurations(ctx, manager.KeyConfigFilter{Params: kcParams(pagination, nil)})
		assert.NoError(t, err)
		assert.NotEqual(t, 0, total)
		assert.NotEmpty(t, actual)
	})

	t.Run("Should get 0 key configuration - no access", func(t *testing.T) {
		ctxWithGroups := testutils.InjectBusinessUserDataIntoContext(
			ctx,
			"example-user",
			[]string{"group-no-access", "some_other_group"},
		)

		ctxWithGroups = cmkcontext.InjectRequestID(ctxWithGroups, uuid.NewString())

		pagination := repo.Pagination{
			Skip: constants.DefaultSkip,
			Top:  constants.DefaultTop,
		}
		_, total, err := m.GetKeyConfigurations(ctxWithGroups, manager.KeyConfigFilter{Params: kcParams(pagination, nil)})
		assert.NoError(t, err)
		assert.Equal(t, 0, total)
	})

	t.Run("Should get 0 key configuration - empty IAMGroups", func(t *testing.T) {
		ctxWithGroups := testutils.InjectBusinessUserDataIntoContext(
			ctx,
			"example-user",
			[]string{},
		)
		pagination := repo.Pagination{
			Skip: constants.DefaultSkip,
			Top:  constants.DefaultTop,
		}
		_, total, err := m.GetKeyConfigurations(ctxWithGroups, manager.KeyConfigFilter{Params: kcParams(pagination, nil)})
		assert.NoError(t, err)
		assert.Equal(t, 0, total)
	})

	t.Run("Should get 1 key configuration - adminGroup2", func(t *testing.T) {
		adminGroupName2 := "KMS_admin_group_2"
		adminGroup2 := testutils.NewGroup(func(g *model.Group) {
			g.IAMIdentifier = adminGroupName2
			g.Role = constants.KeyAdminRole
		})
		keyConfig2 := testutils.NewKeyConfig(func(kc *model.KeyConfiguration) {
			kc.AdminGroupID = adminGroup2.ID
			kc.AdminGroup = *adminGroup2
		})
		testutils.CreateTestEntities(ctx, t, r, adminGroup2, keyConfig2)

		// Create context with user's IAM groups including only adminGroup2
		ctxWithGroups := testutils.InjectBusinessUserDataIntoContext(
			ctx,
			"example-user",
			[]string{adminGroupName2, "some_other_group"},
		)
		pagination := repo.Pagination{
			Skip:  constants.DefaultSkip,
			Top:   constants.DefaultTop,
			Count: true,
		}
		_, total, err := m.GetKeyConfigurations(ctxWithGroups, manager.KeyConfigFilter{Params: kcParams(pagination, nil)})
		assert.NoError(t, err)
		assert.Equal(t, 1, total)
	})

	t.Run("Should err getting key configuration", func(t *testing.T) {
		forced := testutils.NewDBErrorForced(db, ErrForced)

		forced.Register()
		defer forced.Unregister()

		pagination := repo.Pagination{
			Skip: constants.DefaultSkip,
			Top:  constants.DefaultTop,
		}
		_, _, err := m.GetKeyConfigurations(t.Context(), manager.KeyConfigFilter{Params: kcParams(pagination, nil)})
		assert.Error(t, err)
	})

	t.Run("Should get user keyconfig count", func(t *testing.T) {
		ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
		ctx = cmkcontext.InjectRequestID(ctx, uuid.NewString())

		testKeyAdminGroupIAM := "KMS_test_auditor_group2"
		groupA := testutils.NewGroup(func(g *model.Group) {
			g.IAMIdentifier = testKeyAdminGroupIAM
			g.Role = constants.KeyAdminRole
		})
		groupB := testutils.NewGroup(func(_ *model.Group) {})
		testutils.CreateTestEntities(ctx, t, r, groupA, groupB)
		kcCount := 10
		for i := range 2 {
			var g *model.Group
			if i%2 == 1 {
				g = groupA
			} else {
				g = groupB
			}

			for range kcCount {
				kc := testutils.NewKeyConfig(func(kc *model.KeyConfiguration) {
					kc.AdminGroup = *g
					kc.AdminGroupID = g.ID
				})
				testutils.CreateTestEntities(ctx, t, r, kc)
				for range 2 {
					k := testutils.NewKey(func(k *model.Key) {
						k.KeyConfigurationID = kc.ID
					})
					testutils.CreateTestEntities(ctx, t, r, k)
				}
			}
		}

		ctx = testutils.InjectBusinessUserDataIntoContext(ctx, uuid.NewString(), []string{groupA.IAMIdentifier})
		_, count, err := m.GetKeyConfigurations(ctx, manager.KeyConfigFilter{Params: kcParams(repo.Pagination{Count: true}, nil)})
		assert.NoError(t, err)
		assert.Equal(t, kcCount, count)
	})
}

func TestGetKeyConfigurationsOrdering(t *testing.T) {
	t.Parallel()

	m, db, tenant := SetupKeyConfigManager(t)
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	ctx = testutils.InjectBusinessUserDataIntoContext(ctx, "example-user", []string{testAdminGroupIAM})
	ctx = cmkcontext.InjectRequestID(ctx, uuid.NewString())
	r := sql.NewRepository(db)

	names := []string{"config-charlie", "config-alpha", "config-bravo"}
	for _, name := range names {
		testutils.CreateTestEntities(ctx, t, r, testutils.NewKeyConfig(func(c *model.KeyConfiguration) {
			c.Name = name
			c.AdminGroupID = adminGroup.ID
			c.AdminGroup = *adminGroup
		}))
	}

	pagination := repo.Pagination{Skip: constants.DefaultSkip, Top: constants.DefaultTop}

	t.Run("orders by name ascending", func(t *testing.T) {
		orderby := "name asc"
		actual, _, err := m.GetKeyConfigurations(ctx, manager.KeyConfigFilter{Params: kcParams(pagination, &orderby)})
		assert.NoError(t, err)
		require.Len(t, actual, 3)
		assert.Equal(t, "config-alpha", actual[0].Name)
		assert.Equal(t, "config-bravo", actual[1].Name)
		assert.Equal(t, "config-charlie", actual[2].Name)
	})

	t.Run("orders by name descending", func(t *testing.T) {
		orderby := "name desc"
		actual, _, err := m.GetKeyConfigurations(ctx, manager.KeyConfigFilter{Params: kcParams(pagination, &orderby)})
		assert.NoError(t, err)
		require.Len(t, actual, 3)
		assert.Equal(t, "config-charlie", actual[0].Name)
		assert.Equal(t, "config-bravo", actual[1].Name)
		assert.Equal(t, "config-alpha", actual[2].Name)
	})
}

func TestTotalSystemAndKey(t *testing.T) {
	t.Parallel()

	t.Run("Should get keyconfig with two keys and one system", func(t *testing.T) {
		m, db, tenant := SetupKeyConfigManager(t)
		assert.NotNil(t, m)
		r := sql.NewRepository(db)

		group := testutils.NewGroup(func(_ *model.Group) {})

		keyConfig := testutils.NewKeyConfig(func(c *model.KeyConfiguration) {
			c.Name = uuid.NewString()
			c.AdminGroupID = group.ID
		})

		ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
		ctx = testutils.InjectBusinessUserDataIntoContext(ctx, uuid.NewString(), []string{keyConfig.AdminGroup.IAMIdentifier})
		ctx = cmkcontext.InjectRequestID(ctx, uuid.NewString())

		sys := &model.System{
			ID:                 uuid.New(),
			Identifier:         uuid.NewString(),
			Type:               "SYSTEM",
			KeyConfigurationID: &keyConfig.ID,
		}

		key1 := &model.Key{
			ID:                 uuid.New(),
			Name:               uuid.NewString(),
			KeyType:            cmkapi.KeyTypeBYOK,
			Algorithm:          cmkapi.KeyAlgorithmAES256,
			KeyConfigurationID: keyConfig.ID,
		}

		key2 := &model.Key{
			ID:                 uuid.New(),
			Name:               uuid.NewString(),
			KeyType:            cmkapi.KeyTypeBYOK,
			Algorithm:          cmkapi.KeyAlgorithmAES256,
			KeyConfigurationID: keyConfig.ID,
		}

		testutils.CreateTestEntities(ctx, t, r, group, keyConfig, sys, key1, key2)
		k, err := m.GetKeyConfigurationByID(ctx, keyConfig.ID, false)
		assert.NoError(t, err)
		assert.Equal(t, 2, k.TotalKeys)
		assert.Equal(t, 1, k.TotalSystems)
	})

	t.Run("Should get no entries on deleted keyconfig with items referencing it", func(t *testing.T) {
		m, db, tenant := SetupKeyConfigManager(t)
		assert.NotNil(t, m)
		r := sql.NewRepository(db)

		group := testutils.NewGroup(func(_ *model.Group) {})

		keyConfig := testutils.NewKeyConfig(func(c *model.KeyConfiguration) {
			c.Name = uuid.NewString()
			c.AdminGroupID = group.ID
		})

		sys := &model.System{
			ID:                 uuid.New(),
			Identifier:         uuid.NewString(),
			Type:               "SYSTEM",
			KeyConfigurationID: &keyConfig.ID,
		}

		ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
		ctx = testutils.InjectBusinessUserDataIntoContext(ctx, uuid.NewString(), []string{keyConfig.AdminGroup.IAMIdentifier})
		ctx = cmkcontext.InjectRequestID(ctx, uuid.NewString())

		testutils.CreateTestEntities(ctx, t, r, group, keyConfig, sys)

		k, err := m.GetKeyConfigurationByID(ctx, keyConfig.ID, false)
		assert.NoError(t, err)
		assert.Equal(t, 0, k.TotalKeys)
		assert.Equal(t, 1, k.TotalSystems)

		// Force delete item as items have to disconnected first
		// before keyconfig deletion
		_, err = r.Delete(ctx, keyConfig, *repo.NewQuery())
		assert.NoError(t, err)

		_, count, err := m.GetKeyConfigurations(ctx, manager.KeyConfigFilter{Params: kcParams(repo.Pagination{}, nil)})
		assert.NoError(t, err)
		assert.Equal(t, 0, count)
	})
}

func TestKeyConfigurationsWithGroupID(t *testing.T) {
	t.Parallel()

	m, db, tenant := SetupKeyConfigManager(t)
	assert.NotNil(t, m)
	r := sql.NewRepository(db)

	keyConfig := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {})

	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	ctx = testutils.InjectBusinessUserDataIntoContext(ctx, uuid.NewString(), []string{keyConfig.AdminGroup.IAMIdentifier})
	ctx = cmkcontext.InjectRequestID(ctx, uuid.NewString())

	testutils.CreateTestEntities(ctx, t, r, keyConfig)

	t.Run("Should get key configuration and group", func(t *testing.T) {
		pagination := repo.Pagination{
			Skip: constants.DefaultSkip,
			Top:  constants.DefaultTop,
		}
		actual, _, err := m.GetKeyConfigurations(ctx, manager.KeyConfigFilter{Params: kcParams(pagination, nil)})
		assert.NoError(t, err)
		assert.Equal(t, keyConfig.AdminGroupID, actual[0].AdminGroupID)
	})

	t.Run("Should error for non-existing group", func(t *testing.T) {
		badKeyConfig := testutils.NewKeyConfig(func(c *model.KeyConfiguration) {
			c.AdminGroupID = uuid.New()
		})

		_, err := m.PostKeyConfigurations(ctx, badKeyConfig)
		assert.Error(t, err)
		assert.ErrorIs(t, err, manager.ErrInvalidKeyAdminGroup)
	})
}

func TestPostKeyConfigurations(t *testing.T) {
	t.Parallel()

	m, db, tenant := SetupKeyConfigManager(t)
	assert.NotNil(t, m)
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	r := sql.NewRepository(db)
	// Create test admin group
	testutils.CreateTestEntities(ctx, t, r, adminGroup)

	t.Run("Should create key configuration", func(t *testing.T) {
		keyConfig := testutils.NewKeyConfig(func(c *model.KeyConfiguration) {
			c.AdminGroupID = adminGroup.ID
			c.AdminGroup = *adminGroup
			c.CreatorID = CreatorID
		})

		ctx := testutils.InjectBusinessUserDataIntoContext(
			ctx,
			"example-user",
			[]string{testAdminGroupIAM, keyConfig.AdminGroup.IAMIdentifier},
		)

		actual, err := m.PostKeyConfigurations(ctx, keyConfig)
		assert.NoError(t, err)
		assert.Equal(t, keyConfig.ID, actual.ID)
		assert.Equal(t, keyConfig.Name, actual.Name)
		assert.Equal(t, adminGroup.ID, actual.AdminGroupID)
		assert.Equal(t, CreatorID, actual.CreatorID)
	})

	t.Run("Should error on empty keyconfig name", func(t *testing.T) {
		keyConfig := testutils.NewKeyConfig(func(c *model.KeyConfiguration) {
			c.AdminGroupID = adminGroup.ID
			c.AdminGroup = *adminGroup
			c.CreatorID = CreatorID
			c.Name = "  "
		})

		ctx := testutils.InjectBusinessUserDataIntoContext(
			ctx,
			"example-user",
			[]string{testAdminGroupIAM, keyConfig.AdminGroup.IAMIdentifier},
		)

		_, err := m.PostKeyConfigurations(ctx, keyConfig)
		assert.ErrorIs(t, err, manager.ErrNameCannotBeEmpty)
	})

	t.Run("Should error when wrong group admin role - TENANT_ADMINISTRATOR", func(t *testing.T) {
		wrongRoleGroup := testutils.NewGroup(func(g *model.Group) {
			g.IAMIdentifier = "KMS_wrong_role_group"
			g.Role = constants.TenantAdminRole
		})

		keyConfig := testutils.NewKeyConfig(func(c *model.KeyConfiguration) {
			c.AdminGroupID = wrongRoleGroup.ID
			c.AdminGroup = *wrongRoleGroup
			c.CreatorID = CreatorID
		})

		ctxWithGroups := testutils.InjectBusinessUserDataIntoContext(
			ctx,
			"example-user",
			[]string{wrongRoleGroup.IAMIdentifier},
		)

		_, err := m.PostKeyConfigurations(ctxWithGroups, keyConfig)
		assert.ErrorIs(t, err, manager.ErrInvalidKeyAdminGroup)
	})

	t.Run("Should error when wrong group admin role - TENANT_AUDITOR", func(t *testing.T) {
		wrongRoleGroup := testutils.NewGroup(func(g *model.Group) {
			g.IAMIdentifier = "KMS_wrong_role_group"
			g.Role = constants.TenantAuditorRole
		})

		keyConfig := testutils.NewKeyConfig(func(c *model.KeyConfiguration) {
			c.AdminGroupID = wrongRoleGroup.ID
			c.AdminGroup = *wrongRoleGroup
		})

		ctxWithGroups := testutils.InjectBusinessUserDataIntoContext(
			ctx,
			"example-user",
			[]string{wrongRoleGroup.IAMIdentifier},
		)

		_, err := m.PostKeyConfigurations(ctxWithGroups, keyConfig)
		assert.ErrorIs(t, err, manager.ErrInvalidKeyAdminGroup)
	})

	t.Run("Should allow creation when user belongs to admin group", func(t *testing.T) {
		ctxWithGroups := testutils.InjectBusinessUserDataIntoContext(
			ctx,
			"example-user",
			[]string{testAdminGroupIAM, "some_other_group"},
		)

		keyConfig := testutils.NewKeyConfig(func(c *model.KeyConfiguration) {
			c.AdminGroupID = adminGroup.ID
			c.AdminGroup = *adminGroup
		})

		actual, err := m.PostKeyConfigurations(ctxWithGroups, keyConfig)
		assert.NoError(t, err)
		assert.Equal(t, keyConfig.ID, actual.ID)
		assert.Equal(t, keyConfig.Name, actual.Name)
	})

	t.Run("Should deny creation when user does not belong to admin group", func(t *testing.T) {
		ctxWithGroups := testutils.InjectBusinessUserDataIntoContext(
			ctx,
			"example-user",
			[]string{"KMS_different_group", "some_other_group"},
		)

		keyConfig := testutils.NewKeyConfig(func(c *model.KeyConfiguration) {
			c.AdminGroupID = adminGroup.ID
			c.AdminGroup = *adminGroup
		})

		_, err := m.PostKeyConfigurations(ctxWithGroups, keyConfig)
		assert.ErrorIs(t, err, manager.ErrKeyConfigurationNotAllowed)
	})

	t.Run("Should deny creation when no groups in context", func(t *testing.T) {
		ctxWithoutGroups := testutils.CreateCtxWithTenant(tenant)

		keyConfig := testutils.NewKeyConfig(func(c *model.KeyConfiguration) {
			c.AdminGroupID = adminGroup.ID
			c.AdminGroup = *adminGroup
		})

		_, err := m.PostKeyConfigurations(ctxWithoutGroups, keyConfig)
		assert.ErrorIs(t, err, cmkcontext.ErrExtractBusinessUserData)
	})

	t.Run("Should deny creation when empty groups in context", func(t *testing.T) {
		ctxWithEmptyGroups := testutils.InjectBusinessUserDataIntoContext(
			ctx,
			"example-user",
			[]string{},
		)

		keyConfig := testutils.NewKeyConfig(func(c *model.KeyConfiguration) {
			c.AdminGroupID = adminGroup.ID
		})

		_, err := m.PostKeyConfigurations(ctxWithEmptyGroups, keyConfig)
		assert.ErrorIs(t, err, manager.ErrKeyConfigurationNotAllowed)
	})

	t.Run("Should error for non-existing admin group", func(t *testing.T) {
		keyConfig := testutils.NewKeyConfig(func(c *model.KeyConfiguration) {
			c.AdminGroupID = uuid.New()
		})

		_, err := m.PostKeyConfigurations(ctx, keyConfig)
		assert.ErrorIs(t, err, manager.ErrInvalidKeyAdminGroup)
	})
}

func TestPostKeyConfigurationsKeyConfigLimit(t *testing.T) {
	t.Parallel()

	t.Run("Should allow creation when under key config limit", func(t *testing.T) {
		m, db, tenant := SetupKeyConfigManagerWithKeyConfigLimit(t, 2)
		ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
		r := sql.NewRepository(db)
		testutils.CreateTestEntities(ctx, t, r, adminGroup)

		keyConfig := testutils.NewKeyConfig(func(c *model.KeyConfiguration) {
			c.AdminGroupID = adminGroup.ID
			c.AdminGroup = *adminGroup
			c.CreatorID = CreatorID
		})
		ctxWithGroups := testutils.InjectBusinessUserDataIntoContext(
			ctx,
			"example-user",
			[]string{testAdminGroupIAM, keyConfig.AdminGroup.IAMIdentifier},
		)

		actual, err := m.PostKeyConfigurations(ctxWithGroups, keyConfig)
		assert.NoError(t, err)
		assert.Equal(t, keyConfig.ID, actual.ID)
	})

	t.Run("Should block creation when key config limit reached", func(t *testing.T) {
		m, db, tenant := SetupKeyConfigManagerWithKeyConfigLimit(t, 1)
		ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
		r := sql.NewRepository(db)
		testutils.CreateTestEntities(ctx, t, r, adminGroup)

		existing := testutils.NewKeyConfig(func(c *model.KeyConfiguration) {
			c.AdminGroupID = adminGroup.ID
		})
		testutils.CreateTestEntities(ctx, t, r, existing)

		keyConfig := testutils.NewKeyConfig(func(c *model.KeyConfiguration) {
			c.AdminGroupID = adminGroup.ID
			c.AdminGroup = *adminGroup
			c.CreatorID = CreatorID
		})
		ctxWithGroups := testutils.InjectBusinessUserDataIntoContext(
			ctx,
			"example-user",
			[]string{testAdminGroupIAM, keyConfig.AdminGroup.IAMIdentifier},
		)

		_, err := m.PostKeyConfigurations(ctxWithGroups, keyConfig)
		assert.ErrorIs(t, err, manager.ErrKeyConfigLimitExceeded)
	})
}

func TestGetKeyConfigurationsByID(t *testing.T) {
	t.Parallel()

	m, db, tenant := SetupKeyConfigManager(t)
	assert.NotNil(t, m)
	r := sql.NewRepository(db)

	expected := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {})

	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	ctx = testutils.InjectBusinessUserDataIntoContext(ctx, uuid.NewString(), []string{expected.AdminGroup.IAMIdentifier})

	testutils.CreateTestEntities(ctx, t, r, expected)

	// Create a key configuration with an admin group
	testutils.CreateTestEntities(ctx, t, r, adminGroup, keyConfigWithAdminGroup)

	t.Run("Should get key configuration", func(t *testing.T) {
		actual, err := m.GetKeyConfigurationByID(ctx, expected.ID, false)
		assert.NoError(t, err)

		assert.Equal(t, expected.ID, actual.ID)
		assert.Equal(t, expected.Name, actual.Name)
	})

	t.Run("Should allow access when internal user", func(t *testing.T) {
		ctxSys, err := cmkcontext.BusinessToInternalContext(ctx,
			constants.InternalTaskWorkflowApproversRole)
		assert.NoError(t, err)

		actual, err := m.GetKeyConfigurationByID(ctxSys, keyConfigWithAdminGroup.ID, false)
		assert.NoError(t, err)
		assert.Equal(t, keyConfigWithAdminGroup.ID, actual.ID)
		assert.Equal(t, keyConfigWithAdminGroup.Name, actual.Name)
	})

	t.Run("Should allow access when user belongs to admin group", func(t *testing.T) {
		// Create context with user's IAM groups including the admin group
		ctxWithGroups := testutils.InjectBusinessUserDataIntoContext(
			ctx,
			"example-user",
			[]string{testAdminGroupIAM, "some_other_group"},
		)

		actual, err := m.GetKeyConfigurationByID(ctxWithGroups, keyConfigWithAdminGroup.ID, false)
		assert.NoError(t, err)
		assert.Equal(t, keyConfigWithAdminGroup.ID, actual.ID)
		assert.Equal(t, keyConfigWithAdminGroup.Name, actual.Name)
	})

	t.Run("Should allow read access for auditors on non managed keyconfig", func(t *testing.T) {
		testAuditorGroupIAM := "KMS_test_auditor_group"
		auditorGroup := testutils.NewGroup(func(g *model.Group) {
			g.IAMIdentifier = testAuditorGroupIAM
			g.Role = constants.TenantAuditorRole
		})
		keyConfig := testutils.NewKeyConfig(func(kc *model.KeyConfiguration) {})

		ctx := testutils.InjectBusinessUserDataIntoContext(
			ctx,
			"example-user",
			[]string{testAuditorGroupIAM, "some_other_group"},
		)
		testutils.CreateTestEntities(ctx, t, r, auditorGroup, keyConfig)
		actual, err := m.GetKeyConfigurationByID(ctx, keyConfig.ID, false)
		assert.NoError(t, err)
		assert.Equal(t, keyConfig.ID, actual.ID)
		assert.Equal(t, keyConfig.Name, actual.Name)
	})

	t.Run("Should deny access when user does not belong to admin group", func(t *testing.T) {
		// Create context with user's IAM groups NOT including the admin group
		ctxWithGroups := testutils.InjectBusinessUserDataIntoContext(
			ctx,
			"example-user",
			[]string{"KMS_different_group", "some_other_group"},
		)

		_, err := m.GetKeyConfigurationByID(ctxWithGroups, keyConfigWithAdminGroup.ID, false)
		assert.ErrorIs(t, err, manager.ErrKeyConfigurationNotAllowed)
	})

	t.Run("Should deny access when no groups in context", func(t *testing.T) {
		// Test without any groups in context - should work as before
		ctxWithoutGroups := testutils.CreateCtxWithTenant(tenant)

		_, err := m.GetKeyConfigurationByID(ctxWithoutGroups, expected.ID, false)
		assert.ErrorIs(t, err, cmkcontext.ErrExtractBusinessUserData)
	})
	t.Run("Should deny access when empty groups in context", func(t *testing.T) {
		// Test with empty groups slice - should work as before
		ctxWithEmptyGroups := testutils.InjectBusinessUserDataIntoContext(
			ctx,
			"example-user",
			[]string{},
		)

		_, err := m.GetKeyConfigurationByID(ctxWithEmptyGroups, expected.ID, false)
		assert.ErrorIs(t, err, manager.ErrKeyConfigurationNotAllowed)
	})
}

func TestUpdateKeyConfigurations(t *testing.T) {
	t.Parallel()

	m, db, tenant := SetupKeyConfigManager(t)
	assert.NotNil(t, m)
	r := sql.NewRepository(db)

	id := uuid.New()
	key := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = id
	})

	expected := testutils.NewKeyConfig(func(c *model.KeyConfiguration) {
		c.ID = id
	})

	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	ctx = testutils.InjectBusinessUserDataIntoContext(ctx, uuid.NewString(), []string{expected.AdminGroup.IAMIdentifier})

	testutils.CreateTestEntities(ctx, t, r, key, expected, adminGroup, keyConfigWithAdminGroup)

	t.Run("Should update name and description", func(t *testing.T) {
		actual, err := m.UpdateKeyConfigurationByID(
			ctx,
			expected.ID,
			cmkapi.KeyConfigurationPatch{
				Name:        new("test-name"),
				Description: new("test-description"),
			},
		)
		assert.NoError(t, err)

		expected := expected
		expected.Name = "test-name"
		expected.Description = "test-description"
		assert.Equal(t, expected.ID, actual.ID)
		assert.Equal(t, expected.Name, actual.Name)
	})

	t.Run("Should error on empty name", func(t *testing.T) {
		_, err := m.UpdateKeyConfigurationByID(
			ctx,
			expected.ID,
			cmkapi.KeyConfigurationPatch{
				Description: new("test-description"),
				Name:        new(""),
			},
		)
		assert.ErrorIs(t, err, manager.ErrNameCannotBeEmpty)
	})

	t.Run("Should error on name with only spaces", func(t *testing.T) {
		_, err := m.UpdateKeyConfigurationByID(
			ctx,
			expected.ID,
			cmkapi.KeyConfigurationPatch{
				Description: new("test-description"),
				Name:        new("   "),
			},
		)
		assert.ErrorIs(t, err, manager.ErrNameCannotBeEmpty)
	})

	t.Run("Should error on non existing key config", func(t *testing.T) {
		_, err := m.UpdateKeyConfigurationByID(
			ctx,
			uuid.New(),
			cmkapi.KeyConfigurationPatch{
				Description: new("test-description"),
				Name:        new("test-name"),
			},
		)
		assert.ErrorIs(t, err, manager.ErrKeyConfigurationNotAllowed)
	})

	t.Run("Should error updating key config", func(t *testing.T) {
		forced := testutils.NewDBErrorForced(db, ErrForced).WithUpdate()
		forced.Register()
		t.Cleanup(func() {
			forced.Unregister()
		})

		_, err := m.UpdateKeyConfigurationByID(
			ctx,
			expected.ID,
			cmkapi.KeyConfigurationPatch{
				Description: new("test-description"),
				Name:        new("test-name"),
			},
		)
		assert.ErrorIs(t, err, manager.ErrUpdateKeyConfiguration)
	})

	t.Run("Should allow update when user belongs to admin group", func(t *testing.T) {
		// Create context with proper client data including user's IAM groups
		ctxWithGroups := testutils.InjectBusinessUserDataIntoContext(
			ctx,
			"example-user",
			[]string{testAdminGroupIAM, "some_other_group"},
		)

		actual, err := m.UpdateKeyConfigurationByID(
			ctxWithGroups,
			keyConfigWithAdminGroup.ID,
			cmkapi.KeyConfigurationPatch{
				Name:        new("updated-name"),
				Description: new("updated-description"),
			},
		)
		assert.NoError(t, err)
		assert.Equal(t, keyConfigWithAdminGroup.ID, actual.ID)
		assert.Equal(t, "updated-name", actual.Name)
		assert.Equal(t, "updated-description", actual.Description)
	})

	t.Run("Should deny update when user does not belongs to admin group", func(t *testing.T) {
		// Create context with proper client data with user's IAM groups NOT including the admin group
		ctxWithGroups := testutils.InjectBusinessUserDataIntoContext(
			ctx,
			"example-user",
			[]string{"KMS_different_group", "some_other_group"},
		)

		_, err := m.UpdateKeyConfigurationByID(
			ctxWithGroups,
			keyConfigWithAdminGroup.ID,
			cmkapi.KeyConfigurationPatch{
				Name:        new("updated-name"),
				Description: new("updated-description"),
			},
		)
		assert.ErrorIs(t, err, manager.ErrKeyConfigurationNotAllowed)
	})

	t.Run("Should deny update when no groups in context", func(t *testing.T) {
		ctxWithoutGroups := testutils.CreateCtxWithTenant(tenant)

		_, err := m.UpdateKeyConfigurationByID(
			ctxWithoutGroups,
			expected.ID,
			cmkapi.KeyConfigurationPatch{
				Name:        new("backward-compat-name"),
				Description: new("backward-compat-description"),
			},
		)
		assert.ErrorIs(t, err, cmkcontext.ErrExtractBusinessUserData)
	})

	t.Run("Should deny update when empty groups in context", func(t *testing.T) {
		// Test with empty groups slice - should work as before
		ctxWithEmptyGroups := testutils.InjectBusinessUserDataIntoContext(
			ctx,
			"example-user",
			[]string{},
		)

		_, err := m.UpdateKeyConfigurationByID(
			ctxWithEmptyGroups,
			expected.ID,
			cmkapi.KeyConfigurationPatch{
				Name:        new("empty-groups-name"),
				Description: new("empty-groups-description"),
			},
		)
		assert.ErrorIs(t, err, manager.ErrKeyConfigurationNotAllowed)
	})

	t.Run("Should update primary key and existing events", func(t *testing.T) {
		keyConfigID := uuid.New()

		oldPrimaryKey := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfigID
		})
		key := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfigID
		})

		keyConfig := testutils.NewKeyConfig(func(k *model.KeyConfiguration) {
			k.ID = keyConfigID
			k.PrimaryKeyID = &oldPrimaryKey.ID
		})

		sys := testutils.NewSystem(func(s *model.System) {
			s.KeyConfigurationID = new(keyConfig.ID)
		})

		data := eventprocessor.SystemActionJobData{
			KeyIDTo: oldPrimaryKey.ID.String(),
		}
		dataBytes, err := json.Marshal(data)
		assert.NoError(t, err)

		event := &model.Event{
			Identifier: uuid.NewString(),
			Type:       proto.TaskType_SYSTEM_SWITCH.String(),
			Data:       dataBytes,
		}

		testutils.CreateTestEntities(ctx, t, r, oldPrimaryKey, key, keyConfig, sys, event)
		ctx := testutils.InjectBusinessUserDataIntoContext(ctx, uuid.NewString(), []string{keyConfig.AdminGroup.IAMIdentifier})

		keyConfig, err = m.UpdateKeyConfigurationByID(
			ctx,
			keyConfig.ID,
			cmkapi.KeyConfigurationPatch{
				PrimaryKeyID: new(key.ID),
			},
		)
		assert.NoError(t, err)
		assert.Equal(t, key.ID, *keyConfig.PrimaryKeyID)

		_, err = r.First(ctx, event, *repo.NewQuery())
		assert.NoError(t, err)
		jobData, err := eventprocessor.GetSystemJobData(event)
		assert.NoError(t, err)
		assert.Equal(t, key.ID.String(), jobData.KeyIDTo)
	})

	t.Run("Should error on set primary on target disabled key", func(t *testing.T) {
		keyConfigID := uuid.New()
		sourceKey := testutils.NewKey(func(k *model.Key) {
			k.State = cmkapi.KeyStateENABLED
			k.KeyConfigurationID = keyConfigID
		})

		targetKey := testutils.NewKey(func(k *model.Key) {
			k.State = cmkapi.KeyStateDISABLED
			k.KeyConfigurationID = keyConfigID
		})

		keyConfig := testutils.NewKeyConfig(func(k *model.KeyConfiguration) {
			k.ID = keyConfigID
			k.PrimaryKeyID = &sourceKey.ID
		})
		testutils.CreateTestEntities(ctx, t, r, sourceKey, keyConfig, targetKey)
		ctx := testutils.InjectBusinessUserDataIntoContext(ctx, uuid.NewString(), []string{keyConfig.AdminGroup.IAMIdentifier})

		_, err := m.UpdateKeyConfigurationByID(
			ctx,
			keyConfig.ID,
			cmkapi.KeyConfigurationPatch{
				PrimaryKeyID: new(targetKey.ID),
			},
		)
		assert.ErrorIs(t, err, manager.ErrKeyIsNotEnabled)
	})

	t.Run("Should error on set primary on source disabled key", func(t *testing.T) {
		keyConfigID := uuid.New()
		sourceKey := testutils.NewKey(func(k *model.Key) {
			k.State = cmkapi.KeyStateDISABLED
			k.KeyConfigurationID = keyConfigID
		})

		targetKey := testutils.NewKey(func(k *model.Key) {
			k.State = cmkapi.KeyStateENABLED
			k.KeyConfigurationID = keyConfigID
		})
		keyConfig := testutils.NewKeyConfig(func(k *model.KeyConfiguration) {
			k.PrimaryKeyID = &sourceKey.ID
		})
		testutils.CreateTestEntities(ctx, t, r, sourceKey, keyConfig, targetKey)
		ctx := testutils.InjectBusinessUserDataIntoContext(ctx, uuid.NewString(), []string{keyConfig.AdminGroup.IAMIdentifier})

		_, err := m.UpdateKeyConfigurationByID(
			ctx,
			keyConfig.ID,
			cmkapi.KeyConfigurationPatch{
				PrimaryKeyID: new(targetKey.ID),
			},
		)
		assert.ErrorIs(t, err, manager.ErrKeyIsNotEnabled)
	})

	t.Run("Should use old pkey on switch event when system updating", func(t *testing.T) {
		keyConfigID := uuid.New()
		oldPrimaryKey := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfigID
		})
		key := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfigID
		})
		keyConfig := testutils.NewKeyConfig(func(kc *model.KeyConfiguration) {
			kc.PrimaryKeyID = &oldPrimaryKey.ID
		})

		sys := testutils.NewSystem(func(s *model.System) {
			s.KeyConfigurationID = new(keyConfig.ID)
		})

		testutils.CreateTestEntities(ctx, t, r, oldPrimaryKey, key, keyConfig, sys)
		ctx := testutils.InjectBusinessUserDataIntoContext(ctx, uuid.NewString(), []string{keyConfig.AdminGroup.IAMIdentifier})

		_, err := m.UpdateKeyConfigurationByID(ctx, keyConfig.ID, cmkapi.KeyConfigurationPatch{
			PrimaryKeyID: new(key.ID),
		})

		assert.NoError(t, err)

		orbitalCtx := cmkcontext.CreateTenantContext(ctx, "orbital")
		jobFromDB := &testutils.OrbitalJob{}
		_, err = r.First(
			orbitalCtx,
			jobFromDB,
			*repo.NewQuery().Where(
				repo.NewCompositeKeyGroup(
					repo.NewCompositeKey().Where("external_id", sys.ID.String()),
				),
			),
		)
		assert.NoError(t, err)

		data := &eventprocessor.SystemActionJobData{}
		err = json.Unmarshal(jobFromDB.Data, data)
		assert.NoError(t, err)
		assert.Equal(t, oldPrimaryKey.ID.String(), data.KeyIDFrom)
	})
}

func TestDeleteKeyConfiguration(t *testing.T) {
	t.Parallel()

	m, db, tenant := SetupKeyConfigManager(t)
	assert.NotNil(t, m)
	r := sql.NewRepository(db)

	expected := testutils.NewKeyConfig(func(kc *model.KeyConfiguration) {
	})

	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	ctx = testutils.InjectBusinessUserDataIntoContext(ctx, uuid.NewString(), []string{expected.AdminGroup.IAMIdentifier})
	ctx = cmkcontext.InjectRequestID(ctx, uuid.NewString())

	testutils.CreateTestEntities(ctx, t, r, expected, adminGroup, keyConfigWithAdminGroup,
		&model.ResourceLabel{
			ID:           uuid.New(),
			ResourceType: model.ResourceTypeKeyConfig,
			ResourceID:   expected.ID,
			Key:          model.SystemTagKey,
			Value:        "tag1",
		},
	)

	t.Run("Should delete key configuration and it's tags", func(t *testing.T) {
		err := m.DeleteKeyConfigurationByID(ctx, expected.ID)
		assert.NoError(t, err)

		count, err := r.Count(
			ctx,
			&model.KeyConfiguration{},
			*repo.NewQuery().Where(
				repo.NewCompositeKeyGroup(
					repo.NewCompositeKey().Where(
						repo.IDField, expected.ID,
					),
				),
			),
		)
		assert.Equal(t, 0, count)
		assert.NoError(t, err)

		count, err = r.Count(ctx, &model.ResourceLabel{}, *repo.NewQuery().Where(
			repo.NewCompositeKeyGroup(
				repo.NewCompositeKey().Where(repo.ResourceIDField, expected.ID),
			),
		))
		assert.Equal(t, 0, count)
		assert.NoError(t, err)
	})

	t.Run("Should error on delete key configuration on connected systems", func(t *testing.T) {
		keyConfig := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {})
		sys := testutils.NewSystem(func(s *model.System) {
			s.KeyConfigurationID = new(keyConfig.ID)
		})
		ctx := testutils.InjectBusinessUserDataIntoContext(ctx, uuid.NewString(), []string{keyConfig.AdminGroup.IAMIdentifier})

		testutils.CreateTestEntities(ctx, t, r, keyConfig, sys)
		err := m.DeleteKeyConfigurationByID(ctx, keyConfig.ID)
		assert.ErrorIs(t, err, manager.ErrConnectedSystemToKeyConfig)
	})

	t.Run("Should error on delete key configuration on connected keys", func(t *testing.T) {
		keyConfig := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {})
		key := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
		})
		ctx := testutils.InjectBusinessUserDataIntoContext(ctx, uuid.NewString(), []string{keyConfig.AdminGroup.IAMIdentifier})

		testutils.CreateTestEntities(ctx, t, r, keyConfig, key)
		err := m.DeleteKeyConfigurationByID(ctx, keyConfig.ID)
		assert.ErrorIs(t, err, manager.ErrConnectedKeysToKeyConfig)
	})

	t.Run("Should allow access when user belongs to admin group", func(t *testing.T) {
		// Create context with proper client data including user's IAM groups
		ctxWithGroups := testutils.InjectBusinessUserDataIntoContext(
			ctx,
			"example-user",
			[]string{testAdminGroupIAM, "some_other_group"},
		)

		err := m.DeleteKeyConfigurationByID(ctxWithGroups, keyConfigWithAdminGroup.ID)
		assert.NoError(t, err)
	})

	t.Run("Should deny delete when user does not belong to admin group", func(t *testing.T) {
		// Create a key config for this test
		keyConfigForDelete := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {})
		testutils.CreateTestEntities(ctx, t, r, keyConfigForDelete)

		// Create context with proper client data with user's IAM groups NOT including the admin group
		ctxWithGroups := testutils.InjectBusinessUserDataIntoContext(
			ctx,
			"example-user",
			[]string{"KMS_different_group", "some_other_group"},
		)

		err := m.DeleteKeyConfigurationByID(ctxWithGroups, keyConfigForDelete.ID)
		assert.ErrorIs(t, err, manager.ErrKeyConfigurationNotAllowed)
	})

	t.Run("Should deny delete when empty groups in context", func(t *testing.T) {
		// Create a key config for this test
		keyConfigForDelete := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {})
		testutils.CreateTestEntities(ctx, t, r, keyConfigForDelete)

		// Test with empty groups slice - should work as before
		ctxWithEmptyGroups := testutils.InjectBusinessUserDataIntoContext(
			ctx,
			"example-user",
			[]string{},
		)

		err := m.DeleteKeyConfigurationByID(ctxWithEmptyGroups, keyConfigForDelete.ID)
		assert.ErrorIs(t, err, manager.ErrKeyConfigurationNotAllowed)
	})
}

func TestExtendedMetadata(t *testing.T) {
	t.Parallel()

	setup := func(t *testing.T) (*manager.KeyConfigManager, *multitenancy.DB, context.Context, *model.Group) {
		t.Helper()
		m, db, tenant := SetupKeyConfigManager(t)
		ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
		ctx = cmkcontext.InjectRequestID(ctx, uuid.NewString())
		group := testutils.NewGroup(func(g *model.Group) { g.Role = constants.KeyAdminRole })
		ctx = testutils.InjectBusinessUserDataIntoContext(ctx, uuid.NewString(), []string{group.IAMIdentifier})
		testutils.CreateTestEntities(ctx, t, sql.NewRepository(db), group)
		return m, db, ctx, group
	}

	t.Run("all fields populated", func(t *testing.T) {
		m, db, ctx, group := setup(t)
		r := sql.NewRepository(db)

		primaryKey := testutils.NewKey(func(k *model.Key) { k.State = cmkapi.KeyStateENABLED })
		keyConfig := testutils.NewKeyConfig(func(kc *model.KeyConfiguration) {
			kc.AdminGroupID = group.ID
			kc.AdminGroup = *group
			kc.PrimaryKeyID = &primaryKey.ID
		})
		primaryKey.KeyConfigurationID = keyConfig.ID

		connected := testutils.NewSystem(func(s *model.System) { s.KeyConfigurationID = &keyConfig.ID; s.Status = "CONNECTED" })
		failed1 := testutils.NewSystem(func(s *model.System) { s.KeyConfigurationID = &keyConfig.ID; s.Status = "FAILED" })
		failed2 := testutils.NewSystem(func(s *model.System) { s.KeyConfigurationID = &keyConfig.ID; s.Status = "FAILED" })
		processing := testutils.NewSystem(func(s *model.System) { s.KeyConfigurationID = &keyConfig.ID; s.Status = "PROCESSING" })
		connecting := testutils.NewSystem(func(s *model.System) { s.TargetKeyConfigurationID = &keyConfig.ID })

		wfActive1 := testutils.NewWorkflow(func(w *model.Workflow) { w.State = model.WorkflowStateWaitApproval })
		wfActive2 := testutils.NewWorkflow(func(w *model.Workflow) { w.State = model.WorkflowStateInitial })
		wfDone := testutils.NewWorkflow(func(w *model.Workflow) { w.State = model.WorkflowStateSuccessful }) // terminal, must not count

		testutils.CreateTestEntities(ctx, t, r, primaryKey, keyConfig,
			connected, failed1, failed2, processing, connecting,
			wfActive1, wfActive2, wfDone)

		for _, wf := range []*model.Workflow{wfActive1, wfActive2, wfDone} {
			testutils.CreateTestEntities(ctx, t, r, testutils.NewWorkflowKeyConfiguration(func(wkc *model.WorkflowKeyConfiguration) {
				wkc.WorkflowID = wf.ID
				wkc.KeyConfigurationID = keyConfig.ID
			}))
		}

		kc, err := m.GetKeyConfigurationByID(ctx, keyConfig.ID, true)
		assert.NoError(t, err)
		assert.NotNil(t, kc.PrimaryKeyData)
		assert.Equal(t, cmkapi.KeyStateENABLED, kc.PrimaryKeyData.State)
		assert.Equal(t, 1, kc.SystemsConnected)
		assert.Equal(t, 2, kc.SystemsFailed)
		assert.Equal(t, 1, kc.SystemsProcessing)
		assert.Equal(t, 1, kc.SystemsConnecting)
		assert.Equal(t, 2, kc.PendingApprovals)
	})

	t.Run("no extended data without flag", func(t *testing.T) {
		m, db, ctx, group := setup(t)
		r := sql.NewRepository(db)

		primaryKey := testutils.NewKey(func(k *model.Key) { k.State = cmkapi.KeyStateENABLED })
		keyConfig := testutils.NewKeyConfig(func(kc *model.KeyConfiguration) {
			kc.AdminGroupID = group.ID
			kc.AdminGroup = *group
			kc.PrimaryKeyID = &primaryKey.ID
		})
		primaryKey.KeyConfigurationID = keyConfig.ID
		testutils.CreateTestEntities(ctx, t, r, primaryKey, keyConfig)

		kc, err := m.GetKeyConfigurationByID(ctx, keyConfig.ID, false)
		assert.NoError(t, err)
		assert.Nil(t, kc.PrimaryKeyData)
		assert.Equal(t, 0, kc.SystemsConnected)
		assert.Equal(t, 0, kc.PendingApprovals)
	})

	t.Run("zeros when nothing linked", func(t *testing.T) {
		m, db, ctx, group := setup(t)
		r := sql.NewRepository(db)

		keyConfig := testutils.NewKeyConfig(func(kc *model.KeyConfiguration) {
			kc.AdminGroupID = group.ID
			kc.AdminGroup = *group
		})
		testutils.CreateTestEntities(ctx, t, r, keyConfig)

		kc, err := m.GetKeyConfigurationByID(ctx, keyConfig.ID, true)
		assert.NoError(t, err)
		assert.Nil(t, kc.PrimaryKeyData)
		assert.Equal(t, 0, kc.SystemsConnected)
		assert.Equal(t, 0, kc.SystemsConnecting)
		assert.Equal(t, 0, kc.PendingApprovals)
	})

	t.Run("list endpoint propagates extended fields", func(t *testing.T) {
		m, db, ctx, group := setup(t)
		r := sql.NewRepository(db)

		keyConfig := testutils.NewKeyConfig(func(kc *model.KeyConfiguration) {
			kc.AdminGroupID = group.ID
			kc.AdminGroup = *group
		})
		sys := testutils.NewSystem(func(s *model.System) { s.KeyConfigurationID = &keyConfig.ID; s.Status = "CONNECTED" })
		testutils.CreateTestEntities(ctx, t, r, keyConfig, sys)

		results, _, err := m.GetKeyConfigurations(ctx, manager.KeyConfigFilter{
			ExtendedMetadata: true,
			Pagination:       repo.Pagination{Count: true},
		})
		assert.NoError(t, err)

		var found *model.KeyConfiguration
		for _, res := range results {
			if res.ID == keyConfig.ID {
				found = res
				break
			}
		}
		assert.NotNil(t, found)
		assert.Equal(t, 1, found.SystemsConnected)
	})
}

func TestTenantConfigManager_GetCertificates(t *testing.T) {
	t.Parallel()

	privateKey, err := crypto.GeneratePrivateKey(manager.DefaultKeyBitSize)
	assert.NoError(t, err)

	m, db, tenant := SetupKeyConfigManager(t)

	t.Run("Should get certificates", func(t *testing.T) {
		cfg := config.Config{}
		svcRegistry, err := cmkpluginregistry.New(t.Context(), &cfg)
		assert.NoError(t, err)
		certManager := manager.NewCertificateManager(
			t.Context(),
			sql.NewRepository(db),
			svcRegistry,
			&cfg,
		)

		ctx := testutils.CreateCtxWithTenant(tenant)

		tenantSubjectPKIX := pkix.Name{
			Country:            []string{"DE"},
			Organization:       []string{"KCM"},
			OrganizationalUnit: []string{"OpenKCM", "account", "landscape"},
			Locality:           []string{"LOCAL/CMK"},
			CommonName:         "MyCert",
		}

		certManager.SetCertIssuerService(CertificateIssuerMock{NewCertificateChain: func() string {
			return testutils.CreateCertificateChain(t, tenantSubjectPKIX, privateKey)
		}})

		_, privateKey, err = certManager.RequestNewCertificate(ctx, privateKey,
			model.RequestCertArgs{
				CertPurpose: model.CertificatePurposeHYOKManagement,
				Supersedes:  nil,
				CommonName:  "MyCert",
				Locality:    []string{"LOCAL/CMK"},
			})
		assert.NoError(t, err)

		certs, err := m.GetClientCertificates(ctx)

		assert.NoError(t, err)
		assert.Len(t, certs[model.CertificatePurposeHYOKManagement], 1)
		assert.Len(t, certs[model.CertificatePurposeCrypto], 1)
		assert.Equal(t, model.ToCertificateSubjectFromPKIX(tenantSubjectPKIX),
			certs[model.CertificatePurposeHYOKManagement][0].Subject)
		assert.Equal(t, TestCertURL,
			certs[model.CertificatePurposeHYOKManagement][0].RootCA)

		assert.Contains(t,
			certs[model.CertificatePurposeCrypto][0].Subject.CommonName, cryptoSubject.CommonNamePrefix)
		assert.Equal(t, TestCertURL,
			certs[model.CertificatePurposeCrypto][0].RootCA)
	})
}

// SetupKeyConfigManagerWithLimit creates a KeyConfigManager wired with a TenantConfigManager
// that uses the given systemLimit as the cluster default.
func SetupKeyConfigManagerWithLimit(t *testing.T, systemLimit int) (*manager.KeyConfigManager, *multitenancy.DB, string) {
	t.Helper()

	db, tenants, dbCfg := testutils.NewTestDB(t, testutils.TestDBConfig{
		WithOrbital: true,
	})
	r := sql.NewRepository(db)

	cfg := &config.Config{
		Certificates: config.Certificates{
			RootCertURL:  TestCertURL,
			ValidityDays: config.MinCertificateValidityDays,
		},
		Database: dbCfg,
		Tenant:   config.Tenant{SystemLimit: systemLimit},
	}

	cmkAuditor := &auditor.Auditor{}
	svcRegistry, err := cmkpluginregistry.New(t.Context(), cfg)
	assert.NoError(t, err)

	certManager := manager.NewCertificateManager(t.Context(), r, svcRegistry, cfg)
	authzRepoLoader := authz_loader.NewRepoAuthzLoader(t.Context(), r, &config.Config{})
	authzRepo := authz_repo.NewAuthzRepo(r, authzRepoLoader)
	userManager := manager.NewUserManager(authzRepo, cmkAuditor)
	rlm := manager.NewResourceLabelManager(authzRepo)
	tagManager := manager.NewTagManager(rlm)
	tenantCfgManager := manager.NewTenantConfigManager(r, svcRegistry, cfg, nil, nil, nil)

	eventFactory, err := eventprocessor.NewEventFactory(t.Context(), cfg, r)
	assert.NoError(t, err)

	m := manager.NewKeyConfigManager(r, certManager, userManager, tagManager, cmkAuditor, eventFactory, cfg, tenantCfgManager)

	return m, db, tenants[0]
}

func TestCanConnectSystemsLimit(t *testing.T) {
	t.Parallel()

	makeKeyConfigWithEnabledKey := func(t *testing.T, ctx context.Context, r *sql.ResourceRepository) *model.KeyConfiguration {
		t.Helper()
		group := testutils.NewGroup(func(_ *model.Group) {})
		keyConfig := testutils.NewKeyConfig(func(kc *model.KeyConfiguration) {
			kc.AdminGroupID = group.ID
		})
		key := testutils.NewKey(func(k *model.Key) {
			k.State = cmkapi.KeyStateENABLED
			k.KeyConfigurationID = keyConfig.ID
		})
		// Create keyConfig first (no PrimaryKeyID yet), then key, then set PrimaryKeyID.
		testutils.CreateTestEntities(ctx, t, r, group, keyConfig, key)
		keyConfig.PrimaryKeyID = &key.ID
		_, err := r.Patch(ctx, keyConfig, *repo.NewQuery())
		assert.NoError(t, err)
		return keyConfig
	}

	t.Run("allows connection when count is below limit", func(t *testing.T) {
		m, db, tenant := SetupKeyConfigManagerWithLimit(t, 2)
		ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
		r := sql.NewRepository(db)

		keyConfig := makeKeyConfigWithEnabledKey(t, ctx, r)

		err := m.EnforceSystemLimit(ctx, keyConfig.ID)
		assert.NoError(t, err)
	})

	t.Run("blocks connection when count equals limit", func(t *testing.T) {
		m, db, tenant := SetupKeyConfigManagerWithLimit(t, 1)
		ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
		r := sql.NewRepository(db)

		keyConfig := makeKeyConfigWithEnabledKey(t, ctx, r)

		// Add one system to reach the limit
		existingSystem := &model.System{
			ID:                 uuid.New(),
			Identifier:         uuid.NewString(),
			Type:               "SYSTEM",
			KeyConfigurationID: &keyConfig.ID,
		}
		testutils.CreateTestEntities(ctx, t, r, existingSystem)

		err := m.EnforceSystemLimit(ctx, keyConfig.ID)
		assert.ErrorIs(t, err, manager.ErrSystemLimitExceeded)
	})

	t.Run("does not block when limit is zero", func(t *testing.T) {
		m, db, tenant := SetupKeyConfigManagerWithLimit(t, 0)
		ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
		r := sql.NewRepository(db)

		keyConfig := makeKeyConfigWithEnabledKey(t, ctx, r)

		// Add many systems — should still be fine with limit=0
		for range 5 {
			sys := &model.System{
				ID:                 uuid.New(),
				Identifier:         uuid.NewString(),
				Type:               "SYSTEM",
				KeyConfigurationID: &keyConfig.ID,
			}
			testutils.CreateTestEntities(ctx, t, r, sys)
		}

		err := m.EnforceSystemLimit(ctx, keyConfig.ID)
		assert.NoError(t, err)
	})

	t.Run("blocks when in-flight system targets the key config", func(t *testing.T) {
		m, db, tenant := SetupKeyConfigManagerWithLimit(t, 1)
		ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
		r := sql.NewRepository(db)

		keyConfig := makeKeyConfigWithEnabledKey(t, ctx, r)

		// System with target_key_configuration_id set (event in flight, not yet linked)
		inFlight := &model.System{
			ID:                       uuid.New(),
			Identifier:               uuid.NewString(),
			Type:                     "SYSTEM",
			TargetKeyConfigurationID: &keyConfig.ID,
		}
		testutils.CreateTestEntities(ctx, t, r, inFlight)

		err := m.EnforceSystemLimit(ctx, keyConfig.ID)
		assert.ErrorIs(t, err, manager.ErrSystemLimitExceeded)
	})
}

// SetupKeyConfigManagerWithKeyLimit creates a KeyConfigManager wired with a TenantConfigManager
// that uses the given keyLimit as the cluster default.
func SetupKeyConfigManagerWithKeyLimit(t *testing.T, keyLimit int) (*manager.KeyConfigManager, *multitenancy.DB, string) {
	t.Helper()

	db, tenants, dbCfg := testutils.NewTestDB(t, testutils.TestDBConfig{
		WithOrbital: true,
	})
	r := sql.NewRepository(db)

	cfg := &config.Config{
		Certificates: config.Certificates{
			RootCertURL:  TestCertURL,
			ValidityDays: config.MinCertificateValidityDays,
		},
		Database: dbCfg,
		Tenant:   config.Tenant{KeyLimit: keyLimit},
	}

	cmkAuditor := &auditor.Auditor{}
	svcRegistry, err := cmkpluginregistry.New(t.Context(), cfg)
	require.NoError(t, err)

	certManager := manager.NewCertificateManager(t.Context(), r, svcRegistry, cfg)
	authzRepoLoader := authz_loader.NewRepoAuthzLoader(t.Context(), r, &config.Config{})
	authzRepo := authz_repo.NewAuthzRepo(r, authzRepoLoader)
	userManager := manager.NewUserManager(authzRepo, cmkAuditor)
	rlm := manager.NewResourceLabelManager(authzRepo)
	tagManager := manager.NewTagManager(rlm)
	tenantCfgManager := manager.NewTenantConfigManager(r, svcRegistry, cfg, nil, nil, nil)

	eventFactory, err := eventprocessor.NewEventFactory(t.Context(), cfg, r)
	require.NoError(t, err)

	m := manager.NewKeyConfigManager(r, certManager, userManager, tagManager, cmkAuditor, eventFactory, cfg, tenantCfgManager)

	return m, db, tenants[0]
}

// SetupKeyConfigManagerWithKeyConfigLimit creates a KeyConfigManager wired with a TenantConfigManager
// that uses the given keyConfigLimit as the cluster default.
func SetupKeyConfigManagerWithKeyConfigLimit(t *testing.T, keyConfigLimit int) (*manager.KeyConfigManager, *multitenancy.DB, string) {
	t.Helper()

	db, tenants, dbCfg := testutils.NewTestDB(t, testutils.TestDBConfig{
		WithOrbital: true,
	})
	r := sql.NewRepository(db)

	cfg := &config.Config{
		Certificates: config.Certificates{
			RootCertURL:  TestCertURL,
			ValidityDays: config.MinCertificateValidityDays,
		},
		Database: dbCfg,
		Tenant:   config.Tenant{KeyConfigLimit: keyConfigLimit},
	}

	cmkAuditor := &auditor.Auditor{}
	svcRegistry, err := cmkpluginregistry.New(t.Context(), cfg)
	require.NoError(t, err)

	certManager := manager.NewCertificateManager(t.Context(), r, svcRegistry, cfg)
	authzRepoLoader := authz_loader.NewRepoAuthzLoader(t.Context(), r, &config.Config{})
	authzRepo := authz_repo.NewAuthzRepo(r, authzRepoLoader)
	userManager := manager.NewUserManager(authzRepo, cmkAuditor)
	rlm := manager.NewResourceLabelManager(authzRepo)
	tagManager := manager.NewTagManager(rlm)
	tenantCfgManager := manager.NewTenantConfigManager(r, svcRegistry, cfg, nil, nil, nil)

	eventFactory, err := eventprocessor.NewEventFactory(t.Context(), cfg, r)
	require.NoError(t, err)

	m := manager.NewKeyConfigManager(r, certManager, userManager, tagManager, cmkAuditor, eventFactory, cfg, tenantCfgManager)

	return m, db, tenants[0]
}

func TestEnforceKeyLimit(t *testing.T) {
	t.Parallel()

	makeKeyConfig := func(t *testing.T, ctx context.Context, r *sql.ResourceRepository) *model.KeyConfiguration {
		t.Helper()
		group := testutils.NewGroup(func(_ *model.Group) {})
		keyConfig := testutils.NewKeyConfig(func(kc *model.KeyConfiguration) {
			kc.AdminGroupID = group.ID
		})
		testutils.CreateTestEntities(ctx, t, r, group, keyConfig)
		return keyConfig
	}

	t.Run("allows creation when count is below limit", func(t *testing.T) {
		m, db, tenant := SetupKeyConfigManagerWithKeyLimit(t, 2)
		ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
		r := sql.NewRepository(db)

		keyConfig := makeKeyConfig(t, ctx, r)

		err := m.EnforceKeyLimit(ctx, keyConfig.ID)
		assert.NoError(t, err)
	})

	t.Run("blocks creation when count equals limit", func(t *testing.T) {
		m, db, tenant := SetupKeyConfigManagerWithKeyLimit(t, 1)
		ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
		r := sql.NewRepository(db)

		keyConfig := makeKeyConfig(t, ctx, r)

		existingKey := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
			k.State = cmkapi.KeyStateENABLED
		})
		testutils.CreateTestEntities(ctx, t, r, existingKey)

		err := m.EnforceKeyLimit(ctx, keyConfig.ID)
		assert.ErrorIs(t, err, manager.ErrKeyLimitExceeded)
	})

	t.Run("does not block when limit is zero", func(t *testing.T) {
		m, db, tenant := SetupKeyConfigManagerWithKeyLimit(t, 0)
		ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
		r := sql.NewRepository(db)

		keyConfig := makeKeyConfig(t, ctx, r)

		for range 5 {
			k := testutils.NewKey(func(k *model.Key) {
				k.KeyConfigurationID = keyConfig.ID
				k.State = cmkapi.KeyStateENABLED
			})
			testutils.CreateTestEntities(ctx, t, r, k)
		}

		err := m.EnforceKeyLimit(ctx, keyConfig.ID)
		assert.NoError(t, err)
	})

	t.Run("counts pending and active keys toward limit", func(t *testing.T) {
		m, db, tenant := SetupKeyConfigManagerWithKeyLimit(t, 1)
		ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
		r := sql.NewRepository(db)

		keyConfig := makeKeyConfig(t, ctx, r)

		pendingKey := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
			k.State = cmkapi.KeyStatePENDINGCREATION
		})
		testutils.CreateTestEntities(ctx, t, r, pendingKey)

		err := m.EnforceKeyLimit(ctx, keyConfig.ID)
		assert.ErrorIs(t, err, manager.ErrKeyLimitExceeded)
	})

	t.Run("does not count deleted keys toward limit", func(t *testing.T) {
		m, db, tenant := SetupKeyConfigManagerWithKeyLimit(t, 1)
		ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
		r := sql.NewRepository(db)

		keyConfig := makeKeyConfig(t, ctx, r)

		deletedKey := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
			k.State = cmkapi.KeyStateDELETED
		})
		testutils.CreateTestEntities(ctx, t, r, deletedKey)

		err := m.EnforceKeyLimit(ctx, keyConfig.ID)
		assert.NoError(t, err)
	})

	t.Run("does not count detached keys toward limit", func(t *testing.T) {
		m, db, tenant := SetupKeyConfigManagerWithKeyLimit(t, 1)
		ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
		r := sql.NewRepository(db)

		keyConfig := makeKeyConfig(t, ctx, r)

		detachedKey := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
			k.State = cmkapi.KeyStateDETACHED
		})
		testutils.CreateTestEntities(ctx, t, r, detachedKey)

		err := m.EnforceKeyLimit(ctx, keyConfig.ID)
		assert.NoError(t, err)
	})
}

func TestEnforceKeyConfigLimit(t *testing.T) {
	t.Parallel()

	seedKeyConfigs := func(t *testing.T, ctx context.Context, r *sql.ResourceRepository, n int) {
		t.Helper()
		for range n {
			group := testutils.NewGroup(func(_ *model.Group) {})
			keyConfig := testutils.NewKeyConfig(func(kc *model.KeyConfiguration) {
				kc.AdminGroupID = group.ID
			})
			testutils.CreateTestEntities(ctx, t, r, group, keyConfig)
		}
	}

	t.Run("allows creation when count is below limit", func(t *testing.T) {
		m, db, tenant := SetupKeyConfigManagerWithKeyConfigLimit(t, 2)
		ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
		r := sql.NewRepository(db)

		seedKeyConfigs(t, ctx, r, 1)

		err := m.EnforceKeyConfigLimit(ctx)
		assert.NoError(t, err)
	})

	t.Run("blocks creation when count equals limit", func(t *testing.T) {
		m, db, tenant := SetupKeyConfigManagerWithKeyConfigLimit(t, 1)
		ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
		r := sql.NewRepository(db)

		seedKeyConfigs(t, ctx, r, 1)

		err := m.EnforceKeyConfigLimit(ctx)
		assert.ErrorIs(t, err, manager.ErrKeyConfigLimitExceeded)
	})

	t.Run("does not block when limit is zero", func(t *testing.T) {
		m, db, tenant := SetupKeyConfigManagerWithKeyConfigLimit(t, 0)
		ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
		r := sql.NewRepository(db)

		seedKeyConfigs(t, ctx, r, 5)

		err := m.EnforceKeyConfigLimit(ctx)
		assert.NoError(t, err)
	})

	t.Run("blocks creation when count exceeds limit", func(t *testing.T) {
		m, db, tenant := SetupKeyConfigManagerWithKeyConfigLimit(t, 2)
		ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
		r := sql.NewRepository(db)

		seedKeyConfigs(t, ctx, r, 3)

		err := m.EnforceKeyConfigLimit(ctx)
		assert.ErrorIs(t, err, manager.ErrKeyConfigLimitExceeded)
	})
}

// fakeTenantConfigs returns fixed effective limits so enforcer error paths can be
// exercised without a real TenantConfigManager.
type fakeTenantConfigs struct {
	limits model.TenantLimits
}

func (f fakeTenantConfigs) GetTenantLimits(_ context.Context) (model.TenantLimits, error) {
	return f.limits, nil
}

// lockErrorRepo fails the FOR UPDATE lock read (First) while leaving Count at zero,
// so each enforcer reaches and surfaces its lock error.
type lockErrorRepo struct {
	*repoMock.InMemoryRepository
}

var errSimulatedLock = errors.New("simulated lock failure")

func (r *lockErrorRepo) First(_ context.Context, _ repo.Resource, _ repo.Query) (bool, error) {
	return false, errSimulatedLock
}

func TestEnforceLimitLockErrors(t *testing.T) {
	t.Parallel()

	newManager := func() *manager.KeyConfigManager {
		r := &lockErrorRepo{InMemoryRepository: repoMock.NewInMemoryRepository()}
		tenantCfg := fakeTenantConfigs{limits: model.TenantLimits{Systems: new(1), Keys: new(1), KeyConfigs: new(1)}}
		return manager.NewKeyConfigManager(r, nil, nil, nil, nil, nil, nil, tenantCfg)
	}

	ctx := cmkcontext.CreateTenantContext(t.Context(), uuid.NewString())

	t.Run("system limit surfaces lock error", func(t *testing.T) {
		err := newManager().EnforceSystemLimit(ctx, uuid.New())
		require.ErrorIs(t, err, errSimulatedLock)
	})

	t.Run("key limit surfaces lock error", func(t *testing.T) {
		err := newManager().EnforceKeyLimit(ctx, uuid.New())
		require.ErrorIs(t, err, errSimulatedLock)
	})

	t.Run("key config limit surfaces lock error", func(t *testing.T) {
		err := newManager().EnforceKeyConfigLimit(ctx)
		require.ErrorIs(t, err, errSimulatedLock)
	})
}
