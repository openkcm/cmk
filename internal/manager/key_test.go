package manager_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/openkcm/common-sdk/pkg/commoncfg"
	"github.com/openkcm/plugin-sdk/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/plog"
	"google.golang.org/grpc/codes"
	"gopkg.in/yaml.v3"

	grpcstatus "google.golang.org/grpc/status"

	cmkapi "github.com/openkcm/cmk/internal/api/cmk/generated"
	"github.com/openkcm/cmk/internal/async"
	"github.com/openkcm/cmk/internal/auditor"
	"github.com/openkcm/cmk/internal/config"
	"github.com/openkcm/cmk/internal/constants"
	eventprocessor "github.com/openkcm/cmk/internal/event-processor"
	"github.com/openkcm/cmk/internal/manager"
	"github.com/openkcm/cmk/internal/model"
	"github.com/openkcm/cmk/internal/pluginregistry/service/api/common"
	"github.com/openkcm/cmk/internal/pluginregistry/service/api/keymanagement"
	"github.com/openkcm/cmk/internal/repo"
	"github.com/openkcm/cmk/internal/repo/sql"
	"github.com/openkcm/cmk/internal/testutils"
	"github.com/openkcm/cmk/internal/testutils/testplugins"
	"github.com/openkcm/cmk/utils/odata"
)

const (
	testRegionUSEast1 = "us-east-1"
)

func keysParams(skip, top int, count bool, orderby *string) repo.Params {
	return odata.New(
		odata.WithPagination(&skip, &top, &count),
		odata.WithOrder(orderby, odata.OrderToRepoMap{
			"name":      {DBName: repo.NameField},
			"type":      {DBName: repo.KeyTypeField},
			"state":     {DBName: repo.StateField},
			"createdAt": {DBName: repo.CreatedField},
		}),
	)
}

func SetupKeyTest(t *testing.T, opts ...testplugins.RegistryOption) (
	*manager.KeyManager,
	repo.Repo,
	context.Context,
	*model.KeyConfiguration,
	*model.Keystore,
) {
	t.Helper()

	db, tenants, dbConf := testutils.NewTestDB(t, testutils.TestDBConfig{
		CreateDatabase: true,
		WithOrbital:    true,
	})
	tenant := tenants[0]
	ctx := testutils.CreateCtxWithTenant(tenant)
	r := sql.NewRepository(db)

	svcRegistry := testutils.NewTestPlugins(opts...)
	cryptoCerts := []config.CryptoCert{
		{
			Name: "crypto-1",
			Subject: config.CryptoCertSubject{
				Locality:           []string{"Berlin"},
				OrganizationalUnit: []string{"OU1", "OU2"},
				Organization:       []string{"TestOrg"},
				Country:            []string{"DE"},
				CommonNamePrefix:   "test_",
			},
			RootCA: "https://example.com/root.crt",
		},
	}
	cryptoCertsBytes, err := yaml.Marshal(cryptoCerts)
	require.NoError(t, err)

	cfg := &config.Config{
		Database: dbConf,
		Certificates: config.Certificates{
			ValidityDays: config.MinCertificateValidityDays,
		},
		CryptoLayer: config.CryptoLayer{
			CertX509Trusts: commoncfg.SourceRef{
				Source: commoncfg.EmbeddedSourceValue,
				Value:  string(cryptoCertsBytes),
			},
		},
	}
	// Feature flags must be enabled for the injected flag values to be evaluated;
	// otherwise the manager falls back to legacy behaviour (HYOK ungated, BYOK via feature gate).
	cfg.FeatureFlags.Enabled = true

	cmkAuditor := &auditor.Auditor{}

	eventFactory, err := eventprocessor.NewEventFactory(ctx, cfg, r)
	assert.NoError(t, err)

	certManager := manager.NewCertificateManager(ctx, r, svcRegistry, cfg)
	ffManager := newTestFlags(cfg, svcRegistry, map[string]bool{
		"enable_byok_" + strings.ToLower(testplugins.Name):          true,
		"enable_hyok_" + strings.ToLower(testplugins.Name):          true,
		"detect_hyok_rotation_" + strings.ToLower(testplugins.Name): true,
	})
	tenantConfigManager := manager.NewTenantConfigManager(r, svcRegistry, cfg, certManager,
		ffManager, nil)
	userManager := manager.NewUserManager(r, cmkAuditor)
	tagManager := manager.NewTagManager(r)
	keyConfigManager := manager.NewKeyConfigManager(r, certManager, userManager, tagManager, cmkAuditor, eventFactory, cfg, nil)

	km := manager.NewKeyManager(
		r,
		svcRegistry,
		tenantConfigManager,
		keyConfigManager,
		userManager,
		certManager,
		eventFactory,
		cmkAuditor,
		nil,
		nil,
		ffManager,
	)

	keyConfig := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {})
	tenantDefaultCert := testutils.NewCertificate(func(_ *model.Certificate) {})

	ks := testutils.NewKeystore(func(_ *model.Keystore) {})
	testutils.CreateTestEntities(
		ctx,
		t,
		r,
		keyConfig,
		tenantDefaultCert,
		testutils.NewCertificate(func(c *model.Certificate) {
			c.Purpose = model.CertificatePurposeRoleManagement
			c.CommonName = testutils.TestDefaultKeystoreCommonName
		}),
		testutils.NewCertificate(func(c *model.Certificate) {
			c.Purpose = model.CertificatePurposeKeyManagement
			c.CommonName = testutils.TestDefaultKeystoreCommonName + "-key-mgmt"
		}),
		ks,
	)

	ctx = testutils.InjectBusinessUserDataIntoContext(ctx, uuid.NewString(), []string{keyConfig.AdminGroup.IAMIdentifier})

	return km, r, ctx, keyConfig, ks
}

func setupKeyTestWithFlags(t *testing.T, flagOverrides map[string]bool, opts ...testplugins.RegistryOption) (
	*manager.KeyManager,
	repo.Repo,
	context.Context,
	*model.KeyConfiguration,
	*model.Keystore,
) {
	t.Helper()

	db, tenants, dbConf := testutils.NewTestDB(t, testutils.TestDBConfig{
		CreateDatabase: true,
		WithOrbital:    true,
	})
	tenant := tenants[0]
	ctx := testutils.CreateCtxWithTenant(tenant)
	r := sql.NewRepository(db)

	svcRegistry := testutils.NewTestPlugins(opts...)
	cryptoCerts := []config.CryptoCert{
		{
			Name: "crypto-1",
			Subject: config.CryptoCertSubject{
				Locality:           []string{"Berlin"},
				OrganizationalUnit: []string{"OU1", "OU2"},
				Organization:       []string{"TestOrg"},
				Country:            []string{"DE"},
				CommonNamePrefix:   "test_",
			},
			RootCA: "https://example.com/root.crt",
		},
	}
	cryptoCertsBytes, err := yaml.Marshal(cryptoCerts)
	require.NoError(t, err)

	cfg := &config.Config{
		Database: dbConf,
		Certificates: config.Certificates{
			ValidityDays: config.MinCertificateValidityDays,
		},
		CryptoLayer: config.CryptoLayer{
			CertX509Trusts: commoncfg.SourceRef{
				Source: commoncfg.EmbeddedSourceValue,
				Value:  string(cryptoCertsBytes),
			},
		},
	}
	cfg.FeatureFlags.Enabled = true

	cmkAuditor := &auditor.Auditor{}

	eventFactory, err := eventprocessor.NewEventFactory(ctx, cfg, r)
	assert.NoError(t, err)

	flags := map[string]bool{
		"enable_byok_" + strings.ToLower(testplugins.Name):          true,
		"enable_hyok_" + strings.ToLower(testplugins.Name):          true,
		"detect_hyok_rotation_" + strings.ToLower(testplugins.Name): true,
	}
	maps.Copy(flags, flagOverrides)

	certManager := manager.NewCertificateManager(ctx, r, svcRegistry, cfg)
	flagManager := newTestFlags(cfg, svcRegistry, flags)
	tenantConfigManager := manager.NewTenantConfigManager(r, svcRegistry, cfg, certManager, flagManager, nil)
	userManager := manager.NewUserManager(r, cmkAuditor)
	tagManager := manager.NewTagManager(r)
	keyConfigManager := manager.NewKeyConfigManager(r, certManager, userManager, tagManager,
		cmkAuditor, eventFactory, cfg, nil)

	km := manager.NewKeyManager(
		r, svcRegistry, tenantConfigManager, keyConfigManager, userManager, certManager,
		eventFactory, cmkAuditor, nil, nil, flagManager,
	)

	keyConfig := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {})
	tenantDefaultCert := testutils.NewCertificate(func(_ *model.Certificate) {})

	ks := testutils.NewKeystore(func(_ *model.Keystore) {})
	testutils.CreateTestEntities(
		ctx,
		t,
		r,
		keyConfig,
		tenantDefaultCert,
		testutils.NewCertificate(func(c *model.Certificate) {
			c.Purpose = model.CertificatePurposeRoleManagement
			c.CommonName = testutils.TestDefaultKeystoreCommonName
		}),
		testutils.NewCertificate(func(c *model.Certificate) {
			c.Purpose = model.CertificatePurposeKeyManagement
			c.CommonName = testutils.TestDefaultKeystoreCommonName + "-key-mgmt"
		}),
		ks,
	)

	ctx = testutils.InjectBusinessUserDataIntoContext(ctx, uuid.NewString(),
		[]string{keyConfig.AdminGroup.IAMIdentifier},
	)

	return km, r, ctx, keyConfig, ks
}

func createTestSystemManagedKey(t *testing.T, km *manager.KeyManager, r repo.Repo, ctx context.Context, keyConfigID uuid.UUID) *model.Key {
	t.Helper()
	// Seed a fully-provisioned DEFAULT_KEYSTORE config so GetOrInitProvider succeeds
	// when SyncPendingCreationKey runs for this key.
	seedDefaultKeystore(t, r, ctx)

	key := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfigID
	})

	createdKey, err := km.Create(ctx, key)
	require.NoError(t, err)

	return createdKey
}

// seedDefaultKeystore persists a fully-provisioned DEFAULT_KEYSTORE config as flat rows so that
// GetOrInitProvider succeeds when the async sync worker runs.
func seedDefaultKeystore(t *testing.T, r repo.Repo, ctx context.Context) {
	t.Helper()
	//nolint:contextcheck
	tcm := manager.NewTenantConfigManager(r, testutils.NewTestPlugins(), &config.Config{}, nil, nil, nil)
	err := tcm.SetKeystoreConfig(ctx, testutils.NewKeystoreConfig(func(_ *model.KeystoreConfig) {}))
	require.NoError(t, err)
}

func createTestHYOKKey(
	t *testing.T,
	km *manager.KeyManager,
	ctx context.Context,
	keyConfigID uuid.UUID,
	provider *testplugins.TestKeyManagement,
) *model.Key {
	t.Helper()
	hyokInfo, err := json.Marshal(testutils.ValidKeystoreAccountInfo)
	require.NoError(t, err)

	cryptoAccessData := model.KeyAccessData{
		"crypto-1": {
			CertificateSubject: new("CN=test_tenant0,OU=OU1/OU2,O=TestOrg,L=Berlin,C=DE"),
			AdditionalProperties: map[string]any{
				"someKey": "someValue",
			},
		},
	}
	cryptoBytes, err := json.Marshal(cryptoAccessData)
	require.NoError(t, err)

	keyProvider, err := provider.CreateKey(ctx, &keymanagement.CreateKeyRequest{
		KeyType: keymanagement.HYOK,
	})
	require.NoError(t, err)

	key := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfigID
		k.KeyType = cmkapi.KeyTypeHYOK
		k.NativeID = &keyProvider.KeyID
		k.ManagementAccessData = hyokInfo
		k.Provider = providerTest
		k.CryptoAccessData = cryptoBytes
	})

	createdKey, err := km.Create(ctx, key)
	require.NoError(t, err)

	return createdKey
}

func createTestBYOKKey(t *testing.T, r repo.Repo, ctx context.Context, keyConfigID uuid.UUID, state cmkapi.KeyState, provider *testplugins.TestKeyManagement) *model.Key {
	t.Helper()

	keyProvider, err := provider.CreateKey(ctx, &keymanagement.CreateKeyRequest{
		KeyType: keymanagement.BYOK,
	})

	require.NoError(t, err)
	provider.KeyStore[keyProvider.KeyID].Status = string(state)
	key := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfigID
		k.KeyType = cmkapi.KeyTypeBYOK
		k.State = state
		k.NativeID = &keyProvider.KeyID
	})

	testutils.CreateTestEntities(ctx, t, r, key)

	return key
}

func TestCreate(t *testing.T) {
	t.Parallel()

	keyProviderPlugin := testplugins.NewTestKeyManagement(true, true)
	km, r, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, keyProviderPlugin))

	keyProvider, err := keyProviderPlugin.CreateKey(t.Context(), &keymanagement.CreateKeyRequest{
		KeyType: keymanagement.HYOK,
	})
	require.NoError(t, err)

	// Seed a provisioned DEFAULT_KEYSTORE config so GetOrInitProvider succeeds
	// when the sync worker runs.
	seedDefaultKeystore(t, r, ctx)

	hyokInfo, err := json.Marshal(testutils.ValidKeystoreAccountInfo)
	require.NoError(t, err)

	tests := []struct {
		name         string
		key          func() *model.Key
		wantErr      bool
		errMsg       string
		wantState    cmkapi.KeyState
		wantNativeID bool // true = NativeID must be non-nil
	}{
		{
			name: "Valid managed key creation",
			key: func() *model.Key {
				return testutils.NewKey(func(k *model.Key) {
					k.KeyConfigurationID = keyConfig.ID
				})
			},
			wantErr:      false,
			wantNativeID: false,
			wantState:    cmkapi.KeyStatePENDINGCREATION,
		},
		{
			name: "Invalid provider",
			key: func() *model.Key {
				return testutils.NewKey(func(k *model.Key) {
					k.KeyConfigurationID = keyConfig.ID
					k.KeyType = cmkapi.KeyTypeHYOK
					k.NativeID = &keyProvider.KeyID
					k.ManagementAccessData = hyokInfo
					k.Provider = "INVALID"
				})
			},
			wantErr: true,
		},
		{
			name: "Valid HYOK key creation",
			key: func() *model.Key {
				return testutils.NewKey(func(k *model.Key) {
					k.KeyConfigurationID = keyConfig.ID
					k.KeyType = cmkapi.KeyTypeHYOK
					k.NativeID = &keyProvider.KeyID
					k.ManagementAccessData = hyokInfo
					k.Provider = providerTest
				})
			},
			wantErr:      false,
			wantNativeID: true,
		},
		{
			name: "HYOK key creation wrong access data",
			key: func() *model.Key {
				return testutils.NewKey(func(k *model.Key) {
					k.KeyConfigurationID = keyConfig.ID
					k.KeyType = cmkapi.KeyTypeHYOK
					k.NativeID = &keyProvider.KeyID
					k.ManagementAccessData = []byte("{\"invalid\": \"data\"}")
					k.Provider = providerTest
				})
			},
			wantErr:   false,
			wantState: cmkapi.KeyStatePENDINGREGISTRATION,
		},
		{
			name: "HYOK key creation key not found",
			key: func() *model.Key {
				return testutils.NewKey(func(k *model.Key) {
					k.KeyConfigurationID = keyConfig.ID
					k.KeyType = cmkapi.KeyTypeHYOK
					k.NativeID = new("invalid-key-id")
					k.ManagementAccessData = hyokInfo
					k.Provider = providerTest
				})
			},
			wantErr: true,
			errMsg:  "HYOK provider key not found",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			key := tt.key()
			result, err := km.Create(ctx, key)

			if tt.wantErr {
				assert.Error(t, err)
				assert.Nil(t, result)
				if tt.errMsg != "" {
					assert.Contains(t, err.Error(), tt.errMsg)
				}
			} else {
				assert.NoError(t, err)
				assert.NotNil(t, result)
				assert.Equal(t, key.ID, result.ID)
				if tt.wantNativeID {
					assert.NotNil(t, result.NativeID)
				}
				if tt.wantState != "" {
					assert.Equal(t, tt.wantState, result.State)
				}
			}
		})
	}

	t.Run("Should have unique name on a keyconfig", func(t *testing.T) {
		name := uuid.NewString()
		key1 := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
			k.Name = name
		})

		key2 := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
			k.Name = name
		})

		_, err := km.Create(ctx, key1)
		assert.NoError(t, err)

		_, err = km.Create(ctx, key2)
		assert.ErrorIs(t, err, repo.ErrUniqueConstraint)
	})

	t.Run("Should allow same name on different keyconfig", func(t *testing.T) {
		name := uuid.NewString()
		keyConfig1 := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {})
		key1 := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig1.ID
			k.Name = name
		})

		keyConfig2 := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {})
		key2 := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig2.ID
			k.Name = name
		})

		testutils.CreateTestEntities(ctx, t, r, keyConfig1, keyConfig2)
		localCtx := testutils.InjectBusinessUserDataIntoContext(
			ctx,
			uuid.NewString(),
			[]string{keyConfig1.AdminGroup.IAMIdentifier, keyConfig2.AdminGroup.IAMIdentifier, keyConfig.AdminGroup.IAMIdentifier},
		)

		_, err := km.Create(localCtx, key1)
		assert.NoError(t, err)

		_, err = km.Create(localCtx, key2)
		assert.NoError(t, err)
	})
}

func TestHYOKRegistrationCertificateSubject(t *testing.T) {
	t.Parallel()

	keyProviderPlugin := testplugins.NewTestKeyManagement(true, true)
	km, _, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, keyProviderPlugin))

	keyProvider, err := keyProviderPlugin.CreateKey(t.Context(), &keymanagement.CreateKeyRequest{
		KeyType: keymanagement.HYOK,
	})
	require.NoError(t, err)

	hyokInfo, err := json.Marshal(testutils.ValidKeystoreAccountInfo)
	require.NoError(t, err)

	t.Run("should add certificate subject to crypto access data when cert name matches", func(t *testing.T) {
		cryptoAccessData := model.KeyAccessData{
			"crypto-1": {
				AdditionalProperties: map[string]any{
					"someKey": "someValue",
				},
			},
		}
		cryptoBytes, err := json.Marshal(cryptoAccessData)
		require.NoError(t, err)

		key := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
			k.KeyType = cmkapi.KeyTypeHYOK
			k.NativeID = &keyProvider.KeyID
			k.ManagementAccessData = hyokInfo
			k.Provider = providerTest
			k.CryptoAccessData = cryptoBytes
		})

		createdKey, err := km.Create(ctx, key)
		require.NoError(t, err)

		resultData := createdKey.GetCryptoAccessData()
		require.NotNil(t, resultData)
		require.Contains(t, resultData, "crypto-1")
		assert.NotNil(t, resultData["crypto-1"].CertificateSubject)

		subject := *resultData["crypto-1"].CertificateSubject
		assert.Contains(t, subject, "OU=OU1/OU2")
		assert.Contains(t, subject, "O=TestOrg")
		assert.Contains(t, subject, "L=Berlin")
		assert.Contains(t, subject, "C=DE")
	})

	t.Run("should not add certificate subject when cert name does not match", func(t *testing.T) {
		cryptoAccessData := model.KeyAccessData{
			"non-existent-cert": {
				AdditionalProperties: map[string]any{
					"someKey": "someValue",
				},
			},
		}
		cryptoBytes, err := json.Marshal(cryptoAccessData)
		require.NoError(t, err)

		key := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
			k.KeyType = cmkapi.KeyTypeHYOK
			k.NativeID = &keyProvider.KeyID
			k.ManagementAccessData = hyokInfo
			k.Provider = providerTest
			k.CryptoAccessData = cryptoBytes
		})

		createdKey, err := km.Create(ctx, key)
		require.NoError(t, err)

		resultData := createdKey.GetCryptoAccessData()
		require.NotNil(t, resultData)
		require.Contains(t, resultData, "non-existent-cert")
		assert.Empty(t, resultData["crypto-1"].CertificateSubject)
	})

	t.Run("should handle HYOK key with no crypto access data", func(t *testing.T) {
		key := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
			k.KeyType = cmkapi.KeyTypeHYOK
			k.NativeID = &keyProvider.KeyID
			k.ManagementAccessData = hyokInfo
			k.Provider = providerTest
		})

		createdKey, err := km.Create(ctx, key)
		require.NoError(t, err)
		assert.NotNil(t, createdKey)
	})
}

func TestEditableCryptoData(t *testing.T) {
	t.Parallel()

	km, r, ctx, _, _ := SetupKeyTest(t)

	regionEditable := "region1"
	regionNonEditable := "region2"

	cryptoData, err := json.Marshal(model.KeyAccessData{
		regionEditable:    cmkapi.KeyAccessDetailsRegion{},
		regionNonEditable: cmkapi.KeyAccessDetailsRegion{},
	})
	require.NoError(t, err)

	t.Run("Should all be editable on non primary Key", func(t *testing.T) {
		kc := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {})

		sysFailed := testutils.NewSystem(func(sys *model.System) {
			sys.KeyConfigurationID = new(kc.ID)
			sys.Region = regionEditable
			sys.Status = cmkapi.SystemStatusFAILED
		})

		sysConnected := testutils.NewSystem(func(sys *model.System) {
			sys.KeyConfigurationID = new(kc.ID)
			sys.Region = regionNonEditable
			sys.Status = cmkapi.SystemStatusCONNECTED
		})

		key := testutils.NewKey(func(k *model.Key) {
			k.KeyType = cmkapi.KeyTypeHYOK
			k.CryptoAccessData = cryptoData
			k.KeyConfigurationID = kc.ID
		})

		testutils.CreateTestEntities(ctx, t, r, kc, sysFailed, sysConnected, key)
		ctx := testutils.InjectBusinessUserDataIntoContext(ctx, uuid.NewString(), []string{kc.AdminGroup.IAMIdentifier})

		key, err = km.Get(ctx, key.ID)
		assert.NoError(t, err)

		assert.True(t, key.EditableRegions[regionEditable])
		assert.True(t, key.EditableRegions[regionNonEditable])
	})

	t.Run("Should be editable on pkey only on failed regions", func(t *testing.T) {
		keyConfigID := uuid.New()

		key := testutils.NewKey(func(k *model.Key) {
			k.KeyType = cmkapi.KeyTypeHYOK
			k.CryptoAccessData = cryptoData
			k.KeyConfigurationID = keyConfigID
		})
		kc := testutils.NewKeyConfig(func(kc *model.KeyConfiguration) {
			kc.ID = keyConfigID
			kc.PrimaryKeyID = &key.ID
		})

		sysFailed := testutils.NewSystem(func(sys *model.System) {
			sys.KeyConfigurationID = new(kc.ID)
			sys.Region = regionEditable
			sys.Status = cmkapi.SystemStatusFAILED
		})

		sysConnected := testutils.NewSystem(func(sys *model.System) {
			sys.KeyConfigurationID = new(kc.ID)
			sys.Region = regionNonEditable
			sys.Status = cmkapi.SystemStatusCONNECTED
		})

		testutils.CreateTestEntities(ctx, t, r, key, kc, sysFailed, sysConnected)

		localCtx := testutils.InjectBusinessUserDataIntoContext(ctx, uuid.NewString(), []string{kc.AdminGroup.IAMIdentifier})

		key, err = km.Get(localCtx, key.ID)
		assert.NoError(t, err)

		assert.True(t, key.EditableRegions[regionEditable])
		assert.False(t, key.EditableRegions[regionNonEditable])
	})
}

func TestGet(t *testing.T) {
	t.Parallel()

	keyProviderPlugin := testplugins.NewTestKeyManagement(true, true)
	plugin := &failingNTimesKeyManagement{inner: keyProviderPlugin}
	km, r, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, plugin))

	createdKey := createTestSystemManagedKey(t, km, r, ctx, keyConfig.ID)
	hyokKey := createTestHYOKKey(t, km, ctx, keyConfig.ID, keyProviderPlugin)
	byokKey := createTestBYOKKey(t, r, ctx, keyConfig.ID, cmkapi.KeyStatePENDINGIMPORT, keyProviderPlugin)

	tests := []struct {
		name    string
		keyID   uuid.UUID
		wantErr bool
	}{
		{
			name:    "Existing managed key",
			keyID:   createdKey.ID,
			wantErr: false,
		},
		{
			name:    "Existing hyok key",
			keyID:   hyokKey.ID,
			wantErr: false,
		},
		{
			name:    "ExistingBYOKKey",
			keyID:   byokKey.ID,
			wantErr: false,
		},
		{
			name:    "Non-existent key",
			keyID:   uuid.New(),
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := km.Get(ctx, tt.keyID)

			if tt.wantErr {
				assert.Error(t, err)
				assert.Nil(t, result)
			} else {
				assert.NoError(t, err)
				assert.NotNil(t, result)
				assert.Equal(t, tt.keyID, result.ID)
			}
		})
	}

	t.Run("Should get byok key state from provider", func(t *testing.T) {
		stored := &model.Key{ID: byokKey.ID}
		_, err := r.First(ctx, stored, *repo.NewQuery())
		require.NoError(t, err)
		require.Equal(t, cmkapi.KeyStatePENDINGIMPORT, stored.State)

		keyProviderPlugin.KeyStore[*byokKey.NativeID].Status = testplugins.EnabledKeyStatus
		result, err := km.Get(ctx, byokKey.ID)
		require.NoError(t, err)
		assert.Equal(t, cmkapi.KeyStateENABLED, result.State)

		_, err = r.First(ctx, stored, *repo.NewQuery())
		require.NoError(t, err)
		assert.Equal(t, cmkapi.KeyStateENABLED, stored.State)
	})

	t.Run("HYOK get with missing native ID", func(t *testing.T) {
		for _, tt := range []struct {
			name     string
			nativeID *string
		}{
			{name: "nil"},
			{name: "empty", nativeID: new("")},
		} {
			t.Run(tt.name, func(t *testing.T) {
				key := createTestHYOKKey(t, km, ctx, keyConfig.ID, keyProviderPlugin)
				key.NativeID = tt.nativeID
				require.NoError(t, r.Set(ctx, key, *repo.NewQuery()))

				result, err := km.Get(ctx, key.ID)
				require.NoError(t, err)
				assert.Equal(t, cmkapi.KeyStateUNKNOWN, result.State)

				stored := &model.Key{ID: key.ID}
				_, err = r.First(ctx, stored, *repo.NewQuery())
				require.NoError(t, err)
				assert.Equal(t, cmkapi.KeyStateUNKNOWN, stored.State)
			})
		}
	})

	t.Run("BYOK get persists ERROR when provider get fails", func(t *testing.T) {
		key := createTestBYOKKey(t, r, ctx, keyConfig.ID, cmkapi.KeyStateENABLED, keyProviderPlugin)
		plugin.getErr = grpcstatus.Error(codes.Unavailable, "keystore unavailable")
		t.Cleanup(func() { plugin.getErr = nil })

		result, err := km.Get(ctx, key.ID)
		require.NoError(t, err)
		assert.Equal(t, cmkapi.KeyStateERROR, result.State)

		stored := &model.Key{ID: key.ID}
		_, err = r.First(ctx, stored, *repo.NewQuery())
		require.NoError(t, err)
		assert.Equal(t, cmkapi.KeyStateERROR, stored.State)
	})
}

func TestHYOKSync(t *testing.T) {
	t.Parallel()

	t.Run("HYOK key state is enabled after creation", func(t *testing.T) {
		keyProviderPlugin := testplugins.NewTestKeyManagement(true, true)
		km, _, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, keyProviderPlugin))
		hyokKey := createTestHYOKKey(t, km, ctx, keyConfig.ID, keyProviderPlugin)

		gotKey, err := km.Get(ctx, hyokKey.ID)
		assert.NoError(t, err)
		assert.Equal(t, cmkapi.KeyStateENABLED, gotKey.State)
	})

	t.Run("HYOK key state syncs after provider disable", func(t *testing.T) {
		keyProviderPlugin := testplugins.NewTestKeyManagement(true, true)
		km, _, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, keyProviderPlugin))
		hyokKey := createTestHYOKKey(t, km, ctx, keyConfig.ID, keyProviderPlugin)

		key, err := km.Get(ctx, hyokKey.ID)
		assert.NoError(t, err)
		assert.Equal(t, cmkapi.KeyStateENABLED, key.State)

		disableKey(t, km, ctx, hyokKey)

		key, err = km.Get(ctx, hyokKey.ID)
		assert.NoError(t, err)
		assert.Equal(t, cmkapi.KeyStateDISABLED, key.State)
		err = enableKey(t, km, ctx, hyokKey)
		assert.NoError(t, err)
	})

	t.Run("hyok state syncs after provider disable", func(t *testing.T) {
		keyProviderPlugin := testplugins.NewTestKeyManagement(true, true)
		km, _, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, keyProviderPlugin))
		hyokKey := createTestHYOKKey(t, km, ctx, keyConfig.ID, keyProviderPlugin)

		key, err := km.Get(ctx, hyokKey.ID)
		assert.NoError(t, err)
		assert.Equal(t, cmkapi.KeyStateENABLED, key.State)

		provider, err := km.GetOrInitProvider(ctx, hyokKey)
		assert.NoError(t, err)
		_, err = provider.Client.DisableKey(ctx, &keymanagement.DisableKeyRequest{
			Parameters: keymanagement.RequestParameters{
				KeyID:  *hyokKey.NativeID,
				Config: common.KeystoreConfig{Values: provider.Config.Values},
			},
		})
		assert.NoError(t, err)
		err = km.SyncHYOKKeys(ctx)
		assert.NoError(t, err)
		key, err = km.Get(ctx, hyokKey.ID)
		assert.NoError(t, err)
		assert.Equal(t, cmkapi.KeyStateDISABLED, key.State)
		err = enableKey(t, km, ctx, hyokKey)
		assert.NoError(t, err)
	})

	t.Run("hyok sync delete", func(t *testing.T) {
		keyProviderPlugin := testplugins.NewTestKeyManagement(true, true)
		km, _, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, keyProviderPlugin))
		hyokKey := createTestHYOKKey(t, km, ctx, keyConfig.ID, keyProviderPlugin)

		key, err := km.Get(ctx, hyokKey.ID)
		assert.NoError(t, err)
		assert.Equal(t, cmkapi.KeyStateENABLED, key.State)

		deleteKey(t, km, ctx, hyokKey)
		err = km.SyncHYOKKeys(ctx)
		assert.NoError(t, err)
		key, err = km.Get(ctx, hyokKey.ID)
		assert.NoError(t, err)
		assert.Equal(t, cmkapi.KeyStatePENDINGDELETION, key.State)
	})

	t.Run("hyok sync delete/enable", func(t *testing.T) {
		keyProviderPlugin := testplugins.NewTestKeyManagement(true, true)
		km, _, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, keyProviderPlugin))
		hyokKey := createTestHYOKKey(t, km, ctx, keyConfig.ID, keyProviderPlugin)

		key, err := km.Get(ctx, hyokKey.ID)
		assert.NoError(t, err)
		assert.Equal(t, cmkapi.KeyStateENABLED, key.State)

		deleteKey(t, km, ctx, hyokKey)
		syncAndVerifyState(t, km, ctx, hyokKey, cmkapi.KeyStatePENDINGDELETION)

		err = enableKey(t, km, ctx, hyokKey)
		assert.NoError(t, err)
		syncAndVerifyState(t, km, ctx, hyokKey, cmkapi.KeyStateENABLED)
	})

	t.Run("hyok sync delete/disable", func(t *testing.T) {
		keyProviderPlugin := testplugins.NewTestKeyManagement(true, true)
		km, _, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, keyProviderPlugin))
		hyokKey := createTestHYOKKey(t, km, ctx, keyConfig.ID, keyProviderPlugin)

		key, err := km.Get(ctx, hyokKey.ID)
		assert.NoError(t, err)
		assert.Equal(t, cmkapi.KeyStateENABLED, key.State)

		deleteKey(t, km, ctx, hyokKey)
		syncAndVerifyState(t, km, ctx, hyokKey, cmkapi.KeyStatePENDINGDELETION)

		disableKey(t, km, ctx, hyokKey)
		syncAndVerifyState(t, km, ctx, hyokKey, cmkapi.KeyStateDISABLED)
	})

	t.Run("hyok state syncs on key deleted", func(t *testing.T) {
		keyProviderPlugin := testplugins.NewTestKeyManagement(true, true)
		km, r, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, keyProviderPlugin))
		hyokKey := createTestHYOKKey(t, km, ctx, keyConfig.ID, keyProviderPlugin)

		key, err := km.Get(ctx, hyokKey.ID)
		assert.NoError(t, err)
		assert.Equal(t, cmkapi.KeyStateENABLED, key.State)

		key.NativeID = new("invalid-key-id")
		_, err = r.Patch(ctx, key, *repo.NewQuery())
		assert.NoError(t, err)
		syncAndVerifyState(t, km, ctx, hyokKey, cmkapi.KeyStateDELETED)
	})

	t.Run("hyok state syncs on auth change", func(t *testing.T) {
		keyProviderPlugin := testplugins.NewTestKeyManagement(true, true)
		km, r, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, keyProviderPlugin))
		hyokKey := createTestHYOKKey(t, km, ctx, keyConfig.ID, keyProviderPlugin)

		key, err := km.Get(ctx, hyokKey.ID)
		assert.NoError(t, err)
		assert.Equal(t, cmkapi.KeyStateENABLED, key.State)

		key.ManagementAccessData = []byte("{\"invalid\": \"data\"}")
		_, err = r.Patch(ctx, key, *repo.NewQuery())
		assert.NoError(t, err)
		syncAndVerifyState(t, km, ctx, hyokKey, cmkapi.KeyStateFORBIDDEN)
	})

	t.Run("hyok state disable twice then enable twice", func(t *testing.T) {
		keyProviderPlugin := testplugins.NewTestKeyManagement(true, true)
		km, _, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, keyProviderPlugin))
		hyokKey := createTestHYOKKey(t, km, ctx, keyConfig.ID, keyProviderPlugin)

		key, err := km.Get(ctx, hyokKey.ID)
		assert.NoError(t, err)
		assert.Equal(t, cmkapi.KeyStateENABLED, key.State)

		disableKey(t, km, ctx, hyokKey)
		syncAndVerifyState(t, km, ctx, hyokKey, cmkapi.KeyStateDISABLED)

		disableKey(t, km, ctx, hyokKey)
		syncAndVerifyState(t, km, ctx, hyokKey, cmkapi.KeyStateDISABLED)

		err = enableKey(t, km, ctx, hyokKey)
		assert.NoError(t, err)
		syncAndVerifyState(t, km, ctx, hyokKey, cmkapi.KeyStateENABLED)

		err = enableKey(t, km, ctx, hyokKey)
		assert.NoError(t, err)
		syncAndVerifyState(t, km, ctx, hyokKey, cmkapi.KeyStateENABLED)
	})
}

func syncAndVerifyState(t *testing.T, km *manager.KeyManager, ctx context.Context, hyokKey *model.Key, expectedState cmkapi.KeyState) {
	t.Helper()
	err := km.SyncHYOKKeys(ctx)
	assert.NoError(t, err)
	key, err := km.Get(ctx, hyokKey.ID)
	assert.NoError(t, err)
	assert.Equal(t, expectedState, key.State)
}

func disableKey(t *testing.T, km *manager.KeyManager, ctx context.Context, hyokKey *model.Key) {
	t.Helper()
	provider, err := km.GetOrInitProvider(ctx, hyokKey)
	assert.NoError(t, err)
	_, err = provider.Client.DisableKey(ctx, &keymanagement.DisableKeyRequest{
		Parameters: keymanagement.RequestParameters{
			KeyID:  *hyokKey.NativeID,
			Config: common.KeystoreConfig{Values: provider.Config.Values},
		},
	})
	assert.NoError(t, err)
}

func deleteKey(t *testing.T, km *manager.KeyManager, ctx context.Context, hyokKey *model.Key) {
	t.Helper()
	provider, err := km.GetOrInitProvider(ctx, hyokKey)
	assert.NoError(t, err)
	_, err = provider.Client.DeleteKey(ctx, &keymanagement.DeleteKeyRequest{
		Parameters: keymanagement.RequestParameters{
			KeyID:  *hyokKey.NativeID,
			Config: common.KeystoreConfig{Values: provider.Config.Values},
		},
	})
	assert.NoError(t, err)
}

func enableKey(t *testing.T, km *manager.KeyManager, ctx context.Context, hyokKey *model.Key) error {
	t.Helper()
	provider, err := km.GetOrInitProvider(ctx, hyokKey)
	assert.NoError(t, err)
	_, err = provider.Client.EnableKey(ctx, &keymanagement.EnableKeyRequest{
		Parameters: keymanagement.RequestParameters{
			KeyID:  *hyokKey.NativeID,
			Config: common.KeystoreConfig{Values: provider.Config.Values},
		},
	})
	assert.NoError(t, err)

	return err
}

func TestList(t *testing.T) {
	t.Parallel()

	km, r, ctx, keyConfig, _ := SetupKeyTest(t)

	createTestSystemManagedKey(t, km, r, ctx, keyConfig.ID)
	createTestSystemManagedKey(t, km, r, ctx, keyConfig.ID)

	sys := testutils.NewSystem(func(sys *model.System) {
		sys.Status = cmkapi.SystemStatusFAILED
		sys.KeyConfigurationID = new(keyConfig.ID)
	})

	testutils.CreateTestEntities(ctx, t, r, sys)

	tests := []struct {
		name          string
		skip          int
		top           int
		expectedCount int
		wantErr       bool
	}{
		{
			name:          "List all keys",
			skip:          0,
			top:           10,
			expectedCount: 2,
			wantErr:       false,
		},
		{
			name:          "List with pagination",
			skip:          0,
			top:           1,
			expectedCount: 2,
			wantErr:       false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			results, total, err := km.GetKeys(ctx, keyConfig.ID, keysParams(tt.skip, tt.top, true, nil))

			if tt.wantErr {
				assert.Error(t, err)
				assert.Nil(t, results)
			} else {
				assert.NoError(t, err)
				assert.NotNil(t, results)
				assert.Equal(t, tt.expectedCount, total)
				assert.LessOrEqual(t, len(results), tt.top)
			}
		})
	}
}

//nolint:nestif
func TestUpdate(t *testing.T) {
	t.Parallel()

	keyProviderPlugin := testplugins.NewTestKeyManagement(true, true)
	km, r, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, keyProviderPlugin))
	seedDefaultKeystore(t, r, ctx)
	createdKey := createTestBYOKKey(t, r, ctx, keyConfig.ID, cmkapi.KeyStateENABLED, keyProviderPlugin)

	tests := []struct {
		name     string
		keyID    uuid.UUID
		keyPatch cmkapi.KeyPatch
		wantErr  bool
	}{
		{
			name:  "Update name and description",
			keyID: createdKey.ID,
			keyPatch: cmkapi.KeyPatch{
				Name:        new("updated-name"),
				Description: new("Updated description"),
			},
			wantErr: false,
		},
		{
			name:  "Disable key",
			keyID: createdKey.ID,
			keyPatch: cmkapi.KeyPatch{
				Enabled: new(false),
			},
			wantErr: false,
		},
		{
			name:  "Enable key",
			keyID: createdKey.ID,
			keyPatch: cmkapi.KeyPatch{
				Enabled: new(true),
			},
			wantErr: false,
		},
		{
			name:  "Non-existent key",
			keyID: uuid.New(),
			keyPatch: cmkapi.KeyPatch{
				Name: new("new-name"),
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := km.UpdateKey(ctx, tt.keyID, tt.keyPatch)

			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
				updatedKey, err := km.Get(ctx, tt.keyID)
				assert.NoError(t, err)

				if tt.keyPatch.Name != nil {
					assert.Equal(t, *tt.keyPatch.Name, updatedKey.Name)
				}

				if tt.keyPatch.Description != nil {
					assert.Equal(t, *tt.keyPatch.Description, updatedKey.Description)
				}

				if tt.keyPatch.Enabled != nil {
					assert.Equal(t, *tt.keyPatch.Enabled, updatedKey.State == cmkapi.KeyStateENABLED)

					if *tt.keyPatch.Enabled {
						assert.Equal(t, cmkapi.KeyStateENABLED, updatedKey.State)
					} else {
						assert.Equal(t, cmkapi.KeyStateDISABLED, updatedKey.State)
					}
				}
			}
		})
	}

	t.Run("Should allow disabling an ENABLED BYOK key", func(t *testing.T) {
		// The guard must not block enable/disable on a BYOK key that already holds material.
		enabledBYOK := createTestBYOKKey(t, r, ctx, keyConfig.ID, cmkapi.KeyStateENABLED, keyProviderPlugin)

		updated, err := km.UpdateKey(ctx, enabledBYOK.ID, cmkapi.KeyPatch{Enabled: new(false)})
		assert.NoError(t, err)
		assert.Equal(t, cmkapi.KeyStateDISABLED, updated.State)
	})

	t.Run("Should allow adding more crypto regions with uneditable ones", func(t *testing.T) {
		keyConfig := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {})
		testutils.CreateTestEntities(ctx, t, r, keyConfig)
		ctx := testutils.InjectBusinessUserDataIntoContext(ctx, uuid.NewString(), []string{keyConfig.AdminGroup.IAMIdentifier})

		key := createTestHYOKKey(t, km, ctx, keyConfig.ID, keyProviderPlugin)
		keyConfig.PrimaryKeyID = &key.ID

		_, err := r.Patch(ctx, keyConfig, *repo.NewQuery())
		assert.NoError(t, err)

		// Create system to make region not editable
		keyPatch := cmkapi.KeyPatch{
			AccessDetails: &cmkapi.KeyAccessDetails{
				Crypto: &map[string]cmkapi.KeyAccessDetailsRegion{
					"crypto-2": {
						AdditionalProperties: map[string]any{"key": "value"},
					},
				},
			},
		}
		system1 := testutils.NewSystem(func(s *model.System) {
			s.KeyConfigurationID = &keyConfig.ID
			s.Status = cmkapi.SystemStatusCONNECTED
			s.Region = "crypto-1"
		})
		testutils.CreateTestEntities(ctx, t, r, system1)
		res, err := km.UpdateKey(ctx, key.ID, keyPatch)
		assert.NoError(t, err)

		cryptoData := res.GetCryptoAccessData()
		assert.Contains(t, cryptoData, "crypto-2")
	})

	t.Run("Should only override sent fields on registered regions", func(t *testing.T) {
		keyConfig := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {})
		testutils.CreateTestEntities(ctx, t, r, keyConfig)
		ctx := testutils.InjectBusinessUserDataIntoContext(ctx, uuid.NewString(), []string{keyConfig.AdminGroup.IAMIdentifier})

		key := createTestHYOKKey(t, km, ctx, keyConfig.ID, keyProviderPlugin)
		keyConfig.PrimaryKeyID = &key.ID

		_, err := r.Patch(ctx, keyConfig, *repo.NewQuery())
		assert.NoError(t, err)

		keyPatch := cmkapi.KeyPatch{
			AccessDetails: &cmkapi.KeyAccessDetails{
				Crypto: &map[string]cmkapi.KeyAccessDetailsRegion{
					"crypto-1": {
						AdditionalProperties: map[string]any{
							"someKey": "patchValue",
						},
					},
				},
			},
		}
		res, err := km.UpdateKey(ctx, key.ID, keyPatch)
		assert.NoError(t, err)

		cryptoData := res.GetCryptoAccessData()
		assert.NotNil(t, cryptoData["crypto-1"].CertificateSubject)
		someKeyVal, ok := cryptoData["crypto-1"].Get("someKey")
		assert.True(t, ok)
		assert.Equal(t, "patchValue", someKeyVal)
	})

	t.Run("Should set certificate subject from config when adding a region matching a cert", func(t *testing.T) {
		keyConfig := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {})
		testutils.CreateTestEntities(ctx, t, r, keyConfig)
		ctx := testutils.InjectBusinessUserDataIntoContext(ctx, uuid.NewString(), []string{keyConfig.AdminGroup.IAMIdentifier})

		// Key starts with no crypto regions, so patching "crypto-1" (which has a
		// configured cert) goes through newCryptoRegion and sets the subject.
		hyokInfo, err := json.Marshal(testutils.ValidKeystoreAccountInfo)
		require.NoError(t, err)
		keyProvider, err := keyProviderPlugin.CreateKey(ctx, &keymanagement.CreateKeyRequest{KeyType: keymanagement.HYOK})
		require.NoError(t, err)

		key := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
			k.KeyType = cmkapi.KeyTypeHYOK
			k.NativeID = &keyProvider.KeyID
			k.ManagementAccessData = hyokInfo
			k.Provider = providerTest
			k.CryptoAccessData = []byte("{}")
		})
		createdKey, err := km.Create(ctx, key)
		require.NoError(t, err)

		keyPatch := cmkapi.KeyPatch{
			AccessDetails: &cmkapi.KeyAccessDetails{
				Crypto: &map[string]cmkapi.KeyAccessDetailsRegion{
					"crypto-1": {
						AdditionalProperties: map[string]any{"key": "value"},
					},
				},
			},
		}
		res, err := km.UpdateKey(ctx, createdKey.ID, keyPatch)
		require.NoError(t, err)

		cryptoData := res.GetCryptoAccessData()
		require.Contains(t, cryptoData, "crypto-1")
		require.NotNil(t, cryptoData["crypto-1"].CertificateSubject)
		assert.Equal(t,
			"CN=test_tenant0,OU=OU1/OU2,O=TestOrg,L=Berlin,C=DE",
			*cryptoData["crypto-1"].CertificateSubject,
		)
	})

	t.Run("Should reject enable/disable on a PENDING_IMPORT key", func(t *testing.T) {
		freshKeyConfig := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {})
		testutils.CreateTestEntities(ctx, t, r, freshKeyConfig)
		localCtx := testutils.InjectBusinessUserDataIntoContext(
			ctx, uuid.NewString(), []string{freshKeyConfig.AdminGroup.IAMIdentifier},
		)

		byokKey := createTestBYOKKey(t, r, localCtx, freshKeyConfig.ID, cmkapi.KeyStatePENDINGIMPORT, keyProviderPlugin)

		for _, enabled := range []bool{true, false} {
			_, err := km.UpdateKey(localCtx, byokKey.ID, cmkapi.KeyPatch{Enabled: new(enabled)})
			assert.ErrorIs(t, err, manager.ErrPendingImportStateNotEditable)

			unchanged, getErr := km.Get(localCtx, byokKey.ID)
			assert.NoError(t, getErr)
			assert.Equal(t, cmkapi.KeyStatePENDINGIMPORT, unchanged.State)
		}
	})
}

func TestDelete(t *testing.T) {
	t.Parallel()

	keyProviderPlugin := testplugins.NewTestKeyManagement(true, true)
	km, r, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, keyProviderPlugin))

	createdKey := createTestSystemManagedKey(t, km, r, ctx, keyConfig.ID)
	createdPrimaryKey, err := km.Create(ctx, testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfig.ID
	}))
	require.NoError(t, err)
	byokKey := createTestBYOKKey(t, r, ctx, keyConfig.ID, cmkapi.KeyStatePENDINGIMPORT, keyProviderPlugin)

	keyID := uuid.New()
	keyConfigID := uuid.New()
	sys := testutils.NewSystem(func(s *model.System) {
		s.KeyConfigurationID = &keyConfigID
	})
	keyFailSystems := testutils.NewKey(func(k *model.Key) {
		k.ID = keyID
		k.KeyConfigurationID = keyConfigID
	})
	keyConfigWSystems := testutils.NewKeyConfig(func(k *model.KeyConfiguration) {
		k.ID = keyConfigID
		k.PrimaryKeyID = &keyFailSystems.ID
	})

	testutils.CreateTestEntities(ctx, t, r, keyFailSystems, keyConfigWSystems, sys)

	// Primary PENDING_IMPORT BYOK key with a connected system: a reverted key, deletion rejected.
	pendingImportPrimaryID := uuid.New()
	keyConfigPendingPrimary := testutils.NewKeyConfig(func(k *model.KeyConfiguration) {
		k.PrimaryKeyID = new(pendingImportPrimaryID)
		// Reuse the authorized admin group so the test's business user can delete this key.
		k.AdminGroup = keyConfig.AdminGroup
	})
	pendingSys := testutils.NewSystem(func(s *model.System) {
		s.KeyConfigurationID = new(keyConfigPendingPrimary.ID)
	})
	pendingProviderKey, err := keyProviderPlugin.CreateKey(ctx, &keymanagement.CreateKeyRequest{KeyType: keymanagement.BYOK})
	require.NoError(t, err)
	pendingImportPrimaryKey := testutils.NewKey(func(k *model.Key) {
		k.ID = pendingImportPrimaryID
		k.KeyConfigurationID = keyConfigPendingPrimary.ID
		k.KeyType = constants.KeyTypeBYOK
		k.State = cmkapi.KeyStatePENDINGIMPORT
		k.NativeID = &pendingProviderKey.KeyID
	})

	testutils.CreateTestEntities(ctx, t, r, pendingImportPrimaryKey, keyConfigPendingPrimary, pendingSys)

	enabledPrimaryID := uuid.New()
	keyConfigEnabledPrimary := testutils.NewKeyConfig(func(k *model.KeyConfiguration) {
		k.PrimaryKeyID = new(enabledPrimaryID)
		k.AdminGroup = keyConfig.AdminGroup
	})
	enabledSys := testutils.NewSystem(func(s *model.System) {
		s.KeyConfigurationID = new(keyConfigEnabledPrimary.ID)
	})
	enabledProviderKey, err := keyProviderPlugin.CreateKey(ctx, &keymanagement.CreateKeyRequest{KeyType: keymanagement.BYOK})
	require.NoError(t, err)
	keyProviderPlugin.KeyStore[enabledProviderKey.KeyID].Status = testplugins.EnabledKeyStatus
	enabledPrimaryKey := testutils.NewKey(func(k *model.Key) {
		k.ID = enabledPrimaryID
		k.KeyConfigurationID = keyConfigEnabledPrimary.ID
		k.KeyType = constants.KeyTypeBYOK
		k.State = cmkapi.KeyStateENABLED
		k.NativeID = &enabledProviderKey.KeyID
	})

	testutils.CreateTestEntities(ctx, t, r, enabledPrimaryKey, keyConfigEnabledPrimary, enabledSys)

	enabledBYOK := createTestBYOKKey(t, r, ctx, keyConfig.ID, cmkapi.KeyStateENABLED, keyProviderPlugin)
	disabledBYOK := createTestBYOKKey(t, r, ctx, keyConfig.ID, cmkapi.KeyStateDISABLED, keyProviderPlugin)
	pendingCreationBYOK := createTestBYOKKey(t, r, ctx, keyConfig.ID, cmkapi.KeyStatePENDINGCREATION, keyProviderPlugin)
	errorBYOK := createTestBYOKKey(t, r, ctx, keyConfig.ID, cmkapi.KeyStateERROR, keyProviderPlugin)

	tests := []struct {
		name      string
		key       *model.Key
		wantErr   bool
		wantErrIs error
		isPrimary bool
	}{
		{
			name:    "Delete existing key",
			key:     createdKey,
			wantErr: false,
		},
		{
			name:    "Should fail on delete pkey with connected systems",
			key:     keyFailSystems,
			wantErr: true,
		},
		{
			name:      "Delete primary key should also delete reference on key_config",
			key:       createdPrimaryKey,
			wantErr:   false,
			isPrimary: true,
		},
		{
			name:    "Should fail on delete primary PENDING_IMPORT BYOK key with connected systems",
			key:     pendingImportPrimaryKey,
			wantErr: true,
		},
		{
			name:      "Should fail on delete ENABLED BYOK primary regardless of connected systems",
			key:       enabledPrimaryKey,
			wantErr:   true,
			wantErrIs: manager.ErrKeyStateNotDeletable,
		},
		{
			name:      "Should fail on delete ENABLED BYOK key",
			key:       enabledBYOK,
			wantErr:   true,
			wantErrIs: manager.ErrKeyStateNotDeletable,
		},
		{
			name:      "Should fail on delete DISABLED BYOK key",
			key:       disabledBYOK,
			wantErr:   true,
			wantErrIs: manager.ErrKeyStateNotDeletable,
		},
		{
			name:    "Should delete PENDING_CREATION BYOK key",
			key:     pendingCreationBYOK,
			wantErr: false,
		},
		{
			name:    "Should delete ERROR BYOK key",
			key:     errorBYOK,
			wantErr: false,
		},
		{
			name:    "DeleteExistingBYOKKey",
			key:     byokKey,
			wantErr: false,
		},
		{
			name:    "Delete non-existent key",
			key:     testutils.NewKey(func(_ *model.Key) {}),
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := km.Delete(ctx, tt.key.ID)

			if tt.wantErr {
				assert.Error(t, err)
				if tt.wantErrIs != nil {
					assert.ErrorIs(t, err, tt.wantErrIs)
				}
			} else {
				assert.NoError(t, err)
				_, err := km.Get(ctx, tt.key.ID)
				assert.Error(t, err)
			}

			if tt.isPrimary {
				keyConfig := &model.KeyConfiguration{ID: tt.key.KeyConfigurationID}
				_, err := r.First(ctx, keyConfig, *repo.NewQuery())
				assert.NoError(t, err)
				assert.Nil(t, keyConfig.PrimaryKeyID)
			}
		})
	}

	// Deleting a primary key must clear the config's PrimaryKeyID.
	t.Run("Primary key deletion clears PrimaryKeyID", func(t *testing.T) {
		primaryID := uuid.New()
		danglingConfig := testutils.NewKeyConfig(func(k *model.KeyConfiguration) {
			k.PrimaryKeyID = new(primaryID)
			k.AdminGroup = keyConfig.AdminGroup
		})
		primaryKey := testutils.NewKey(func(k *model.Key) {
			k.ID = primaryID
			k.KeyConfigurationID = danglingConfig.ID
			k.State = cmkapi.KeyStatePENDINGCREATION
			// No provider-side key to remove; keep the test focused on clearing the FK pointer.
			k.NativeID = nil
		})
		testutils.CreateTestEntities(ctx, t, r, primaryKey, danglingConfig)

		// Precondition: the config genuinely points at the key we are about to delete.
		before := &model.KeyConfiguration{ID: danglingConfig.ID}
		_, err := r.First(ctx, before, *repo.NewQuery())
		require.NoError(t, err)
		require.NotNil(t, before.PrimaryKeyID)
		require.Equal(t, primaryID, *before.PrimaryKeyID)

		err = km.Delete(ctx, primaryKey.ID)
		require.NoError(t, err)

		after := &model.KeyConfiguration{ID: danglingConfig.ID}
		_, err = r.First(ctx, after, *repo.NewQuery())
		assert.NoError(t, err)
		assert.Nil(t, after.PrimaryKeyID)
	})

	// A PENDING_IMPORT BYOK key with no native ID deletes cleanly: no provider call, no nil deref.
	t.Run("Should delete BYOK key with missing NativeID cleanly", func(t *testing.T) {
		noNativeIDKey := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
			k.KeyType = constants.KeyTypeBYOK
			k.State = cmkapi.KeyStatePENDINGIMPORT
			k.NativeID = nil
		})
		testutils.CreateTestEntities(ctx, t, r, noNativeIDKey)

		err := km.Delete(ctx, noNativeIDKey.ID)
		require.NoError(t, err)

		_, err = km.Get(ctx, noNativeIDKey.ID)
		assert.Error(t, err)
	})
}

func TestGetImportParams(t *testing.T) {
	t.Parallel()

	cachedPublicKeyFromDB := "mock-public-key-from-database"
	fetchedPublicKeyFromProvider := "mock-public-key-from-provider"

	t.Run("Success_NilImportParams", func(t *testing.T) {
		keyProviderPlugin := testplugins.NewTestKeyManagement(true, true)
		km, r, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, keyProviderPlugin))
		byokKey := createTestBYOKKey(t, r, ctx, keyConfig.ID, cmkapi.KeyStatePENDINGIMPORT, keyProviderPlugin)

		got, err := km.GetImportParams(ctx, byokKey.ID)
		assert.NoError(t, err)
		assert.Equal(t, fetchedPublicKeyFromProvider, got.PublicKeyPEM)
	})

	t.Run("Success_ImportParamsNotExpired", func(t *testing.T) {
		keyProviderPlugin := testplugins.NewTestKeyManagement(true, true)
		km, r, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, keyProviderPlugin))
		byokKey := createTestBYOKKey(t, r, ctx, keyConfig.ID, cmkapi.KeyStatePENDINGIMPORT, keyProviderPlugin)

		importParams := testutils.NewImportParams(func(ip *model.ImportParams) {
			ip.KeyID = byokKey.ID
			ip.PublicKeyPEM = cachedPublicKeyFromDB
			ip.Expires = new(time.Now().Add(24 * time.Hour))
		})
		testutils.CreateTestEntities(ctx, t, r, importParams)
		got, err := km.GetImportParams(ctx, byokKey.ID)
		assert.NoError(t, err)
		assert.Equal(t, cachedPublicKeyFromDB, got.PublicKeyPEM)
	})

	t.Run("Success_NilExpires", func(t *testing.T) {
		keyProviderPlugin := testplugins.NewTestKeyManagement(true, true)
		km, r, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, keyProviderPlugin))
		byokKey := createTestBYOKKey(t, r, ctx, keyConfig.ID, cmkapi.KeyStatePENDINGIMPORT, keyProviderPlugin)

		importParams := testutils.NewImportParams(func(ip *model.ImportParams) {
			ip.KeyID = byokKey.ID
			ip.PublicKeyPEM = cachedPublicKeyFromDB
			ip.Expires = nil
		})
		testutils.CreateTestEntities(ctx, t, r, importParams)
		got, err := km.GetImportParams(ctx, byokKey.ID)
		assert.NoError(t, err)
		assert.Equal(t, cachedPublicKeyFromDB, got.PublicKeyPEM)
	})

	t.Run("Success_ImportParamsExpired", func(t *testing.T) {
		keyProviderPlugin := testplugins.NewTestKeyManagement(true, true)
		km, r, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, keyProviderPlugin))
		byokKey := createTestBYOKKey(t, r, ctx, keyConfig.ID, cmkapi.KeyStatePENDINGIMPORT, keyProviderPlugin)

		importParams := testutils.NewImportParams(func(ip *model.ImportParams) {
			ip.KeyID = byokKey.ID
			ip.PublicKeyPEM = cachedPublicKeyFromDB
			ip.Expires = new(time.Now().Add(-1 * time.Hour))
		})
		testutils.CreateTestEntities(ctx, t, r, importParams)
		got, err := km.GetImportParams(ctx, byokKey.ID)
		require.NoError(t, err)
		assert.Equal(t, importParams.ID, got.ID)
		assert.Equal(t, fetchedPublicKeyFromProvider, got.PublicKeyPEM)
	})

	t.Run("Error_InvalidKeyType", func(t *testing.T) {
		keyProviderPlugin := testplugins.NewTestKeyManagement(true, true)
		km, _, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, keyProviderPlugin))
		sysKey := createTestHYOKKey(t, km, ctx, keyConfig.ID, keyProviderPlugin)
		_, err := km.GetImportParams(ctx, sysKey.ID)
		assert.Error(t, err)
		assert.ErrorIs(t, err, manager.ErrInvalidKeyTypeForImportParams)
		assert.Contains(t, err.Error(), "key type")
	})

	t.Run("Error_InvalidKeyState", func(t *testing.T) {
		km, r, ctx, keyConfig, _ := SetupKeyTest(t)

		byokEnabledKey := testutils.NewKey(func(k *model.Key) {
			k.KeyType = cmkapi.KeyTypeBYOK
			k.State = cmkapi.KeyStateENABLED
			k.KeyConfigurationID = keyConfig.ID
		})
		testutils.CreateTestEntities(ctx, t, r, byokEnabledKey)

		_, err := km.GetImportParams(ctx, byokEnabledKey.ID)
		assert.Error(t, err)
		assert.ErrorIs(t, err, manager.ErrInvalidKeyStateForImportParams)
		assert.Contains(t, err.Error(), "key state")
	})

	t.Run("Error_KeyNotFound", func(t *testing.T) {
		km, _, ctx, _, _ := SetupKeyTest(t)
		_, err := km.GetImportParams(ctx, uuid.New())
		assert.Error(t, err)
	})

	t.Run("Error_Unauthorized_WrongGroup", func(t *testing.T) {
		keyProviderPlugin := testplugins.NewTestKeyManagement(true, true)
		km, r, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, keyProviderPlugin))
		byokKey := createTestBYOKKey(t, r, ctx, keyConfig.ID, cmkapi.KeyStatePENDINGIMPORT, keyProviderPlugin)

		ctxWrongGroup := testutils.InjectBusinessUserDataIntoContext(ctx, uuid.NewString(), []string{"different_group"})
		_, err := km.GetImportParams(ctxWrongGroup, byokKey.ID)
		assert.ErrorIs(t, err, manager.ErrKeyConfigurationNotAllowed)
	})
}

func TestImportKeyMaterial(t *testing.T) {
	t.Parallel()

	validMaterial := "dGVzdC1rZXktbWF0ZXJpYWw="

	t.Run("ImportParamsMissing", func(t *testing.T) {
		keyProviderPlugin := testplugins.NewTestKeyManagement(true, true)
		km, r, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, keyProviderPlugin))

		byokKey := createTestBYOKKey(t, r, ctx, keyConfig.ID, cmkapi.KeyStatePENDINGIMPORT, keyProviderPlugin)

		_, err := km.ImportKeyMaterial(ctx, byokKey.ID, validMaterial)

		assert.Error(t, err)
		assert.ErrorIs(t, err, manager.ErrMissingOrExpiredImportParams)
		assert.Contains(t, err.Error(), "import parameters missing or expired")
	})

	t.Run("ImportParamsExpired", func(t *testing.T) {
		keyProviderPlugin := testplugins.NewTestKeyManagement(true, true)
		km, r, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, keyProviderPlugin))
		byokKey := createTestBYOKKey(t, r, ctx, keyConfig.ID, cmkapi.KeyStatePENDINGIMPORT, keyProviderPlugin)

		paramsJSON, err := json.Marshal(map[string]any{
			"providerParams": "test-provider-params",
		})
		assert.NoError(t, err)

		importParams := testutils.NewImportParams(func(ip *model.ImportParams) {
			ip.KeyID = byokKey.ID
			ip.ProviderParameters = paramsJSON
			ip.Expires = new(time.Now().Add(-1 * time.Hour))
		})
		testutils.CreateTestEntities(ctx, t, r, importParams)

		_, err = km.ImportKeyMaterial(ctx, byokKey.ID, validMaterial)

		assert.Error(t, err)
		assert.ErrorIs(t, err, manager.ErrMissingOrExpiredImportParams)
		assert.Contains(t, err.Error(), "import parameters missing or expired")
	})

	t.Run("Success", func(t *testing.T) {
		keyProviderPlugin := testplugins.NewTestKeyManagement(true, true)
		km, r, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, keyProviderPlugin))
		byokKey := createTestBYOKKey(t, r, ctx, keyConfig.ID, cmkapi.KeyStatePENDINGIMPORT, keyProviderPlugin)

		paramsJSON, err := json.Marshal(map[string]any{
			"providerParams": "test-provider-params",
		})
		assert.NoError(t, err)

		importParams := testutils.NewImportParams(func(ip *model.ImportParams) {
			ip.KeyID = byokKey.ID
			ip.ProviderParameters = paramsJSON
		})
		replica := &model.ReplicaKey{ID: uuid.New(), KeyID: byokKey.ID, NativeID: "replica"}
		replicaParams := testutils.NewImportParams(func(ip *model.ImportParams) {
			ip.KeyID = byokKey.ID
			ip.ReplicaKeyID = &replica.ID
		})
		testutils.CreateTestEntities(ctx, t, r, replica, replicaParams, importParams)

		_, err = km.ImportKeyMaterial(ctx, byokKey.ID, validMaterial)

		require.NoError(t, err)
		_, err = r.First(ctx, importParams, *repo.NewQuery())
		assert.ErrorIs(t, err, repo.ErrNotFound)
		_, err = r.First(ctx, replicaParams, *repo.NewQuery())
		require.NoError(t, err)
	})

	t.Run("EmptyWrappedKeyMaterial", func(t *testing.T) {
		keyProviderPlugin := testplugins.NewTestKeyManagement(true, true)
		km, r, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, keyProviderPlugin))
		byokKey := createTestBYOKKey(t, r, ctx, keyConfig.ID, cmkapi.KeyStatePENDINGIMPORT, keyProviderPlugin)

		_, err := km.ImportKeyMaterial(ctx, byokKey.ID, "")

		assert.Error(t, err)
		assert.ErrorIs(t, err, manager.ErrEmptyKeyMaterial)
		assert.Contains(t, err.Error(), "empty")
	})

	t.Run("InvalidBase64WrappedKeyMaterial", func(t *testing.T) {
		keyProviderPlugin := testplugins.NewTestKeyManagement(true, true)
		km, r, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, keyProviderPlugin))
		byokKey := createTestBYOKKey(t, r, ctx, keyConfig.ID, cmkapi.KeyStatePENDINGIMPORT, keyProviderPlugin)

		_, err := km.ImportKeyMaterial(ctx, byokKey.ID, "not-base64")

		assert.Error(t, err)
		assert.ErrorIs(t, err, manager.ErrInvalidBase64KeyMaterial)
		assert.Contains(t, err.Error(), "base64")
	})

	t.Run("InvalidKeyType", func(t *testing.T) {
		keyProviderPlugin := testplugins.NewTestKeyManagement(true, true)
		km, _, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, keyProviderPlugin))
		sysKey := createTestHYOKKey(t, km, ctx, keyConfig.ID, keyProviderPlugin)

		_, err := km.ImportKeyMaterial(ctx, sysKey.ID, validMaterial)

		assert.Error(t, err)
		assert.ErrorIs(t, err, manager.ErrInvalidKeyTypeForImportKeyMaterial)
		assert.Contains(t, err.Error(), "key type")
	})

	t.Run("InvalidKeyState", func(t *testing.T) {
		keyProviderPlugin := testplugins.NewTestKeyManagement(true, true)
		km, r, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, keyProviderPlugin))
		enabledBYOK := createTestBYOKKey(t, r, ctx, keyConfig.ID, cmkapi.KeyStateENABLED, keyProviderPlugin)

		paramsJSON, err := json.Marshal(map[string]any{
			"providerParams": "test-provider-params",
		})
		assert.NoError(t, err)

		importParams := testutils.NewImportParams(func(ip *model.ImportParams) {
			ip.KeyID = enabledBYOK.ID
			ip.ProviderParameters = paramsJSON
		})
		testutils.CreateTestEntities(ctx, t, r, importParams)

		_, err = km.ImportKeyMaterial(ctx, enabledBYOK.ID, validMaterial)

		assert.Error(t, err)
		assert.ErrorIs(t, err, manager.ErrInvalidKeyStateForImportKeyMaterial)
		assert.Contains(t, err.Error(), "key state")
	})

	t.Run("KeyNotFound", func(t *testing.T) {
		km, _, ctx, _, _ := SetupKeyTest(t)

		_, err := km.ImportKeyMaterial(ctx, uuid.New(), validMaterial)

		assert.Error(t, err)
		assert.ErrorIs(t, err, manager.ErrGetKeyDB)
	})

	t.Run("Error_Unauthorized_WrongGroup", func(t *testing.T) {
		keyProviderPlugin := testplugins.NewTestKeyManagement(true, true)
		km, r, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, keyProviderPlugin))
		byokKey := createTestBYOKKey(t, r, ctx, keyConfig.ID, cmkapi.KeyStatePENDINGIMPORT, keyProviderPlugin)
		importParams := testutils.NewImportParams(func(ip *model.ImportParams) {
			ip.KeyID = byokKey.ID
			ip.Expires = new(time.Now().Add(24 * time.Hour))
		})
		testutils.CreateTestEntities(ctx, t, r, importParams)

		ctxWrongGroup := testutils.InjectBusinessUserDataIntoContext(ctx, uuid.NewString(), []string{"different_group"})
		_, err := km.ImportKeyMaterial(ctxWrongGroup, byokKey.ID, validMaterial)
		assert.ErrorIs(t, err, manager.ErrKeyConfigurationNotAllowed)
	})
}

func TestKeyRotationTime(t *testing.T) {
	t.Parallel()

	// Setup plugin with custom rotation time
	keyProviderPlugins := testplugins.NewTestKeyManagement(true, true)
	keyProvider, err := keyProviderPlugins.CreateKey(t.Context(), &keymanagement.CreateKeyRequest{
		KeyType: keymanagement.HYOK,
	})
	assert.NoError(t, err)

	// Use custom setup similar to SetupKeyTest but with our plugin instance
	db, tenants, dbConf := testutils.NewTestDB(t, testutils.TestDBConfig{
		CreateDatabase: true,
		WithOrbital:    true,
	})
	tenant := tenants[0]
	ctx := testutils.CreateCtxWithTenant(tenant)
	r := sql.NewRepository(db)

	svcRegistry := testutils.NewTestPlugins(testplugins.WithKeyManagement(testplugins.Name, keyProviderPlugins))
	cryptoCerts := []config.CryptoCert{
		{
			Name: "crypto-1",
			Subject: config.CryptoCertSubject{
				CommonNamePrefix: "test_",
			},
			RootCA: "https://example.com/root.crt",
		},
	}
	cryptoCertsBytes, err := yaml.Marshal(cryptoCerts)
	require.NoError(t, err)

	cfg := &config.Config{
		Database: dbConf,
		Certificates: config.Certificates{
			ValidityDays: config.MinCertificateValidityDays,
		},
		CryptoLayer: config.CryptoLayer{
			CertX509Trusts: commoncfg.SourceRef{
				Source: commoncfg.EmbeddedSourceValue,
				Value:  string(cryptoCertsBytes),
			},
		},
	}
	// Feature flags must be enabled for the injected flag values to be evaluated;
	// otherwise the manager falls back to legacy behaviour (HYOK ungated, BYOK via feature gate).
	cfg.FeatureFlags.Enabled = true

	eventFactory, err := eventprocessor.NewEventFactory(t.Context(), cfg, r)
	assert.NoError(t, err)

	cmkAuditor := &auditor.Auditor{}
	certManager := manager.NewCertificateManager(ctx, r, svcRegistry, cfg)
	flagManager := newTestFlags(cfg, svcRegistry, map[string]bool{
		"enable_byok_" + strings.ToLower(testplugins.Name):          true,
		"enable_hyok_" + strings.ToLower(testplugins.Name):          true,
		"detect_hyok_rotation_" + strings.ToLower(testplugins.Name): true,
	})
	tenantConfigManager := manager.NewTenantConfigManager(r, svcRegistry, cfg, certManager,
		flagManager, nil)
	userManager := manager.NewUserManager(r, cmkAuditor)
	tagManager := manager.NewTagManager(r)
	keyConfigManager := manager.NewKeyConfigManager(r, certManager, userManager, tagManager, cmkAuditor, eventFactory, cfg, nil)
	km := manager.NewKeyManager(r, svcRegistry, tenantConfigManager, keyConfigManager, userManager, certManager, nil, cmkAuditor, nil, nil, flagManager)

	// Create test data
	keyConfig := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {})
	tenantDefaultCert := testutils.NewCertificate(func(_ *model.Certificate) {})
	keystoreDefaultCert := testutils.NewCertificate(func(c *model.Certificate) {
		c.Purpose = model.CertificatePurposeRoleManagement
		c.CommonName = testutils.TestDefaultKeystoreCommonName
	})
	ksConfig := testutils.NewKeystore(func(_ *model.Keystore) {})

	testutils.CreateTestEntities(ctx, t, r, keyConfig, tenantDefaultCert, keystoreDefaultCert, ksConfig)

	// Inject client data for auth
	ctx = testutils.InjectBusinessUserDataIntoContext(ctx, uuid.NewString(), []string{keyConfig.AdminGroup.IAMIdentifier})

	t.Run("Register HYOK key - should use rotation time from keystore", func(t *testing.T) {
		// Create HYOK key
		hyokInfo, err := json.Marshal(testutils.ValidKeystoreAccountInfo)
		require.NoError(t, err)

		key := testutils.NewKey(func(k *model.Key) {
			k.Name = "test-hyok-key"
			k.KeyConfigurationID = keyConfig.ID
			k.KeyType = cmkapi.KeyTypeHYOK
			k.Algorithm = cmkapi.KeyAlgorithmAES256
			k.Provider = testplugins.Name
			k.Region = testRegionUSEast1
			k.NativeID = &keyProvider.KeyID
			k.ManagementAccessData = hyokInfo
		})

		// Register key (which should create initial version with keystore rotation time)
		createdKey, err := km.Create(ctx, key)
		require.NoError(t, err)
		require.NotNil(t, createdKey)

		// Fetch key versions - query directly from repo
		versions, count, err := repo.ListAndCount(
			ctx, r, repo.Pagination{Skip: 0, Top: 10, Count: true},
			model.KeyVersion{},
			repo.NewQuery().Where(repo.NewCompositeKeyGroup(
				repo.NewCompositeKey().Where("key_id", createdKey.ID),
			)),
		)
		require.NoError(t, err)
		assert.Equal(t, 1, count)
		require.Len(t, versions, 1)

		// Verify rotation time matches keystore time (not current time)
		version := versions[0]
		assert.False(t, version.RotatedAt.IsZero(), "RotatedAt should be set")
		assert.NotEqual(t, version.RotatedAt, time.Now().UTC(),
			"RotatedAt should match keystore rotation time, not current time")
	})

	t.Run("Detect key rotation - should use rotation time from keystore", func(t *testing.T) {
		// Create initial key with version
		rotationTime := time.Date(2025, 6, 20, 14, 45, 0, 0, time.UTC)
		hyokInfo, err := json.Marshal(testutils.ValidKeystoreAccountInfo)
		require.NoError(t, err)

		keyProvider, err := keyProviderPlugins.CreateKey(ctx, &keymanagement.CreateKeyRequest{
			KeyType: keymanagement.HYOK,
		})
		assert.NoError(t, err)
		// Register the key in the plugin first
		require.NoError(t, keyProviderPlugins.RotateKey(keyProvider.KeyID, "version-1", &rotationTime))

		key := testutils.NewKey(func(k *model.Key) {
			k.KeyType = cmkapi.KeyTypeHYOK
			k.Provider = testplugins.Name
			k.NativeID = &keyProvider.KeyID
			k.KeyConfigurationID = keyConfig.ID
			k.ManagementAccessData = hyokInfo
			k.KeyVersions = []model.KeyVersion{}
		})
		testutils.CreateTestEntities(ctx, t, r, key)

		// Manually trigger sync for our key (use SyncHYOKKeys which syncs all)
		err = km.SyncHYOKKeys(ctx)
		require.NoError(t, err)

		// Fetch versions again
		versions, count, err := repo.ListAndCount(
			ctx, r, repo.Pagination{Skip: 0, Top: 10, Count: true},
			model.KeyVersion{},
			repo.NewQuery().Where(repo.NewCompositeKeyGroup(
				repo.NewCompositeKey().Where("key_id", key.ID),
			)),
		)
		require.NoError(t, err)
		assert.Equal(t, 2, count, "Should have 2 versions after rotation")
		require.Len(t, versions, 2)

		// Find the new version
		var newVersion *model.KeyVersion
		for _, v := range versions {
			if v.NativeID == "version-1" {
				newVersion = v
				break
			}
		}
		require.NotNil(t, newVersion, "Should find the new version")

		// Verify rotation time matches keystore time for new version
		assert.False(t, newVersion.RotatedAt.IsZero(), "RotatedAt should be set")
		assert.Equal(t, rotationTime.Unix(), newVersion.RotatedAt.Unix(),
			"New version RotatedAt should match keystore rotation time")

		// Verify it's the rotation time from keystore, not current time
		now := time.Now().UTC()
		timeDiff := now.Sub(newVersion.RotatedAt)
		assert.Greater(t, timeDiff.Hours(), float64(24*30*6), // More than 6 months ago
			"RotatedAt should be the keystore time (2025-06-20), not current time")
	})

	t.Run("Fallback to current time when keystore doesn't provide rotation time", func(t *testing.T) {
		// Register the key in the plugin first
		keyProvider, err := keyProviderPlugins.CreateKey(ctx, &keymanagement.CreateKeyRequest{
			KeyType: keymanagement.HYOK,
		})
		assert.NoError(t, err)

		// Rotate key but don't set rotation time (empty string)
		require.NoError(t, keyProviderPlugins.RotateKey(keyProvider.KeyID, "version-1", nil))

		// Create HYOK key
		hyokInfo, err := json.Marshal(testutils.ValidKeystoreAccountInfo)
		require.NoError(t, err)

		key := testutils.NewKey(func(k *model.Key) {
			k.Name = "test-hyok-no-time"
			k.KeyConfigurationID = keyConfig.ID
			k.KeyType = cmkapi.KeyTypeHYOK
			k.Algorithm = cmkapi.KeyAlgorithmAES256
			k.Provider = testplugins.Name
			k.Region = testRegionUSEast1
			k.NativeID = &keyProvider.KeyID
			k.ManagementAccessData = hyokInfo
		})

		beforeCreate := time.Now().UTC()
		createdKey, err := km.Create(ctx, key)
		afterCreate := time.Now().UTC()

		require.NoError(t, err)
		require.NotNil(t, createdKey)

		// Fetch version
		versions, _, err := repo.ListAndCount(
			ctx, r, repo.Pagination{Skip: 0, Top: 10, Count: true},
			model.KeyVersion{},
			repo.NewQuery().Where(repo.NewCompositeKeyGroup(
				repo.NewCompositeKey().Where("key_id", createdKey.ID),
			)),
		)
		require.NoError(t, err)
		require.Len(t, versions, 2)

		// Verify rotation time is current time (between before and after)
		version := versions[0]
		assert.False(t, version.RotatedAt.IsZero(), "RotatedAt should be set")
		assert.True(t, version.RotatedAt.After(beforeCreate) || version.RotatedAt.Equal(beforeCreate),
			"RotatedAt should be current time when keystore doesn't provide it")
		assert.True(t, version.RotatedAt.Before(afterCreate) || version.RotatedAt.Equal(afterCreate),
			"RotatedAt should be current time when keystore doesn't provide it")
	})
}

func TestIsNewKeyVersion(t *testing.T) {
	t.Parallel()

	keyProviderPlugin := testplugins.NewTestKeyManagement(true, true)
	km, r, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, keyProviderPlugin))

	hyokInfo, err := json.Marshal(testutils.ValidKeystoreAccountInfo)
	require.NoError(t, err)

	t.Run("returns false when no existing versions", func(t *testing.T) {
		key := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
			k.KeyType = cmkapi.KeyTypeHYOK
			k.ManagementAccessData = hyokInfo
			k.Provider = providerTest
		})
		testutils.CreateTestEntities(ctx, t, r, key)

		got, err := km.IsNewKeyVersion(ctx, key, &keymanagement.GetKeyVersionsResponse{
			Versions: []keymanagement.KeyVersion{{ID: "v1"}},
		})

		require.NoError(t, err)
		assert.False(t, got)
	})

	t.Run("returns err on db failure", func(t *testing.T) {
		key := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
			k.KeyType = cmkapi.KeyTypeHYOK
			k.ManagementAccessData = hyokInfo
			k.Provider = providerTest
		})
		testutils.CreateTestEntities(ctx, t, r, key)

		canceledCtx, cancel := context.WithCancel(ctx)
		cancel()

		_, err := km.IsNewKeyVersion(canceledCtx, key, &keymanagement.GetKeyVersionsResponse{
			Versions: []keymanagement.KeyVersion{{ID: "v1"}},
		})

		assert.Error(t, err)
	})

	t.Run("returns false when latest version ID matches response", func(t *testing.T) {
		key := createTestHYOKKey(t, km, ctx, keyConfig.ID, keyProviderPlugin)

		versions, _, err := repo.ListAndCount(
			ctx, r, repo.Pagination{Skip: 0, Top: 1, Count: true},
			model.KeyVersion{},
			repo.NewQuery().Where(repo.NewCompositeKeyGroup(
				repo.NewCompositeKey().Where("key_id", key.ID),
			)),
		)
		require.NoError(t, err)
		require.Len(t, versions, 1)

		got, err := km.IsNewKeyVersion(ctx, key, &keymanagement.GetKeyVersionsResponse{
			Versions: []keymanagement.KeyVersion{{ID: versions[0].NativeID}},
		})

		require.NoError(t, err)
		assert.False(t, got)
	})

	t.Run("returns true when version ID does not match", func(t *testing.T) {
		key := createTestHYOKKey(t, km, ctx, keyConfig.ID, keyProviderPlugin)

		got, err := km.IsNewKeyVersion(ctx, key, &keymanagement.GetKeyVersionsResponse{
			Versions: []keymanagement.KeyVersion{{ID: "different-version-id"}},
		})

		require.NoError(t, err)
		assert.True(t, got)
	})
}

func TestHandleSystemsOnKeyRotation(t *testing.T) {
	t.Parallel()

	km, r, ctx, keyConfig, _ := SetupKeyTest(t)

	// Setup test: Create a primary key with some systems
	hyokInfo, err := json.Marshal(testutils.ValidKeystoreAccountInfo)
	require.NoError(t, err)

	primaryKey := testutils.NewKey(func(k *model.Key) {
		k.Name = "primary-key"
		k.KeyConfigurationID = keyConfig.ID
		k.KeyType = cmkapi.KeyTypeHYOK
		k.Algorithm = cmkapi.KeyAlgorithmAES256
		k.Provider = testplugins.Name
		k.Region = testRegionUSEast1
		k.NativeID = new("primary-key-native-id")
		k.ManagementAccessData = hyokInfo
	})

	nonPrimaryKey := testutils.NewKey(func(k *model.Key) {
		k.Name = "non-primary-key"
		k.KeyConfigurationID = keyConfig.ID
		k.KeyType = cmkapi.KeyTypeHYOK
		k.Algorithm = cmkapi.KeyAlgorithmAES256
		k.Provider = testplugins.Name
		k.Region = testRegionUSEast1
		k.NativeID = new("non-primary-key-native-id")
		k.ManagementAccessData = hyokInfo
	})

	// Create systems linked to this key configuration
	system1 := testutils.NewSystem(func(s *model.System) {
		s.KeyConfigurationID = &keyConfig.ID
		s.Status = cmkapi.SystemStatusCONNECTED
	})
	system2 := testutils.NewSystem(func(s *model.System) {
		s.KeyConfigurationID = &keyConfig.ID
		s.Status = cmkapi.SystemStatusCONNECTED
	})

	testutils.CreateTestEntities(ctx, t, r, primaryKey, nonPrimaryKey, system1, system2)

	keyConfig.PrimaryKeyID = &primaryKey.ID
	_, err = r.Patch(ctx, keyConfig, *repo.NewQuery())
	assert.NoError(t, err)

	t.Run("primary key rotation triggers SYSTEM_KEY_ROTATE events on new version", func(t *testing.T) {
		// Simulate rotation detection by calling handleNewKeyVersion
		// First, setup plugin to return a new version
		rotationTime := time.Now().UTC()

		// Seed an existing version so isNewKeyVersion can detect a change.
		existingVersion := testutils.NewKeyVersion(func(kv *model.KeyVersion) {
			kv.KeyID = primaryKey.ID
			kv.NativeID = "old-version-id"
		})
		testutils.CreateTestEntities(ctx, t, r, existingVersion)

		eventsBefore, err := countEvents(ctx, r, eventprocessor.JobTypeSystemKeyRotate.String())
		require.NoError(t, err)

		err = km.ExportedHandleNewKeyVersion(ctx, primaryKey, &keymanagement.GetKeyVersionsResponse{
			Versions: []keymanagement.KeyVersion{
				{
					ID:           "new-version-id",
					CreationTime: &rotationTime,
				},
			},
		})
		require.NoError(t, err)

		// Count events after
		eventsAfter, err := countEvents(ctx, r, eventprocessor.JobTypeSystemKeyRotate.String())
		require.NoError(t, err)

		// Should have created 2 new rotation events (one per system)
		assert.Equal(t, eventsBefore+2, eventsAfter,
			"Should create SYSTEM_KEY_ROTATE events for both connected systems")
	})

	t.Run("non-primary key rotation does NOT trigger events", func(t *testing.T) {
		rotationTime := time.Now().UTC()

		// Seed an existing version on the non-primary key so isNewKeyVersion detects a change.
		existingNonPrimaryVersion := testutils.NewKeyVersion(func(kv *model.KeyVersion) {
			kv.KeyID = nonPrimaryKey.ID
			kv.NativeID = "non-primary-old-version"
		})
		testutils.CreateTestEntities(ctx, t, r, existingNonPrimaryVersion)

		// Count events before
		eventsBefore, err := countEvents(ctx, r, eventprocessor.JobTypeSystemKeyRotate.String())
		require.NoError(t, err)

		// Trigger rotation for non-primary key
		err = km.ExportedHandleNewKeyVersion(ctx, nonPrimaryKey, &keymanagement.GetKeyVersionsResponse{
			Versions: []keymanagement.KeyVersion{
				{
					ID:           "non-primary-new-version",
					CreationTime: &rotationTime,
				},
			},
		})
		require.NoError(t, err)

		// Count events after
		eventsAfter, err := countEvents(ctx, r, eventprocessor.JobTypeSystemKeyRotate.String())
		require.NoError(t, err)

		// Should NOT have created any new rotation events
		assert.Equal(t, eventsBefore, eventsAfter,
			"Should NOT create SYSTEM_KEY_ROTATE events for non-primary keys")
	})

	t.Run("handles keys with no connected systems", func(t *testing.T) {
		// Create a new key config with no systems
		emptyKeyConfig := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {})
		testutils.CreateTestEntities(ctx, t, r, emptyKeyConfig)

		emptyKey := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = emptyKeyConfig.ID
			k.KeyType = cmkapi.KeyTypeHYOK
			k.Provider = testplugins.Name
			k.Region = testRegionUSEast1
			k.NativeID = new("empty-key-native-id")
			k.ManagementAccessData = hyokInfo
			k.IsPrimary = true
		})
		testutils.CreateTestEntities(ctx, t, r, emptyKey)

		rotationTime := time.Now().UTC()

		eventsBefore, err := countEvents(ctx, r, eventprocessor.JobTypeSystemKeyRotate.String())
		require.NoError(t, err)

		// Should not error even with no systems
		err = km.ExportedHandleNewKeyVersion(ctx, primaryKey, &keymanagement.GetKeyVersionsResponse{
			Versions: []keymanagement.KeyVersion{
				{
					ID:           "empty-key-new-version",
					CreationTime: &rotationTime,
				},
			},
		})
		require.NoError(t, err)

		eventsAfter, err := countEvents(ctx, r, eventprocessor.JobTypeSystemKeyRotate.String())
		require.NoError(t, err)

		// No new events created (no systems to notify)
		assert.Equal(t, eventsBefore, eventsAfter)
	})

	t.Run("rotation detection disabled by feature flag", func(t *testing.T) {
		kmNoRotate, rNoRotate, ctxNoRotate, keyConfigNoRotate, _ := setupKeyTestWithFlags(t,
			map[string]bool{"detect_hyok_rotation_" + strings.ToLower(testplugins.Name): false},
		)

		hyokInfoNoRotate, err := json.Marshal(testutils.ValidKeystoreAccountInfo)
		require.NoError(t, err)

		primaryKeyNoRotate := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfigNoRotate.ID
			k.KeyType = cmkapi.KeyTypeHYOK
			k.Algorithm = cmkapi.KeyAlgorithmAES256
			k.Provider = testplugins.Name
			k.Region = testRegionUSEast1
			k.NativeID = new("primary-key-no-rotate")
			k.ManagementAccessData = hyokInfoNoRotate
			k.IsPrimary = true
		})
		sysNoRotate := testutils.NewSystem(func(s *model.System) {
			s.KeyConfigurationID = &keyConfigNoRotate.ID
			s.Status = cmkapi.SystemStatusCONNECTED
		})
		testutils.CreateTestEntities(ctxNoRotate, t, rNoRotate, primaryKeyNoRotate, sysNoRotate)

		keyConfigNoRotate.PrimaryKeyID = &primaryKeyNoRotate.ID
		_, err = rNoRotate.Patch(ctxNoRotate, keyConfigNoRotate, *repo.NewQuery())
		require.NoError(t, err)

		rotationTime := time.Now().UTC()
		existingVersion := testutils.NewKeyVersion(func(kv *model.KeyVersion) {
			kv.KeyID = primaryKeyNoRotate.ID
			kv.NativeID = "flagged-version-id"
		})
		testutils.CreateTestEntities(ctxNoRotate, t, rNoRotate, existingVersion)

		eventsBefore, err := countEvents(ctxNoRotate, rNoRotate, eventprocessor.JobTypeSystemKeyRotate.String())
		require.NoError(t, err)

		err = kmNoRotate.ExportedHandleNewKeyVersion(ctxNoRotate, primaryKeyNoRotate, &keymanagement.GetKeyVersionsResponse{
			Versions: []keymanagement.KeyVersion{
				{ID: "flagged-version-id", CreationTime: &rotationTime},
			},
		})
		require.NoError(t, err)

		eventsAfter, err := countEvents(ctxNoRotate, rNoRotate, eventprocessor.JobTypeSystemKeyRotate.String())
		require.NoError(t, err)

		assert.Equal(t, eventsBefore, eventsAfter,
			"rotation detection disabled: no SYSTEM_KEY_ROTATE events should be created")
	})
}

// Helper function to count events of a specific type
func countEvents(ctx context.Context, r repo.Repo, eventType string) (int, error) {
	_, count, err := repo.ListAndCount(
		ctx, r,
		repo.Pagination{Skip: 0, Top: 1000, Count: true},
		model.Event{},
		repo.NewQuery().Where(repo.NewCompositeKeyGroup(
			repo.NewCompositeKey().Where("type", eventType),
		)),
	)
	if err != nil {
		return 0, err
	}
	return count, nil
}

// failingNTimesKeyManagement wraps TestKeyManagement and returns failErr for the
// first failCount calls to CreateKey, then delegates to the inner implementation.
type failingNTimesKeyManagement struct {
	inner     *testplugins.TestKeyManagement
	failCount int
	callCount int
	failErr   error
	getErr    error
}

var _ keymanagement.KeyManagement = (*failingNTimesKeyManagement)(nil)

var (
	errNonAuthTest          = errors.New("some other error")
	errMockAsyncUnavailable = errors.New("redis unavailable")
)

func (f *failingNTimesKeyManagement) ServiceInfo() api.Info {
	return f.inner.ServiceInfo()
}

func (f *failingNTimesKeyManagement) GetKey(ctx context.Context, req *keymanagement.GetKeyRequest) (*keymanagement.GetKeyResponse, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	return f.inner.GetKey(ctx, req)
}

func (f *failingNTimesKeyManagement) GetKeyVersions(ctx context.Context, req *keymanagement.GetKeyVersionsRequest) (*keymanagement.GetKeyVersionsResponse, error) {
	return f.inner.GetKeyVersions(ctx, req)
}

func (f *failingNTimesKeyManagement) CreateKey(ctx context.Context, req *keymanagement.CreateKeyRequest) (*keymanagement.CreateKeyResponse, error) {
	if f.callCount < f.failCount {
		f.callCount++
		return nil, f.failErr
	}
	return f.inner.CreateKey(ctx, req)
}

func (f *failingNTimesKeyManagement) DeleteKey(ctx context.Context, req *keymanagement.DeleteKeyRequest) (*keymanagement.DeleteKeyResponse, error) {
	return f.inner.DeleteKey(ctx, req)
}

func (f *failingNTimesKeyManagement) EnableKey(ctx context.Context, req *keymanagement.EnableKeyRequest) (*keymanagement.EnableKeyResponse, error) {
	return f.inner.EnableKey(ctx, req)
}

func (f *failingNTimesKeyManagement) DisableKey(ctx context.Context, req *keymanagement.DisableKeyRequest) (*keymanagement.DisableKeyResponse, error) {
	return f.inner.DisableKey(ctx, req)
}

func (f *failingNTimesKeyManagement) GetImportParameters(ctx context.Context, req *keymanagement.GetImportParametersRequest) (*keymanagement.GetImportParametersResponse, error) {
	return f.inner.GetImportParameters(ctx, req)
}

func (f *failingNTimesKeyManagement) ImportKeyMaterial(ctx context.Context, req *keymanagement.ImportKeyMaterialRequest) (*keymanagement.ImportKeyMaterialResponse, error) {
	return f.inner.ImportKeyMaterial(ctx, req)
}

func (f *failingNTimesKeyManagement) ValidateKey(ctx context.Context, req *keymanagement.ValidateKeyRequest) (*keymanagement.ValidateKeyResponse, error) {
	return f.inner.ValidateKey(ctx, req)
}

func (f *failingNTimesKeyManagement) ValidateKeyAccessData(ctx context.Context, req *keymanagement.ValidateKeyAccessDataRequest) (*keymanagement.ValidateKeyAccessDataResponse, error) {
	return f.inner.ValidateKeyAccessData(ctx, req)
}

func (f *failingNTimesKeyManagement) TransformCryptoAccessData(ctx context.Context, req *keymanagement.TransformCryptoAccessDataRequest) (*keymanagement.TransformCryptoAccessDataResponse, error) {
	return f.inner.TransformCryptoAccessData(ctx, req)
}

func (f *failingNTimesKeyManagement) ExtractKeyRegion(ctx context.Context, req *keymanagement.ExtractKeyRegionRequest) (*keymanagement.ExtractKeyRegionResponse, error) {
	return f.inner.ExtractKeyRegion(ctx, req)
}

func TestCreateManagedProviderKeyRetry(t *testing.T) {
	// Zero out the retry delays so the test runs in milliseconds, not minutes.
	original := *manager.CreateKeyRetryDelay
	*manager.CreateKeyRetryDelay = 0
	t.Cleanup(func() { *manager.CreateKeyRetryDelay = original })
	originalMax := *manager.CreateKeyMaxDelay
	*manager.CreateKeyMaxDelay = 0
	t.Cleanup(func() { *manager.CreateKeyMaxDelay = originalMax })

	// createPendingKey persists a BYOK key in PENDING_CREATION and seeds a provisioned keystore,
	// placing the system in the state the async worker operates on.
	createPendingKey := func(t *testing.T, r repo.Repo, ctx context.Context, keyConfigID uuid.UUID) *model.Key {
		t.Helper()
		seedDefaultKeystore(t, r, ctx)
		key := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfigID
			k.KeyType = constants.KeyTypeBYOK
			k.State = cmkapi.KeyStatePENDINGCREATION
			k.NativeID = nil
		})
		testutils.CreateTestEntities(ctx, t, r, key)
		return key
	}

	t.Run("succeeds on second attempt after one auth failure", func(t *testing.T) {
		plugin := &failingNTimesKeyManagement{
			inner:     testplugins.NewTestKeyManagement(true, true),
			failCount: 1,
			failErr:   keymanagement.ErrProviderAuthenticationFailed,
		}
		km, r, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, plugin))
		key := createPendingKey(t, r, ctx, keyConfig.ID)

		err := km.SyncPendingCreationKey(ctx, key.ID)

		require.NoError(t, err)
		assert.Equal(t, 1, plugin.callCount, "expected exactly one failure before success")

		dbKey := &model.Key{ID: key.ID}
		found, dbErr := r.First(ctx, dbKey, *repo.NewQuery())
		require.NoError(t, dbErr)
		require.True(t, found)
		assert.Equal(t, cmkapi.KeyStatePENDINGIMPORT, dbKey.State)
		assert.NotNil(t, dbKey.NativeID)
	})

	t.Run("fails after exhausting all retry attempts", func(t *testing.T) {
		// failCount=100 always fails — exceeds createKeyRetryAttempts (5).
		plugin := &failingNTimesKeyManagement{
			inner:     testplugins.NewTestKeyManagement(true, true),
			failCount: 100,
			failErr:   keymanagement.ErrProviderAuthenticationFailed,
		}
		km, r, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, plugin))
		key := createPendingKey(t, r, ctx, keyConfig.ID)

		err := km.SyncPendingCreationKey(ctx, key.ID)

		assert.Error(t, err)
		assert.ErrorIs(t, err, keymanagement.ErrProviderAuthenticationFailed)
	})

	t.Run("does not retry on non-auth error", func(t *testing.T) {
		plugin := &failingNTimesKeyManagement{
			inner:     testplugins.NewTestKeyManagement(true, true),
			failCount: 100, // would succeed on attempt 101 if retried
			failErr:   errNonAuthTest,
		}
		km, r, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, plugin))
		key := createPendingKey(t, r, ctx, keyConfig.ID)

		err := km.SyncPendingCreationKey(ctx, key.ID)

		assert.Error(t, err)
		assert.Equal(t, 1, plugin.callCount, "expected only one attempt for non-auth error")
	})
}

func TestCreateBYOKPendingCreation(t *testing.T) {
	t.Parallel()

	km, r, ctx, keyConfig, _ := SetupKeyTest(t)

	t.Run("BYOK key is always created in PENDING_CREATION", func(t *testing.T) {
		// Arrange
		key := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
			k.KeyType = constants.KeyTypeBYOK
		})

		// Act
		result, err := km.Create(ctx, key)

		// Assert
		require.NoError(t, err)
		require.NotNil(t, result)
		assert.Equal(t, cmkapi.KeyStatePENDINGCREATION, result.State)
		assert.Nil(t, result.NativeID, "NativeID must be nil until provider creation completes")

		// Verify persisted state
		dbKey := &model.Key{ID: result.ID}
		found, err := r.First(ctx, dbKey, *repo.NewQuery())
		require.NoError(t, err)
		require.True(t, found)
		assert.Equal(t, cmkapi.KeyStatePENDINGCREATION, dbKey.State)
	})

	t.Run("PENDING_CREATION BYOK key is not set as primary", func(t *testing.T) {
		// Arrange: create a fresh key config so this is the first key for it
		freshKeyConfig := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {})
		testutils.CreateTestEntities(ctx, t, r, freshKeyConfig)
		localCtx := testutils.InjectBusinessUserDataIntoContext(
			ctx, uuid.NewString(),
			[]string{freshKeyConfig.AdminGroup.IAMIdentifier, keyConfig.AdminGroup.IAMIdentifier},
		)

		key := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = freshKeyConfig.ID
			k.KeyType = constants.KeyTypeBYOK
		})

		// Act
		result, err := km.Create(localCtx, key)

		// Assert
		require.NoError(t, err)
		require.NotNil(t, result)
		assert.Equal(t, cmkapi.KeyStatePENDINGCREATION, result.State)

		// The key config should have no primary key since PENDING_CREATION keys skip that step
		kc := &model.KeyConfiguration{ID: freshKeyConfig.ID}
		found, err := r.First(localCtx, kc, *repo.NewQuery())
		require.NoError(t, err)
		require.True(t, found)
		assert.Nil(t, kc.PrimaryKeyID, "PENDING_CREATION key must not become primary")
	})

	t.Run("BYOK key goes to PENDING_CREATION even when provisioning is already complete", func(t *testing.T) {
		// Arrange: seed a provisioned keystore. Under the old code this would have triggered
		// synchronous provider key creation; under the new code it still goes to PENDING_CREATION.
		seedDefaultKeystore(t, r, ctx)

		key := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
			k.KeyType = constants.KeyTypeBYOK
		})

		// Act
		result, err := km.Create(ctx, key)

		// Assert
		require.NoError(t, err)
		require.NotNil(t, result)
		assert.Equal(t, cmkapi.KeyStatePENDINGCREATION, result.State)
		assert.Nil(t, result.NativeID, "NativeID must be nil until async worker creates the provider key")

		dbKey := &model.Key{ID: result.ID}
		found, err := r.First(ctx, dbKey, *repo.NewQuery())
		require.NoError(t, err)
		require.True(t, found)
		assert.Equal(t, cmkapi.KeyStatePENDINGCREATION, dbKey.State)
	})
}

func TestUpdateKeyPendingCreationGuard(t *testing.T) {
	t.Parallel()

	provider := testplugins.NewTestKeyManagement(true, true)
	km, r, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, provider))

	t.Run("enable/disable rejected when key is in PENDING_CREATION state", func(t *testing.T) {
		// Arrange: store a BYOK key directly in PENDING_CREATION state
		key := createTestBYOKKey(t, r, ctx, keyConfig.ID, cmkapi.KeyStatePENDINGCREATION, provider)

		// Act: try to enable
		_, err := km.UpdateKey(ctx, key.ID, cmkapi.KeyPatch{Enabled: new(true)})

		// Assert
		assert.ErrorIs(t, err, manager.ErrKeyInPendingState)
	})

	t.Run("enable/disable rejected when disabling PENDING_CREATION key", func(t *testing.T) {
		// Arrange
		key := createTestBYOKKey(t, r, ctx, keyConfig.ID, cmkapi.KeyStatePENDINGCREATION, provider)

		// Act: try to disable
		_, err := km.UpdateKey(ctx, key.ID, cmkapi.KeyPatch{Enabled: new(false)})

		// Assert
		assert.ErrorIs(t, err, manager.ErrKeyInPendingState)
	})

	t.Run("name update allowed on PENDING_CREATION key", func(t *testing.T) {
		// Arrange
		key := createTestBYOKKey(t, r, ctx, keyConfig.ID, cmkapi.KeyStatePENDINGCREATION, provider)
		newName := uuid.NewString()

		// Act: name update does not involve Enabled field — should succeed
		result, err := km.UpdateKey(ctx, key.ID, cmkapi.KeyPatch{Name: new(newName)})

		// Assert
		require.NoError(t, err)
		assert.Equal(t, newName, result.Name)
	})
}

func TestSyncPendingCreationKey(t *testing.T) {
	// Override the timeout to 0 so keys are immediately considered timed out
	// when that specific sub-test needs it.

	t.Run("transitions key to PENDING_IMPORT when provisioning succeeds", func(t *testing.T) {
		km, r, ctx, keyConfig, _ := SetupKeyTest(t)

		// Arrange: persist a PENDING_CREATION key directly (bypassing Create)
		key := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
			k.KeyType = constants.KeyTypeBYOK
			k.State = cmkapi.KeyStatePENDINGCREATION
		})
		testutils.CreateTestEntities(ctx, t, r, key)

		// Arrange: store a provisioned keystore config so GetOrInitProvider succeeds
		seedDefaultKeystore(t, r, ctx)

		// Act
		syncErr := km.SyncPendingCreationKey(ctx, key.ID)

		// Assert
		require.NoError(t, syncErr)
		dbKey := &model.Key{ID: key.ID}
		found, err := r.First(ctx, dbKey, *repo.NewQuery())
		require.NoError(t, err)
		require.True(t, found)
		assert.Equal(t, cmkapi.KeyStatePENDINGIMPORT, dbKey.State,
			"key should transition to PENDING_IMPORT after successful provisioning")
		assert.NotNil(t, dbKey.NativeID, "NativeID should be set after provider key creation")
	})

	t.Run("transitions key to ERROR on timeout", func(t *testing.T) {
		// Override timeout to near-zero for this test
		original := *manager.PendingCreationTimeout
		*manager.PendingCreationTimeout = time.Nanosecond
		t.Cleanup(func() { *manager.PendingCreationTimeout = original })

		km, r, ctx, keyConfig, _ := SetupKeyTest(t)

		// Arrange: persist a PENDING_CREATION key
		key := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
			k.KeyType = constants.KeyTypeBYOK
			k.State = cmkapi.KeyStatePENDINGCREATION
		})
		testutils.CreateTestEntities(ctx, t, r, key)

		// Act: a tiny sleep to ensure the key's CreatedAt is older than 1ns
		time.Sleep(time.Millisecond)
		syncErr := km.SyncPendingCreationKey(ctx, key.ID)

		// Assert
		require.NoError(t, syncErr)
		dbKey := &model.Key{ID: key.ID}
		found, err := r.First(ctx, dbKey, *repo.NewQuery())
		require.NoError(t, err)
		require.True(t, found)
		assert.Equal(t, cmkapi.KeyStateERROR, dbKey.State,
			"key should transition to ERROR after timeout")
	})

	t.Run("transitions key to ERROR when keystore pool is drained", func(t *testing.T) {
		km, r, ctx, keyConfig, ks := SetupKeyTest(t)

		// Drain the keystore pool by deleting the pool entry seeded by SetupKeyTest.
		// With no pool entries and no stored DEFAULT_KEYSTORE config, GetOrInitProvider returns
		// ErrPoolIsDrained — which is non-recoverable, so the key should transition to ERROR.
		ck := repo.NewCompositeKey().Where(repo.IDField, ks.ID)
		_, err := r.Delete(ctx, &model.Keystore{}, *repo.NewQuery().Where(repo.NewCompositeKeyGroup(ck)))
		require.NoError(t, err)

		key := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
			k.KeyType = constants.KeyTypeBYOK
			k.State = cmkapi.KeyStatePENDINGCREATION
		})
		testutils.CreateTestEntities(ctx, t, r, key)

		// Act
		syncErr := km.SyncPendingCreationKey(ctx, key.ID)

		// Assert: no error returned (non-retryable errors are handled internally)
		require.NoError(t, syncErr)
		dbKey := &model.Key{ID: key.ID}
		found, err := r.First(ctx, dbKey, *repo.NewQuery())
		require.NoError(t, err)
		require.True(t, found)
		assert.Equal(t, cmkapi.KeyStateERROR, dbKey.State,
			"key should transition to ERROR when the keystore pool is drained,_,_,_")
		assert.NotNil(t, dbKey.ErrorDetail, "error detail should be populated")
	})

	t.Run("recovers key when CreateKey returns AlreadyExists", func(t *testing.T) {
		// Arrange: a plugin whose CreateKey returns AlreadyExists (prior partial run),
		// but whose GetKey returns the pre-existing key's NativeID.
		provider := testplugins.NewTestKeyManagement(false, true)
		keyProvider, err := provider.CreateKey(t.Context(), &keymanagement.CreateKeyRequest{
			KeyType: keymanagement.BYOK,
		})
		assert.NoError(t, err)

		alreadyExistsPlugin := &alreadyExistsKeyManagement{
			TestKeyManagement: provider,
			nativeID:          keyProvider.KeyID,
		}
		km, r, ctx, keyConfig, _ := SetupKeyTest(t,
			testplugins.WithKeyManagement(testplugins.Name, alreadyExistsPlugin),
		)

		key := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
			k.KeyType = constants.KeyTypeBYOK
			k.State = cmkapi.KeyStatePENDINGCREATION
			k.NativeID = &keyProvider.KeyID
		})
		testutils.CreateTestEntities(ctx, t, r, key)

		seedDefaultKeystore(t, r, ctx)

		// Act
		syncErr := km.SyncPendingCreationKey(ctx, key.ID)

		// Assert
		require.NoError(t, syncErr)
		dbKey := &model.Key{ID: key.ID}
		found, err := r.First(ctx, dbKey, *repo.NewQuery())
		require.NoError(t, err)
		require.True(t, found)
		assert.Equal(t, cmkapi.KeyStatePENDINGIMPORT, dbKey.State,
			"key should transition to PENDING_IMPORT after AlreadyExists recovery")
		require.NotNil(t, dbKey.NativeID,
			"NativeID should be set after recovering from AlreadyExists")
		assert.Equal(t, keyProvider.KeyID, *dbKey.NativeID,
			"NativeID should match the pre-existing key in the provider")
	})

	t.Run("maps keystore UNKNOWN to ERROR for BYOK", func(t *testing.T) {
		provider := testplugins.NewTestKeyManagement(false, true)
		providerKey, err := provider.CreateKey(t.Context(), &keymanagement.CreateKeyRequest{
			KeyType: keymanagement.BYOK,
		})
		require.NoError(t, err)
		provider.KeyStore[providerKey.KeyID].Status = "UNKNOWN"
		plugin := &alreadyExistsKeyManagement{TestKeyManagement: provider, nativeID: providerKey.KeyID}
		km, r, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, plugin))
		key := testutils.NewKey(func(key *model.Key) {
			key.KeyConfigurationID = keyConfig.ID
			key.KeyType = cmkapi.KeyTypeBYOK
			key.State = cmkapi.KeyStatePENDINGCREATION
			key.NativeID = nil
		})
		testutils.CreateTestEntities(ctx, t, r, key)
		seedDefaultKeystore(t, r, ctx)

		response, err := plugin.GetKey(ctx, &keymanagement.GetKeyRequest{})
		require.NoError(t, err)
		require.Equal(t, "UNKNOWN", response.Status)
		require.NoError(t, km.SyncPendingCreationKey(ctx, key.ID))

		stored := &model.Key{ID: key.ID}
		found, err := r.First(ctx, stored, *repo.NewQuery())
		require.NoError(t, err)
		require.True(t, found)
		assert.Equal(t, cmkapi.KeyStateERROR, stored.State)
		require.NotNil(t, stored.NativeID)
		assert.Equal(t, providerKey.KeyID, *stored.NativeID)
	})
}

// alreadyExistsKeyManagement wraps TestKeyManagement so CreateKey always returns
// a gRPC AlreadyExists error, while GetKey uses the pre-existing nativeID.
type alreadyExistsKeyManagement struct {
	*testplugins.TestKeyManagement

	nativeID string
}

func (m *alreadyExistsKeyManagement) CreateKey(
	_ context.Context,
	_ *keymanagement.CreateKeyRequest,
) (*keymanagement.CreateKeyResponse, error) {
	return nil, grpcstatus.Error(codes.AlreadyExists, "resource already exists")
}

func (m *alreadyExistsKeyManagement) GetKey(
	ctx context.Context,
	req *keymanagement.GetKeyRequest,
) (*keymanagement.GetKeyResponse, error) {
	// Redirect to the pre-existing key so GetKey succeeds for recovery.
	req.Parameters.KeyID = m.nativeID
	resp, err := m.TestKeyManagement.GetKey(ctx, req)
	if err != nil {
		return nil, err
	}
	// Ensure KeyID is set so recoverExistingProviderKey can assign the NativeID.
	resp.KeyID = m.nativeID
	return resp, nil
}

func TestSyncPendingCreationKeyEdgeCases(t *testing.T) {
	t.Parallel()

	t.Run("skips sync when key no longer exists", func(t *testing.T) {
		km, _, ctx, _, _ := SetupKeyTest(t)

		// Use a UUID that was never persisted — simulates key deleted between enqueue and processing.
		err := km.SyncPendingCreationKey(ctx, uuid.New())

		require.NoError(t, err, "deleted key should be silently skipped")
	})

	t.Run("skips sync when key is not in PENDING_CREATION state", func(t *testing.T) {
		provider := testplugins.NewTestKeyManagement(true, true)
		km, r, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, provider))

		// Seed an ENABLED key directly (e.g. already transitioned before the task ran).
		key := createTestBYOKKey(t, r, ctx, keyConfig.ID, cmkapi.KeyStateENABLED, provider)

		err := km.SyncPendingCreationKey(ctx, key.ID)

		require.NoError(t, err, "non-PENDING_CREATION key should be a no-op")
	})
}

func TestEnqueuePendingStateSync(t *testing.T) {
	t.Parallel()

	t.Run("enqueues task successfully when async client is set", func(t *testing.T) {
		mockClient := &async.MockClient{}
		provider := testplugins.NewTestKeyManagement(true, true)
		km, r, ctx, keyConfig := SetupKeyTestWithAsyncClient(t, mockClient, testplugins.WithKeyManagement(testplugins.Name, provider))

		key := createTestBYOKKey(t, r, ctx, keyConfig.ID, cmkapi.KeyStatePENDINGCREATION, provider)

		// Create via the manager: async client is set → should enqueue
		// We seed the keystore so provisioning is NOT needed, meaning Create won't enqueue.
		// Instead call Create without default keystore to trigger PENDING_CREATION path.
		newKey := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
			k.KeyType = constants.KeyTypeBYOK
		})
		// Create triggers PENDING_CREATION and enqueues a sync task.
		_, err := km.Create(ctx, newKey)
		require.NoError(t, err)

		_ = key // used to keep createTestBYOKKey reference
		assert.Equal(t, 1, mockClient.EnqueueCallCount, "one task should be enqueued")
		assert.Equal(t, config.TypePendingStateSync, mockClient.LastTask.Type())
	})

	t.Run("logs error and continues when enqueue fails", func(t *testing.T) {
		mockClient := &async.MockClient{Error: errMockAsyncUnavailable}
		km, _, ctx, keyConfig := SetupKeyTestWithAsyncClient(t, mockClient)

		newKey := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
			k.KeyType = constants.KeyTypeBYOK
		})
		// Even with enqueue failure, Create should succeed (enqueue errors are non-fatal).
		_, err := km.Create(ctx, newKey)
		require.NoError(t, err)

		assert.Equal(t, 1, mockClient.EnqueueCallCount, "enqueue was attempted")
	})

	t.Run("skips enqueue when async client is nil", func(t *testing.T) {
		km, _, ctx, keyConfig := SetupKeyTestWithAsyncClient(t, nil)
		km.SetAsyncClient(nil)

		key := testutils.NewKey(func(k *model.Key) {
			k.ID = uuid.New()
			k.KeyConfigurationID = keyConfig.ID
			k.KeyType = constants.KeyTypeBYOK
		})

		km.EnqueuePendingStateSync(ctx, key)
	})
}

// SetupKeyTestWithAsyncClient sets up a KeyManager with a real async client mock for testing
// enqueuePendingStateSync paths.
func SetupKeyTestWithAsyncClient(
	t *testing.T,
	asyncClient async.Client,
	opts ...testplugins.RegistryOption,
) (*manager.KeyManager, repo.Repo, context.Context, *model.KeyConfiguration) {
	t.Helper()

	db, tenants, dbConf := testutils.NewTestDB(t, testutils.TestDBConfig{
		CreateDatabase: true,
		WithOrbital:    true,
	})
	tenant := tenants[0]
	ctx := testutils.CreateCtxWithTenant(tenant)
	r := sql.NewRepository(db)

	svcRegistry := testutils.NewTestPlugins(opts...)
	cryptoCerts := []config.CryptoCert{
		{
			Name: "crypto-1",
			Subject: config.CryptoCertSubject{
				Locality:           []string{"Berlin"},
				OrganizationalUnit: []string{"OU1"},
				Organization:       []string{"TestOrg"},
				Country:            []string{"DE"},
				CommonNamePrefix:   "test_",
			},
			RootCA: "https://example.com/root.crt",
		},
	}
	cryptoCertsBytes, err := yaml.Marshal(cryptoCerts)
	require.NoError(t, err)

	cfg := &config.Config{
		Database: dbConf,
		Certificates: config.Certificates{
			ValidityDays: config.MinCertificateValidityDays,
		},
		CryptoLayer: config.CryptoLayer{
			CertX509Trusts: commoncfg.SourceRef{
				Source: commoncfg.EmbeddedSourceValue,
				Value:  string(cryptoCertsBytes),
			},
		},
	}
	// Feature flags must be enabled for the injected flag values to be evaluated;
	// otherwise the manager falls back to legacy behaviour (HYOK ungated, BYOK via feature gate).
	cfg.FeatureFlags.Enabled = true

	cmkAuditor := &auditor.Auditor{}
	eventFactory, err := eventprocessor.NewEventFactory(ctx, cfg, r)
	require.NoError(t, err)

	certManager := manager.NewCertificateManager(ctx, r, svcRegistry, cfg)
	flagManager := newTestFlags(cfg, svcRegistry, map[string]bool{
		"enable_byok_" + strings.ToLower(testplugins.Name):          true,
		"enable_hyok_" + strings.ToLower(testplugins.Name):          true,
		"detect_hyok_rotation_" + strings.ToLower(testplugins.Name): true,
	})
	tenantConfigManager := manager.NewTenantConfigManager(r, svcRegistry, cfg, certManager, flagManager, nil)
	userManager := manager.NewUserManager(r, cmkAuditor)
	tagManager := manager.NewTagManager(r)
	keyConfigManager := manager.NewKeyConfigManager(r, certManager, userManager, tagManager, cmkAuditor, eventFactory, cfg, nil)

	km := manager.NewKeyManager(
		r,
		svcRegistry,
		tenantConfigManager,
		keyConfigManager,
		userManager,
		certManager,
		eventFactory,
		cmkAuditor,
		asyncClient,
		nil,
		flagManager,
	)

	keyConfig := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {})
	tenantDefaultCert := testutils.NewCertificate(func(_ *model.Certificate) {})

	testutils.CreateTestEntities(
		ctx,
		t,
		r,
		keyConfig,
		tenantDefaultCert,
		testutils.NewCertificate(func(c *model.Certificate) {
			c.Purpose = model.CertificatePurposeRoleManagement
			c.CommonName = testutils.TestDefaultKeystoreCommonName
		}),
		testutils.NewCertificate(func(c *model.Certificate) {
			c.Purpose = model.CertificatePurposeKeyManagement
			c.CommonName = testutils.TestDefaultKeystoreCommonName + "-key-mgmt"
		}),
		testutils.NewKeystore(func(_ *model.Keystore) {}),
	)

	ctx = testutils.InjectBusinessUserDataIntoContext(ctx, uuid.NewString(), []string{keyConfig.AdminGroup.IAMIdentifier})

	return km, r, ctx, keyConfig
}

// newHYOKPlugin returns a TestKeyManagement pre-seeded with the NativeID used by
// createTestHYOKKeyDirect ("mock-key/11111111"), so GetKey calls succeed in tests
// that need the key to be resolvable from the provider.
func newHYOKPlugin() *testplugins.TestKeyManagement {
	p := testplugins.NewTestKeyManagement(true, true)
	p.KeyStore["mock-key/11111111"] = &testplugins.KeyRecord{
		KeyID:       "mock-key/11111111",
		Status:      testplugins.EnabledKeyStatus,
		PKeyVersion: "version0",
	}
	return p
}

// createTestHYOKKeyDirect persists a HYOK key directly in the given state,
// bypassing the manager's Create flow. Used for PENDING_REGISTRATION sync tests.
func createTestHYOKKeyDirect(t *testing.T, r repo.Repo, ctx context.Context, keyConfigID uuid.UUID, state cmkapi.KeyState) *model.Key {
	t.Helper()
	hyokInfo, err := json.Marshal(testutils.ValidKeystoreAccountInfo)
	require.NoError(t, err)

	cryptoAccessData := model.KeyAccessData{
		"crypto-1": {
			CertificateSubject: new("CN=test_tenant0,OU=OU1/OU2,O=TestOrg,L=Berlin,C=DE"),
			AdditionalProperties: map[string]any{
				"someKey": "someValue",
			},
		},
	}
	cryptoBytes, err := json.Marshal(cryptoAccessData)
	require.NoError(t, err)

	key := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfigID
		k.KeyType = cmkapi.KeyTypeHYOK
		k.State = state
		k.NativeID = new("mock-key/11111111")
		k.ManagementAccessData = hyokInfo
		k.Provider = providerTest
		k.CryptoAccessData = cryptoBytes
	})
	testutils.CreateTestEntities(ctx, t, r, key)
	return key
}

func TestCreateHYOKPendingRegistration(t *testing.T) {
	t.Parallel()

	t.Run("HYOK key is created in PENDING_REGISTRATION when GetKey returns auth error", func(t *testing.T) {
		// Use invalid credentials to trigger ErrProviderAuthenticationFailed on GetKey.
		invalidInfo, err := json.Marshal(map[string]string{"AccountID": "bad", "UserID": "bad"})
		require.NoError(t, err)
		cryptoAccessData := model.KeyAccessData{"crypto-1": {AdditionalProperties: map[string]any{"someKey": "someValue"}}}
		cryptoBytes, err := json.Marshal(cryptoAccessData)
		require.NoError(t, err)

		km, r, ctx, keyConfig, _ := SetupKeyTest(t)
		seedDefaultKeystore(t, r, ctx)

		key := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
			k.KeyType = cmkapi.KeyTypeHYOK
			k.NativeID = new("mock-key/11111111")
			k.ManagementAccessData = invalidInfo
			k.Provider = providerTest
			k.CryptoAccessData = cryptoBytes
		})

		result, err := km.Create(ctx, key)

		require.NoError(t, err)
		require.NotNil(t, result)
		assert.Equal(t, cmkapi.KeyStatePENDINGREGISTRATION, result.State)

		dbKey := &model.Key{ID: result.ID}
		found, dbErr := r.First(ctx, dbKey, *repo.NewQuery())
		require.NoError(t, dbErr)
		require.True(t, found)
		assert.Equal(t, cmkapi.KeyStatePENDINGREGISTRATION, dbKey.State)
		assert.Equal(t, cmkapi.KeyAlgorithmAES256, dbKey.Algorithm, "PENDING_REGISTRATION key must have algorithm set")
	})

	t.Run("PENDING_REGISTRATION HYOK key is not set as primary", func(t *testing.T) {
		invalidInfo, err := json.Marshal(map[string]string{"AccountID": "bad", "UserID": "bad"})
		require.NoError(t, err)
		cryptoAccessData := model.KeyAccessData{"crypto-1": {AdditionalProperties: map[string]any{"someKey": "someValue"}}}
		cryptoBytes, err := json.Marshal(cryptoAccessData)
		require.NoError(t, err)

		km, r, ctx, keyConfig, _ := SetupKeyTest(t)
		seedDefaultKeystore(t, r, ctx)

		freshKeyConfig := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {})
		testutils.CreateTestEntities(ctx, t, r, freshKeyConfig)
		localCtx := testutils.InjectBusinessUserDataIntoContext(
			ctx, uuid.NewString(),
			[]string{freshKeyConfig.AdminGroup.IAMIdentifier, keyConfig.AdminGroup.IAMIdentifier},
		)

		key := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = freshKeyConfig.ID
			k.KeyType = cmkapi.KeyTypeHYOK
			k.NativeID = new("mock-key/11111111")
			k.ManagementAccessData = invalidInfo
			k.Provider = providerTest
			k.CryptoAccessData = cryptoBytes
		})

		result, err := km.Create(localCtx, key)

		require.NoError(t, err)
		require.NotNil(t, result)
		assert.Equal(t, cmkapi.KeyStatePENDINGREGISTRATION, result.State)

		kc := &model.KeyConfiguration{ID: freshKeyConfig.ID}
		found, dbErr := r.First(localCtx, kc, *repo.NewQuery())
		require.NoError(t, dbErr)
		require.True(t, found)
		assert.Nil(t, kc.PrimaryKeyID, "PENDING_REGISTRATION key must not become primary")
	})

	t.Run("HYOK key creation rejects synchronously when key is not in ENABLED state", func(t *testing.T) {
		// Plugin returns DISABLED for this key — static validation, not auth error.
		disabledPlugin := testplugins.NewTestKeyManagement(true, false)
		disabledPlugin.KeyStore["mock-key/disabled-key"] = &testplugins.KeyRecord{
			KeyID:  "mock-key/disabled-key",
			Status: testplugins.DisabledKeyStatus,
		}

		km, r, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, disabledPlugin))
		seedDefaultKeystore(t, r, ctx)

		hyokInfo, err := json.Marshal(testutils.ValidKeystoreAccountInfo)
		require.NoError(t, err)
		cryptoAccessData := model.KeyAccessData{"crypto-1": {AdditionalProperties: map[string]any{"someKey": "someValue"}}}
		cryptoBytes, err := json.Marshal(cryptoAccessData)
		require.NoError(t, err)

		key := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
			k.KeyType = cmkapi.KeyTypeHYOK
			k.NativeID = new("mock-key/disabled-key")
			k.ManagementAccessData = hyokInfo
			k.Provider = providerTest
			k.CryptoAccessData = cryptoBytes
		})

		result, err := km.Create(ctx, key)

		assert.Error(t, err)
		assert.Nil(t, result)
		assert.ErrorIs(t, err, manager.ErrInvalidKeyState, "disabled key must be rejected synchronously")
	})

	t.Run("rejects when provider key is in PENDING_IMPORT state", func(t *testing.T) {
		pendingPlugin := testplugins.NewTestKeyManagement(true, false)
		pendingPlugin.KeyStore["mock-key/pending-import-key"] = &testplugins.KeyRecord{
			KeyID:  "mock-key/pending-import-key",
			Status: testplugins.PendingImportKeyStatus,
		}

		km, r, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, pendingPlugin))
		seedDefaultKeystore(t, r, ctx)

		hyokInfo, err := json.Marshal(testutils.ValidKeystoreAccountInfo)
		require.NoError(t, err)
		cryptoAccessData := model.KeyAccessData{"crypto-1": {AdditionalProperties: map[string]any{"someKey": "someValue"}}}
		cryptoBytes, err := json.Marshal(cryptoAccessData)
		require.NoError(t, err)

		key := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
			k.KeyType = cmkapi.KeyTypeHYOK
			k.NativeID = new("mock-key/pending-import-key")
			k.ManagementAccessData = hyokInfo
			k.Provider = providerTest
			k.CryptoAccessData = cryptoBytes
		})

		result, err := km.Create(ctx, key)

		assert.Error(t, err)
		assert.Nil(t, result)
		assert.ErrorIs(t, err, manager.ErrInvalidKeyState)
	})
}

func TestCreateHYOKPendingRegistration_KeyLimitEnforced(t *testing.T) {
	t.Parallel()

	// Build a KeyManager with a key limit of 1 wired through the KeyConfigManager.
	invalidInfo, err := json.Marshal(map[string]string{"AccountID": "bad", "UserID": "bad"})
	require.NoError(t, err)
	cryptoAccessData := model.KeyAccessData{"crypto-1": {AdditionalProperties: map[string]any{"someKey": "someValue"}}}
	cryptoBytes, err := json.Marshal(cryptoAccessData)
	require.NoError(t, err)

	db, tenants, dbConf := testutils.NewTestDB(t, testutils.TestDBConfig{
		CreateDatabase: true,
		WithOrbital:    true,
	})
	tenant := tenants[0]
	ctx := testutils.CreateCtxWithTenant(tenant)
	r := sql.NewRepository(db)

	svcRegistry := testutils.NewTestPlugins()
	cryptoCertsBytes, marshalErr := yaml.Marshal([]config.CryptoCert{{
		Name:   "crypto-1",
		RootCA: "https://example.com/root.crt",
		Subject: config.CryptoCertSubject{
			CommonNamePrefix: "test_",
			Country:          []string{"DE"},
			Organization:     []string{"TestOrg"},
		},
	}})
	require.NoError(t, marshalErr)

	cfg := &config.Config{
		Database: dbConf,
		Certificates: config.Certificates{
			ValidityDays: config.MinCertificateValidityDays,
		},
		CryptoLayer: config.CryptoLayer{
			CertX509Trusts: commoncfg.SourceRef{
				Source: commoncfg.EmbeddedSourceValue,
				Value:  string(cryptoCertsBytes),
			},
		},
		Tenant: config.Tenant{KeyLimit: 1},
	}
	cfg.FeatureFlags.Enabled = true

	cmkAuditor := &auditor.Auditor{}
	eventFactory, factoryErr := eventprocessor.NewEventFactory(ctx, cfg, r)
	require.NoError(t, factoryErr)

	certManager := manager.NewCertificateManager(ctx, r, svcRegistry, cfg)
	flagManager := newTestFlags(cfg, svcRegistry, map[string]bool{
		"enable_hyok_" + strings.ToLower(testplugins.Name): true,
	})
	tenantConfigManager := manager.NewTenantConfigManager(r, svcRegistry, cfg, certManager, flagManager, nil)
	userManager := manager.NewUserManager(r, cmkAuditor)
	tagManager := manager.NewTagManager(r)
	keyConfigManager := manager.NewKeyConfigManager(r, certManager, userManager, tagManager, cmkAuditor, eventFactory, cfg, tenantConfigManager)

	km := manager.NewKeyManager(
		r,
		svcRegistry,
		tenantConfigManager,
		keyConfigManager,
		userManager,
		certManager,
		eventFactory,
		cmkAuditor,
		nil,
		nil,
		flagManager,
	)

	keyConfig := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {})
	tenantDefaultCert := testutils.NewCertificate(func(_ *model.Certificate) {})
	testutils.CreateTestEntities(ctx, t, r, keyConfig, tenantDefaultCert)
	ctx = testutils.InjectBusinessUserDataIntoContext(ctx, uuid.NewString(), []string{keyConfig.AdminGroup.IAMIdentifier})

	makeHYOKKey := func(name string) *model.Key {
		return testutils.NewKey(func(k *model.Key) {
			k.Name = name
			k.KeyConfigurationID = keyConfig.ID
			k.KeyType = cmkapi.KeyTypeHYOK
			k.NativeID = new("mock-key/11111111")
			k.ManagementAccessData = invalidInfo
			k.Provider = testplugins.Name
			k.CryptoAccessData = cryptoBytes
		})
	}

	// First PENDING_REGISTRATION key creation should succeed.
	result, err := km.Create(ctx, makeHYOKKey("hyok-one"))
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, cmkapi.KeyStatePENDINGREGISTRATION, result.State)

	// Second must be rejected because the limit (1) is reached.
	_, err = km.Create(ctx, makeHYOKKey("hyok-two"))
	assert.ErrorIs(t, err, manager.ErrKeyLimitExceeded)
}

func TestUpdateKeyPendingRegistrationGuard(t *testing.T) {
	t.Parallel()

	km, r, ctx, keyConfig, _ := SetupKeyTest(t)

	t.Run("enable/disable rejected when key is in PENDING_REGISTRATION state", func(t *testing.T) {
		key := createTestHYOKKeyDirect(t, r, ctx, keyConfig.ID, cmkapi.KeyStatePENDINGREGISTRATION)

		_, err := km.UpdateKey(ctx, key.ID, cmkapi.KeyPatch{Enabled: new(true)})

		assert.ErrorIs(t, err, manager.ErrKeyInPendingState)
	})

	t.Run("name update allowed on PENDING_REGISTRATION key", func(t *testing.T) {
		key := createTestHYOKKeyDirect(t, r, ctx, keyConfig.ID, cmkapi.KeyStatePENDINGREGISTRATION)
		newName := uuid.NewString()

		result, err := km.UpdateKey(ctx, key.ID, cmkapi.KeyPatch{Name: new(newName)})

		require.NoError(t, err)
		assert.Equal(t, newName, result.Name)
	})

	t.Run("management role update allowed on HYOK + PENDING_REGISTRATION", func(t *testing.T) {
		key := createTestHYOKKeyDirect(t, r, ctx, keyConfig.ID, cmkapi.KeyStatePENDINGREGISTRATION)

		_, err := km.UpdateKey(ctx, key.ID, cmkapi.KeyPatch{
			AccessDetails: &cmkapi.KeyAccessDetails{
				Management: &cmkapi.KeyAccessDetailsRegion{
					AdditionalProperties: map[string]any{
						"AccountID": testutils.ValidKeystoreAccountInfo["AccountID"],
						"UserID":    testutils.ValidKeystoreAccountInfo["UserID"],
					},
				},
			},
		})

		require.NoError(t, err)
	})

	t.Run("management role update blocked on HYOK + ENABLED", func(t *testing.T) {
		key := createTestHYOKKeyDirect(t, r, ctx, keyConfig.ID, cmkapi.KeyStateENABLED)

		_, err := km.UpdateKey(ctx, key.ID, cmkapi.KeyPatch{
			AccessDetails: &cmkapi.KeyAccessDetails{
				Management: &cmkapi.KeyAccessDetailsRegion{
					AdditionalProperties: map[string]any{"AccountID": "new-account"},
				},
			},
		})

		assert.ErrorIs(t, err, manager.ErrManagementDetailsUpdate)
	})

	t.Run("crypto role update allowed on HYOK + PENDING_REGISTRATION", func(t *testing.T) {
		key := createTestHYOKKeyDirect(t, r, ctx, keyConfig.ID, cmkapi.KeyStatePENDINGREGISTRATION)

		result, err := km.UpdateKey(ctx, key.ID, cmkapi.KeyPatch{
			AccessDetails: &cmkapi.KeyAccessDetails{
				Crypto: &map[string]cmkapi.KeyAccessDetailsRegion{
					"crypto-1": {
						AdditionalProperties: map[string]any{"someKey": "updatedValue"},
					},
				},
			},
		})

		require.NoError(t, err)
		cryptoData := result.GetCryptoAccessData()
		val, ok := cryptoData["crypto-1"].Get("someKey")
		assert.True(t, ok)
		assert.Equal(t, "updatedValue", val)
	})
}

func TestSyncPendingRegistrationKey(t *testing.T) {
	t.Run("transitions key to ENABLED when auth succeeds and key is enabled in keystore", func(t *testing.T) {
		plugin := newHYOKPlugin()
		km, r, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, plugin))

		key := createTestHYOKKeyDirect(t, r, ctx, keyConfig.ID, cmkapi.KeyStatePENDINGREGISTRATION)

		// Simulate a prior failed retry that wrote error_detail.
		errDetail := km.UpdatePendingKeyErrorDetail(ctx, key, "REGISTRATION_AUTH_FAILED", "CANNOT_ASSUME_ROLE",
			"Authentication to the external keystore failed; the key will retry automatically.")
		require.NoError(t, errDetail)

		syncErr := km.SyncPendingRegistrationKey(ctx, key.ID)

		require.NoError(t, syncErr)
		dbKey := &model.Key{ID: key.ID}
		found, err := r.First(ctx, dbKey, *repo.NewQuery())
		require.NoError(t, err)
		require.True(t, found)
		assert.Equal(t, cmkapi.KeyStateENABLED, dbKey.State,
			"key should transition to ENABLED when auth succeeds")
		assert.Nil(t, dbKey.ErrorDetail, "error_detail must be cleared on successful registration")
	})

	t.Run("transitions key to ERROR when key not found in keystore", func(t *testing.T) {
		km, r, ctx, keyConfig, _ := SetupKeyTest(t)

		hyokInfo, err := json.Marshal(testutils.ValidKeystoreAccountInfo)
		require.NoError(t, err)
		cryptoAccessData := model.KeyAccessData{"crypto-1": {AdditionalProperties: map[string]any{"someKey": "someValue"}}}
		cryptoBytes, err := json.Marshal(cryptoAccessData)
		require.NoError(t, err)

		// NativeID points to a key that does not exist in the test keystore.
		key := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
			k.KeyType = cmkapi.KeyTypeHYOK
			k.State = cmkapi.KeyStatePENDINGREGISTRATION
			k.NativeID = new("mock-key/nonexistent")
			k.ManagementAccessData = hyokInfo
			k.Provider = providerTest
			k.CryptoAccessData = cryptoBytes
		})
		testutils.CreateTestEntities(ctx, t, r, key)

		syncErr := km.SyncPendingRegistrationKey(ctx, key.ID)

		require.NoError(t, syncErr, "non-retryable failure should be handled internally (no error returned)")
		dbKey := &model.Key{ID: key.ID}
		found, dbErr := r.First(ctx, dbKey, *repo.NewQuery())
		require.NoError(t, dbErr)
		require.True(t, found)
		assert.Equal(t, cmkapi.KeyStateERROR, dbKey.State,
			"key should transition to ERROR when key not found in keystore")
	})

	t.Run("returns error (retryable) when auth still fails", func(t *testing.T) {
		km, r, ctx, keyConfig, _ := SetupKeyTest(t)

		invalidInfo, err := json.Marshal(map[string]string{"AccountID": "bad", "UserID": "bad"})
		require.NoError(t, err)
		cryptoAccessData := model.KeyAccessData{"crypto-1": {AdditionalProperties: map[string]any{"someKey": "someValue"}}}
		cryptoBytes, err := json.Marshal(cryptoAccessData)
		require.NoError(t, err)

		key := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
			k.KeyType = cmkapi.KeyTypeHYOK
			k.State = cmkapi.KeyStatePENDINGREGISTRATION
			k.NativeID = new("mock-key/11111111")
			k.ManagementAccessData = invalidInfo
			k.Provider = providerTest
			k.CryptoAccessData = cryptoBytes
		})
		testutils.CreateTestEntities(ctx, t, r, key)

		syncErr := km.SyncPendingRegistrationKey(ctx, key.ID)

		assert.Error(t, syncErr, "auth still failing should return error so Asynq retries")
		assert.ErrorIs(t, syncErr, manager.ErrKeyRegistrationAuthFailed)

		dbKey := &model.Key{ID: key.ID}
		found, dbErr := r.First(ctx, dbKey, *repo.NewQuery())
		require.NoError(t, dbErr)
		require.True(t, found)
		assert.Equal(t, cmkapi.KeyStatePENDINGREGISTRATION, dbKey.State,
			"state must remain PENDING_REGISTRATION while auth is still failing")

		// New assertions:
		assert.NotNil(t, dbKey.ErrorDetail,
			"error_detail must be written on auth failure for real-time user feedback")
		msg := manager.ExtractErrorDetailMessage(dbKey.ErrorDetail)
		assert.Equal(t, "DENIED_BY_POLICY", msg,
			"error_detail message must be the provider reason code, not the sentinel string")
	})

	t.Run("transitions key to FORBIDDEN on timeout", func(t *testing.T) {
		original := *manager.PendingRegistrationTimeout
		*manager.PendingRegistrationTimeout = time.Nanosecond
		t.Cleanup(func() { *manager.PendingRegistrationTimeout = original })

		km, r, ctx, keyConfig, _ := SetupKeyTest(t)

		key := createTestHYOKKeyDirect(t, r, ctx, keyConfig.ID, cmkapi.KeyStatePENDINGREGISTRATION)

		time.Sleep(time.Millisecond)
		syncErr := km.SyncPendingRegistrationKey(ctx, key.ID)

		require.NoError(t, syncErr)
		dbKey := &model.Key{ID: key.ID}
		found, err := r.First(ctx, dbKey, *repo.NewQuery())
		require.NoError(t, err)
		require.True(t, found)
		assert.Equal(t, cmkapi.KeyStateFORBIDDEN, dbKey.State,
			"key should transition to FORBIDDEN after timeout")
		assert.NotNil(t, dbKey.ErrorDetail, "error detail should be populated on timeout")
	})

	t.Run("FORBIDDEN timeout message includes last known auth error", func(t *testing.T) {
		original := *manager.PendingRegistrationTimeout
		*manager.PendingRegistrationTimeout = time.Nanosecond
		t.Cleanup(func() { *manager.PendingRegistrationTimeout = original })

		km, r, ctx, keyConfig, _ := SetupKeyTest(t)

		key := createTestHYOKKeyDirect(t, r, ctx, keyConfig.ID, cmkapi.KeyStatePENDINGREGISTRATION)

		// Pre-populate error_detail to simulate a prior failed retry.
		errDetail := km.UpdatePendingKeyErrorDetail(ctx, key, "REGISTRATION_AUTH_FAILED", "CANNOT_ASSUME_ROLE",
			"Authentication to the external keystore failed; the key will retry automatically.")
		require.NoError(t, errDetail)
		// Reload key so key.ErrorDetail is populated in memory before sync reads it.
		_, reloadErr := r.First(ctx, key, *repo.NewQuery())
		require.NoError(t, reloadErr)

		time.Sleep(time.Millisecond)
		syncErr := km.SyncPendingRegistrationKey(ctx, key.ID)

		require.NoError(t, syncErr)
		dbKey := &model.Key{ID: key.ID}
		found, fErr := r.First(ctx, dbKey, *repo.NewQuery())
		require.NoError(t, fErr)
		require.True(t, found)
		assert.Equal(t, cmkapi.KeyStateFORBIDDEN, dbKey.State)

		reason := manager.ExtractErrorDetailMessage(dbKey.ErrorDetail)
		assert.Equal(t, "CANNOT_ASSUME_ROLE", reason,
			"errorReason must carry the last known provider reason code")
	})
}

func TestSyncPendingRegistrationKeyEdgeCases(t *testing.T) {
	t.Parallel()

	t.Run("skips sync when key no longer exists", func(t *testing.T) {
		km, _, ctx, _, _ := SetupKeyTest(t)

		err := km.SyncPendingRegistrationKey(ctx, uuid.New())

		require.NoError(t, err, "deleted key should be silently skipped")
	})

	t.Run("skips sync when key is not in PENDING_REGISTRATION state", func(t *testing.T) {
		km, r, ctx, keyConfig, _ := SetupKeyTest(t)

		key := createTestHYOKKeyDirect(t, r, ctx, keyConfig.ID, cmkapi.KeyStateENABLED)

		err := km.SyncPendingRegistrationKey(ctx, key.ID)

		require.NoError(t, err, "non-PENDING_REGISTRATION key should be a no-op")
	})
}

func TestExtractErrorDetailMessage(t *testing.T) {
	t.Parallel()

	t.Run("returns ErrorReason from valid JSON", func(t *testing.T) {
		code := "SOME_CODE"
		reason := "CANNOT_ASSUME_ROLE"
		msg := "some human-readable message"
		now := time.Now().UTC()
		detail := cmkapi.KeyErrorDetail{
			ErrorCode:      &code,
			ErrorReason:    &reason,
			ErrorMessage:   &msg,
			ErrorTimestamp: &now,
		}
		b, err := json.Marshal(detail)
		require.NoError(t, err)

		got := manager.ExtractErrorDetailMessage(b)
		assert.Equal(t, reason, got)
	})

	t.Run("returns empty string for nil input", func(t *testing.T) {
		assert.Empty(t, manager.ExtractErrorDetailMessage(nil))
	})

	t.Run("returns empty string for invalid JSON", func(t *testing.T) {
		assert.Empty(t, manager.ExtractErrorDetailMessage([]byte("not json")))
	})

	t.Run("returns empty string when ErrorReason field is nil", func(t *testing.T) {
		ptr := func(s string) *string { return &s }
		detail := cmkapi.KeyErrorDetail{ErrorCode: ptr("CODE"), ErrorMessage: ptr("some message")}
		b, err := json.Marshal(detail)
		require.NoError(t, err)
		assert.Empty(t, manager.ExtractErrorDetailMessage(b))
	})
}

func TestUpdatePendingKeyErrorDetail(t *testing.T) {
	t.Parallel()

	t.Run("writes error_detail to DB without changing state", func(t *testing.T) {
		km, r, ctx, keyConfig, _ := SetupKeyTest(t)

		key := createTestHYOKKeyDirect(t, r, ctx, keyConfig.ID, cmkapi.KeyStatePENDINGREGISTRATION)

		err := km.UpdatePendingKeyErrorDetail(ctx, key, "REGISTRATION_AUTH_FAILED", "DENIED_BY_POLICY",
			"Authentication to the external keystore failed; the key will retry automatically.")
		require.NoError(t, err)

		dbKey := &model.Key{ID: key.ID}
		found, dbErr := r.First(ctx, dbKey, *repo.NewQuery())
		require.NoError(t, dbErr)
		require.True(t, found)

		assert.Equal(t, cmkapi.KeyStatePENDINGREGISTRATION, dbKey.State,
			"state must not change")
		assert.NotNil(t, dbKey.ErrorDetail, "error_detail must be written")

		reason := manager.ExtractErrorDetailMessage(dbKey.ErrorDetail)
		assert.Equal(t, "DENIED_BY_POLICY", reason)
	})
}

func TestSyncHYOKKeysExcludesPendingRegistration(t *testing.T) {
	t.Parallel()

	t.Run("PENDING_REGISTRATION keys are excluded from HYOK key-state-check loop", func(t *testing.T) {
		plugin := newHYOKPlugin()
		km, r, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, plugin))

		enabledKey := createTestHYOKKeyDirect(t, r, ctx, keyConfig.ID, cmkapi.KeyStateENABLED)
		pendingKey := createTestHYOKKeyDirect(t, r, ctx, keyConfig.ID, cmkapi.KeyStatePENDINGREGISTRATION)

		syncErr := km.SyncHYOKKeys(ctx)

		require.NoError(t, syncErr)

		// PENDING_REGISTRATION key must remain unchanged.
		dbPending := &model.Key{ID: pendingKey.ID}
		found, err := r.First(ctx, dbPending, *repo.NewQuery())
		require.NoError(t, err)
		require.True(t, found)
		assert.Equal(t, cmkapi.KeyStatePENDINGREGISTRATION, dbPending.State,
			"PENDING_REGISTRATION key must not be touched by SyncHYOKKeys")

		// ENABLED key should still be ENABLED.
		dbEnabled := &model.Key{ID: enabledKey.ID}
		found, err = r.First(ctx, dbEnabled, *repo.NewQuery())
		require.NoError(t, err)
		require.True(t, found)
		assert.Equal(t, cmkapi.KeyStateENABLED, dbEnabled.State)
	})
}

func TestGetKeysPrimaryFirstAcrossPages(t *testing.T) {
	t.Parallel()

	km, r, ctx, keyConfig, _ := SetupKeyTest(t)

	base := time.Now().UTC()

	// Oldest key is the primary, so created_at desc alone would sort it onto a later page.
	primaryKey := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfig.ID
		k.CreatedAt = base
	})
	testutils.CreateTestEntities(ctx, t, r, primaryKey)

	for i := 1; i <= 3; i++ {
		newer := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
			k.CreatedAt = base.Add(time.Duration(i) * time.Hour)
		})
		testutils.CreateTestEntities(ctx, t, r, newer)
	}

	keyConfig.PrimaryKeyID = &primaryKey.ID
	_, err := r.Patch(ctx, keyConfig, *repo.NewQuery())
	require.NoError(t, err)

	page1, total, err := km.GetKeys(ctx, keyConfig.ID, keysParams(0, 2, true, nil))
	require.NoError(t, err)
	assert.Equal(t, 4, total)
	require.Len(t, page1, 2)
	assert.Equal(t, primaryKey.ID, page1[0].ID, "primary key must be first on page 1")
	assert.True(t, page1[0].IsPrimary)
	assert.False(t, page1[1].IsPrimary)

	page2, _, err := km.GetKeys(ctx, keyConfig.ID, keysParams(2, 2, false, nil))
	require.NoError(t, err)
	for _, k := range page2 {
		assert.NotEqual(t, primaryKey.ID, k.ID, "primary key must not reappear on page 2")
	}

	// An explicit order must not pin the primary: oldest-as-primary sorts last.
	orderby := "createdAt desc"
	explicit, _, err := km.GetKeys(ctx, keyConfig.ID, keysParams(0, 4, false, &orderby))
	require.NoError(t, err)
	require.Len(t, explicit, 4)
	assert.Equal(t, primaryKey.ID, explicit[3].ID)
}

type countingAuditLogger struct {
	count  int
	byType map[string]int
}

func (c *countingAuditLogger) SendEvent(logs plog.Logs) error {
	c.count++
	if c.byType == nil {
		c.byType = map[string]int{}
	}
	rl := logs.ResourceLogs()
	for i := range rl.Len() {
		sl := rl.At(i).ScopeLogs()
		for j := range sl.Len() {
			lr := sl.At(j).LogRecords()
			for k := range lr.Len() {
				if v, ok := lr.At(k).Attributes().Get("eventType"); ok {
					c.byType[v.Str()]++
				}
			}
		}
	}
	return nil
}

func (c *countingAuditLogger) Close(_ context.Context) error {
	return nil
}

func TestHYOKStateChangeEmitsNoAuditLog(t *testing.T) {
	t.Parallel()

	const nativeID = "mock-key/11111111"

	t.Run("observed disable and rotation update state without emitting audit logs", func(t *testing.T) {
		plugin := newHYOKPlugin()
		km, r, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, plugin))
		spy := &countingAuditLogger{}
		km.SetAuditorForTest(auditor.NewWithLogger(spy))

		key := createTestHYOKKeyDirect(t, r, ctx, keyConfig.ID, cmkapi.KeyStateENABLED)

		plugin.KeyStore[nativeID].Status = testplugins.DisabledKeyStatus
		require.NoError(t, km.SyncHYOKKeys(ctx))

		dbKey := &model.Key{ID: key.ID}
		found, err := r.First(ctx, dbKey, *repo.NewQuery())
		require.NoError(t, err)
		require.True(t, found)
		assert.Equal(t, cmkapi.KeyStateDISABLED, dbKey.State,
			"observed disable must still update the stored state")

		plugin.KeyStore[nativeID].Status = testplugins.EnabledKeyStatus
		rotatedAt := time.Now().UTC()
		require.NoError(t, plugin.RotateKey(nativeID, "version1", &rotatedAt))
		require.NoError(t, km.SyncHYOKKeys(ctx))

		var versions []model.KeyVersion
		require.NoError(t, r.List(ctx, model.KeyVersion{}, &versions,
			*repo.NewQuery().Where(repo.NewCompositeKeyGroup(
				repo.NewCompositeKey().Where(repo.KeyIDField, key.ID)))))
		assert.GreaterOrEqual(t, len(versions), 1, "detected rotation must still record a key version")

		assert.Zero(t, spy.count, "CMK must not emit any audit log for HYOK state changes or rotation")
	})

	t.Run("BYOK disable still emits an audit log", func(t *testing.T) {
		byokPlugin := testplugins.NewTestKeyManagement(true, true)
		km, r, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, byokPlugin))
		spy := &countingAuditLogger{}
		km.SetAuditorForTest(auditor.NewWithLogger(spy))

		byokKey := createTestBYOKKey(t, r, ctx, keyConfig.ID, cmkapi.KeyStateENABLED, byokPlugin)

		updated, err := km.UpdateKey(ctx, byokKey.ID, cmkapi.KeyPatch{Enabled: new(false)})
		require.NoError(t, err)
		assert.Equal(t, cmkapi.KeyStateDISABLED, updated.State)
		assert.Positive(t, spy.count, "BYOK disable must still emit a CMKDisable audit log")
	})
}

func TestCmkCreateEmittedOnPendingTransition(t *testing.T) {
	t.Parallel()

	t.Run("BYOK emits cmkCreate on transition to PENDING_IMPORT, not at request time", func(t *testing.T) {
		km, r, ctx, keyConfig, _ := SetupKeyTest(t)
		spy := &countingAuditLogger{}
		km.SetAuditorForTest(auditor.NewWithLogger(spy))

		key := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
			k.KeyType = constants.KeyTypeBYOK
			k.State = cmkapi.KeyStatePENDINGCREATION
		})
		testutils.CreateTestEntities(ctx, t, r, key)
		seedDefaultKeystore(t, r, ctx)

		assert.Zero(t, spy.byType["cmkCreate"], "no cmkCreate while still PENDING_CREATION")

		require.NoError(t, km.SyncPendingCreationKey(ctx, key.ID))

		dbKey := &model.Key{ID: key.ID}
		found, err := r.First(ctx, dbKey, *repo.NewQuery())
		require.NoError(t, err)
		require.True(t, found)
		assert.Equal(t, cmkapi.KeyStatePENDINGIMPORT, dbKey.State)
		assert.Equal(t, 1, spy.byType["cmkCreate"], "exactly one cmkCreate on PENDING_CREATION→PENDING_IMPORT")
	})

	t.Run("HYOK emits cmkCreate on transition to ENABLED, not at request time", func(t *testing.T) {
		plugin := newHYOKPlugin()
		km, r, ctx, keyConfig, _ := SetupKeyTest(t, testplugins.WithKeyManagement(testplugins.Name, plugin))
		spy := &countingAuditLogger{}
		km.SetAuditorForTest(auditor.NewWithLogger(spy))

		key := createTestHYOKKeyDirect(t, r, ctx, keyConfig.ID, cmkapi.KeyStatePENDINGREGISTRATION)

		assert.Zero(t, spy.byType["cmkCreate"], "no cmkCreate while still PENDING_REGISTRATION")

		require.NoError(t, km.SyncPendingRegistrationKey(ctx, key.ID))

		dbKey := &model.Key{ID: key.ID}
		found, err := r.First(ctx, dbKey, *repo.NewQuery())
		require.NoError(t, err)
		require.True(t, found)
		assert.Equal(t, cmkapi.KeyStateENABLED, dbKey.State)
		assert.Equal(t, 1, spy.byType["cmkCreate"], "exactly one cmkCreate on PENDING_REGISTRATION→ENABLED")
	})

	t.Run("no cmkCreate when HYOK provisioning fails", func(t *testing.T) {
		km, r, ctx, keyConfig, _ := SetupKeyTest(t)
		spy := &countingAuditLogger{}
		km.SetAuditorForTest(auditor.NewWithLogger(spy))

		hyokInfo, err := json.Marshal(testutils.ValidKeystoreAccountInfo)
		require.NoError(t, err)
		cryptoAccessData := model.KeyAccessData{"crypto-1": {AdditionalProperties: map[string]any{"someKey": "someValue"}}}
		cryptoBytes, err := json.Marshal(cryptoAccessData)
		require.NoError(t, err)

		key := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
			k.KeyType = cmkapi.KeyTypeHYOK
			k.State = cmkapi.KeyStatePENDINGREGISTRATION
			k.NativeID = new("mock-key/nonexistent")
			k.ManagementAccessData = hyokInfo
			k.Provider = providerTest
			k.CryptoAccessData = cryptoBytes
		})
		testutils.CreateTestEntities(ctx, t, r, key)

		require.NoError(t, km.SyncPendingRegistrationKey(ctx, key.ID))

		dbKey := &model.Key{ID: key.ID}
		found, dbErr := r.First(ctx, dbKey, *repo.NewQuery())
		require.NoError(t, dbErr)
		require.True(t, found)
		assert.Equal(t, cmkapi.KeyStateERROR, dbKey.State)
		assert.Zero(t, spy.byType["cmkCreate"], "a key that never provisions must not emit cmkCreate")
	})
}
