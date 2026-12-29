//go:build !unit

package cmk_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/openkcm/common-sdk/pkg/auth"
	"github.com/openkcm/common-sdk/pkg/commoncfg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	cmkapi "github.com/openkcm/cmk/internal/api/cmk/generated"
	"github.com/openkcm/cmk/internal/config"
	"github.com/openkcm/cmk/internal/model"
	"github.com/openkcm/cmk/internal/multitenancy"
	"github.com/openkcm/cmk/internal/pluginregistry/service/api/keymanagement"
	"github.com/openkcm/cmk/internal/repo"
	"github.com/openkcm/cmk/internal/repo/sql"
	"github.com/openkcm/cmk/internal/testutils"
	"github.com/openkcm/cmk/internal/testutils/testplugins"
	cmkcontext "github.com/openkcm/cmk/utils/context"
)

var (
	keystore            = testutils.NewKeystore(func(_ *model.Keystore) {})
	keystoreDefaultCert = testutils.NewCertificate(func(c *model.Certificate) {
		c.Purpose = model.CertificatePurposeRoleManagement
		c.CommonName = testutils.TestDefaultKeystoreCommonName
	})
	keystoreKeyMgmtCert = testutils.NewCertificate(func(c *model.Certificate) {
		c.Purpose = model.CertificatePurposeKeyManagement
		c.CommonName = testutils.TestDefaultKeystoreCommonName + "-key-mgmt"
	})
)

func startAPIKeys(t *testing.T) (*multitenancy.DB, cmkapi.ServeMux, string, *testutils.TestSigningKeyStorage, *testplugins.TestKeyManagement) {
	t.Helper()

	db, tenants, dbCfg := testutils.NewTestDB(t, testutils.TestDBConfig{
		CreateDatabase: true,
	})

	keyStorage := testutils.NewTestSigningKeyStorage(t)

	pluginOp := testplugins.NewTestKeyManagement(true, true)
	apiCfg := config.Config{
		Database: dbCfg,
		CryptoLayer: config.CryptoLayer{
			CertX509Trusts: commoncfg.SourceRef{
				Source: commoncfg.EmbeddedSourceValue,
				Value:  "[]",
			},
		},
	}
	// Feature flags must be enabled for the injected flag values to be evaluated;
	// otherwise the manager falls back to legacy behaviour (HYOK ungated, BYOK via feature gate).
	apiCfg.FeatureFlags.Enabled = true
	return db, testutils.NewAPIServer(t, db, testutils.TestAPIServerConfig{
		Registry: testutils.NewTestPlugins(testplugins.WithKeyManagement(testplugins.Name, pluginOp)),
		Config:   apiCfg,
		Flags: testutils.NewTestFlagClient(map[string]bool{
			"enable_byok_" + strings.ToLower(testplugins.Name): true,
			"enable_hyok_" + strings.ToLower(testplugins.Name): true,
		}),
		EnableBusinessUserDataMW: true,
		SigningKeyStorage:        keyStorage,
	}), tenants[0], keyStorage, pluginOp
}

func TestKeyControllerGetKeys(t *testing.T) {
	t.Parallel()

	db, sv, tenant, keyStorage, _ := startAPIKeys(t)
	nativeID := "arn:aws:kms:us-west-2:111122223333:alias/<alias-name>"
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	r := sql.NewRepository(db)

	authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())

	keyConfig := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {},
		testutils.WithAuthBusinessUserDataKC(authClient))
	key1 := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfig.ID
	})
	key2 := testutils.NewKey(func(_ *model.Key) {})
	key3 := testutils.NewKey(func(k *model.Key) { k.NativeID = &nativeID })

	testutils.CreateTestEntities(
		ctx,
		t,
		r,
		keyConfig,
		key1,
		key2,
		key3,
	)

	clientData := &auth.ClientData{
		Identifier: authClient.Identifier,
		Groups:     []string{authClient.Group.IAMIdentifier},
	}

	privateKey, ok := keyStorage.GetPrivateKey(0)
	assert.True(t, ok, "test key should exist")
	headers := testutils.NewSignedBusinessUserDataHeaders(t, clientData, privateKey, 0)

	tests := []struct {
		name           string
		query          string
		expectedStatus int
		expectedLength int
		expectedNames  []string
	}{
		{
			name:           "Should fail on get keys without keyConfigurationID filter",
			query:          "/keys?$count=true",
			expectedStatus: http.StatusBadRequest,
			expectedLength: 0,
		},
		{
			name:           "Should get keys filtered by id",
			query:          fmt.Sprintf("/keys?keyConfigurationID=%s&$count=true", key1.KeyConfigurationID),
			expectedStatus: http.StatusOK,
			expectedLength: 1,
			expectedNames:  []string{key1.Name},
		},
		{
			name:           "Should fail on get keys filtered by non existing id",
			query:          "/keys?keyConfigurationID=" + uuid.New().String() + "&$count=true",
			expectedStatus: http.StatusNotFound,
			expectedLength: 0,
		},
		{
			name:           "Should fail on get keys filtered by invalid id",
			query:          "/keys?keyConfigurationID=a&$count=true",
			expectedStatus: http.StatusBadRequest,
			expectedLength: 0,
		},
		{
			name:           "Should order keys by name",
			query:          fmt.Sprintf("/keys?keyConfigurationID=%s&$count=true&$orderby=name+desc", key1.KeyConfigurationID),
			expectedStatus: http.StatusOK,
			expectedLength: 1,
			expectedNames:  []string{key1.Name},
		},
		{
			name:           "Should fail on invalid orderby field",
			query:          fmt.Sprintf("/keys?keyConfigurationID=%s&$orderby=bogus", key1.KeyConfigurationID),
			expectedStatus: http.StatusBadRequest,
			expectedLength: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
				Method:   http.MethodGet,
				Endpoint: tt.query,
				Tenant:   tenant,
				Headers:  headers,
			})

			assert.Equal(t, tt.expectedStatus, w.Code)

			if tt.expectedLength < 1 {
				return
			}

			response := testutils.GetJSONBody[cmkapi.KeyList](t, w)
			assert.Equal(t, &tt.expectedLength, response.Count)
			assert.Len(t, response.Value, tt.expectedLength)

			for _, key := range response.Value {
				assert.Contains(t, tt.expectedNames, key.Name)
			}
		})
	}
}

func TestKeyControllerGetKeysPagination(t *testing.T) {
	t.Parallel()

	db, sv, tenant, keyStorage, _ := startAPIKeys(t)
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	r := sql.NewRepository(db)

	authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())

	keyConfig := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {},
		testutils.WithAuthBusinessUserDataKC(authClient))

	testutils.CreateTestEntities(ctx, t, r, keyConfig)

	for range totalRecordCount {
		key := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
		})
		testutils.CreateTestEntities(ctx, t, r, key)
	}

	clientData := &auth.ClientData{
		Identifier: authClient.Identifier,
		Groups:     []string{authClient.Group.IAMIdentifier},
	}

	privateKey, ok := keyStorage.GetPrivateKey(0)
	assert.True(t, ok, "test key should exist")
	headers := testutils.NewSignedBusinessUserDataHeaders(t, clientData, privateKey, 0)

	tests := []struct {
		name               string
		query              string
		count              bool
		expectedStatus     int
		expectedCount      int
		expectedTotalCount int
	}{
		{
			name:               "GETKeysPaginationDefaultValues",
			query:              "/keys?keyConfigurationID=" + keyConfig.ID.String(),
			count:              false,
			expectedStatus:     http.StatusOK,
			expectedCount:      20,
			expectedTotalCount: totalRecordCount,
		},
		{
			name:               "GETKeysPaginationDefaultValuesWithCount",
			query:              "/keys?$count=true&keyConfigurationID=" + keyConfig.ID.String(),
			count:              true,
			expectedStatus:     http.StatusOK,
			expectedCount:      20,
			expectedTotalCount: totalRecordCount,
		},
		{
			name:           "GETKeysPaginationTopZero",
			query:          "/keys?$top=0&keyConfigurationID=" + keyConfig.ID.String(),
			count:          false,
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:           "GETKeysPaginationTopZeroWithCount",
			query:          "/keys?$top=0&$count=true&keyConfigurationID=" + keyConfig.ID.String(),
			count:          true,
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:               "GETKeysPaginationOnlyTopParam",
			query:              "/keys?$top=3&keyConfigurationID=" + keyConfig.ID.String(),
			count:              false,
			expectedStatus:     http.StatusOK,
			expectedCount:      3,
			expectedTotalCount: totalRecordCount,
		},
		{
			name:               "GETKeysPaginationOnlyTopParamWithCount",
			query:              "/keys?$top=3&$count=true&keyConfigurationID=" + keyConfig.ID.String(),
			count:              true,
			expectedStatus:     http.StatusOK,
			expectedCount:      3,
			expectedTotalCount: totalRecordCount,
		},
		{
			name:               "GETKeysPaginationTopAndSkipParams",
			query:              "/keys?$skip=0&$top=10&keyConfigurationID=" + keyConfig.ID.String(),
			count:              false,
			expectedStatus:     http.StatusOK,
			expectedCount:      10,
			expectedTotalCount: totalRecordCount,
		},
		{
			name:               "GETKeysPaginationTopAndSkipParamsWithCount",
			query:              "/keys?$skip=0&$top=10&$count=true&keyConfigurationID=" + keyConfig.ID.String(),
			count:              true,
			expectedStatus:     http.StatusOK,
			expectedCount:      10,
			expectedTotalCount: totalRecordCount,
		},
		{
			name:           "GETKeysPagination Should fail on get keys filtered by non existing id",
			query:          "/keys?keyConfigurationID=" + uuid.New().String() + "&$skip=0&$top=10",
			count:          false,
			expectedStatus: http.StatusNotFound,
		},
		{
			name:           "GETKeysPagination Should fail on get keys filtered by invalid id",
			query:          "/keys?keyConfigurationID=a",
			expectedStatus: http.StatusBadRequest,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
				Method:   http.MethodGet,
				Endpoint: tt.query,
				Tenant:   tenant,
				Headers:  headers,
			})

			assert.Equal(t, tt.expectedStatus, w.Code)

			if tt.expectedCount < 1 {
				return
			}

			response := testutils.GetJSONBody[cmkapi.KeyList](t, w)

			if tt.count {
				assert.Equal(t, tt.expectedTotalCount, *response.Count)
			}
		})
	}
}

func TestKeyControllerPostKeys(t *testing.T) {
	t.Parallel()

	db, sv, tenant, keyStorage, _ := startAPIKeys(t)
	r := sql.NewRepository(db)

	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)

	authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())

	keyConfig := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {},
		testutils.WithAuthBusinessUserDataKC(authClient))
	tenantDefaultCert := testutils.NewCertificate(func(_ *model.Certificate) {})

	testutils.CreateTestEntities(
		ctx,
		t,
		r,
		tenantDefaultCert,
		keyConfig,
		keystore,
		keystoreDefaultCert,
		keystoreKeyMgmtCert,
	)

	BYOKRequest := map[string]any{
		"name":               "test-key",
		"type":               cmkapi.KeyTypeBYOK,
		"keyConfigurationID": keyConfig.ID,
		"provider":           providerTest,
		"algorithm":          cmkapi.KeyAlgorithmAES256,
		"region":             "us-west-2",
		"description":        "test key",
		"enabled":            true,
	}

	HYOKRequest := map[string]any{
		"name":               "hyok-key",
		"type":               cmkapi.KeyTypeHYOK,
		"keyConfigurationID": keyConfig.ID,
		"enabled":            true,
		"nativeID":           "arn:aws:kms:eu-west-2:399521560603:key/03e6b16b-f0c8-4699-8ef9-8947871924d3",
		"provider":           providerTest,
		"hyokInfo": map[string]any{
			"trustAnchorArn": "arn:aws:rolesanywhere:eu-west-2:399521560603:trust-anchor/fe12790d-3695-4fbd-9150-64342ead324c",
			"readAccessRole": map[string]string{
				"roleArn":    "arn:aws:iam::399521560603:role/KMSServiceRoleAnywhere",
				"profileArn": "arn:aws:rolesanywhere:eu-west-2:399521560603:profile/b205661b-1e50-4910-be55-0a616293bd06",
			},
			"cryptoAccessRoles": []map[string]string{
				{
					"roleArn":    "arn:aws:iam::399521560603:role/KMSServiceRoleAnywhere",
					"profileArn": "arn:aws:rolesanywhere:eu-west-2:399521560603:profile/b205661b-1e50-4910-be55-0a616293bd06",
				},
			},
		},
	}

	// Create the mutator function
	requestMut := testutils.NewMutator(func() map[string]any {
		// Create a copy of the base map
		baseMap := make(map[string]any)
		maps.Copy(baseMap, BYOKRequest)

		return baseMap
	})

	// Create the mutator function
	hyokMut := testutils.NewMutator(func() map[string]any {
		// Create a deep copy of the base map
		baseMap := make(map[string]any)

		for k, v := range HYOKRequest {
			if nestedMap, ok := v.(map[string]any); ok {
				// Deep copy for nested maps
				copiedNestedMap := make(map[string]any)
				maps.Copy(copiedNestedMap, nestedMap)

				baseMap[k] = copiedNestedMap
			} else {
				baseMap[k] = v
			}
		}

		return baseMap
	})

	clientData := &auth.ClientData{
		Identifier: authClient.Identifier,
		Groups:     []string{authClient.Group.IAMIdentifier},
	}

	privateKey, ok := keyStorage.GetPrivateKey(0)
	assert.True(t, ok, "test key should exist")
	headers := testutils.NewSignedBusinessUserDataHeaders(t, clientData, privateKey, 0)

	tests := []struct {
		name            string
		inputMap        map[string]any
		expectedStatus  int
		expectedMessage string
	}{
		{
			name:           "POST Key Success - enabled true",
			inputMap:       requestMut(),
			expectedStatus: http.StatusCreated,
		},
		{
			name:           "POST Key Fail - duplicate name",
			inputMap:       requestMut(),
			expectedStatus: http.StatusConflict,
		},
		{
			name: "POST Key Success - enabled false",
			inputMap: requestMut(func(m *map[string]any) {
				(*m)["name"] = "test-key-enabled-false"
				(*m)["enabled"] = false
			}),
			expectedStatus: http.StatusCreated,
		},
		{
			name: "POST Key Fail - missing name",
			inputMap: requestMut(func(m *map[string]any) {
				delete(*m, "name")
			}),
			expectedStatus: http.StatusBadRequest,
		},
		{
			name: "POST Key Fail - empty name",
			inputMap: requestMut(func(m *map[string]any) {
				(*m)["name"] = ""
			}),
			expectedStatus: http.StatusBadRequest,
		},
		{
			name: "POST Key Fail - missing type",
			inputMap: requestMut(func(m *map[string]any) {
				delete(*m, "type")
			}),
			expectedStatus: http.StatusBadRequest,
		},
		{
			name: "POST Key Fail - type value is not one of the allowed",
			inputMap: requestMut(func(m *map[string]any) {
				(*m)["type"] = ""
			}),
			expectedStatus: http.StatusBadRequest,
		},
		{
			name: "POST Key Fail - missing keyConfigurationID",
			inputMap: requestMut(func(m *map[string]any) {
				delete(*m, "keyConfigurationID")
			}),
			expectedStatus: http.StatusBadRequest,
		},
		{
			name: "POST Key Fail - empty keyConfigurationID",
			inputMap: requestMut(func(m *map[string]any) {
				(*m)["keyConfigurationID"] = ""
			}),
			expectedStatus: http.StatusBadRequest,
		},
		{
			name: "POST Key Fail - invalid keyConfigurationID",
			inputMap: requestMut(func(m *map[string]any) {
				(*m)["keyConfigurationID"] = "6a90b766-86bf-4b9e-a19e-fea8e9ca080xdf"
			}),
			expectedStatus: http.StatusBadRequest,
		},
		{
			name: "POST Key Fail - invalid algorithm",
			inputMap: requestMut(func(m *map[string]any) {
				(*m)["algorithm"] = "invalid-algorithm"
			}),
			expectedStatus: http.StatusBadRequest,
		},
		{
			name: "POST Key Fail - missing algorithm",
			inputMap: requestMut(func(m *map[string]any) {
				delete(*m, "algorithm")
			}),
			expectedStatus: http.StatusBadRequest,
		},
		{
			name: "POST Key Fail - missing region",
			inputMap: requestMut(func(m *map[string]any) {
				delete(*m, "region")
			}),
			expectedStatus: http.StatusBadRequest,
		},
		{
			name: "POST Key Fail - native key",
			inputMap: requestMut(func(m *map[string]any) {
				(*m)["nativeID"] = uuid.New().String()
			}),
			expectedStatus: http.StatusBadRequest,
		},
		{
			name: "POST HYOK Key Failed - Missing provider",
			inputMap: hyokMut(func(m *map[string]any) {
				delete(*m, "provider")
			}),
			expectedStatus:  http.StatusBadRequest,
			expectedMessage: "Field is missing: provider",
		},
		{
			name: "POST HYOK Key Failed - Unexpected algorithm",
			inputMap: hyokMut(func(m *map[string]any) {
				(*m)["algorithm"] = "AES256"
			}),
			expectedStatus:  http.StatusBadRequest,
			expectedMessage: "Property is unexpected",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
				Method:   http.MethodPost,
				Endpoint: "keys",
				Tenant:   tenant,
				Body:     testutils.WithJSON(t, tt.inputMap),
				Headers:  headers,
			})

			assert.Equal(t, tt.expectedStatus, w.Code)

			if w.Code != http.StatusCreated {
				testutils.GetJSONBody[cmkapi.ErrorMessage](t, w)
			}

			if tt.expectedMessage != "" {
				assert.Contains(t, w.Body.String(), tt.expectedMessage)
			}
		})
	}
}

func TestKeyControllerPostKeysBYOKPendingCreation(t *testing.T) {
	t.Parallel()

	// When no DEFAULT_KEYSTORE tenant config exists, BYOK key creation is deferred:
	// the key is persisted in PENDING_CREATION state and the async sync worker completes
	// provisioning once the keystore pool is filled. This replaces the old synchronous
	// KEYSTORE_POOL_DRAINED 503 behaviour.
	db, sv, tenant, keyStorage, _ := startAPIKeys(t)
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	r := sql.NewRepository(db)

	authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())

	keyConfig := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {},
		testutils.WithAuthBusinessUserDataKC(authClient))

	testutils.CreateTestEntities(ctx, t, r, keyConfig)

	clientData := &auth.ClientData{
		Identifier: authClient.Identifier,
		Groups:     []string{authClient.Group.IAMIdentifier},
	}

	privateKey, ok := keyStorage.GetPrivateKey(0)
	assert.True(t, ok, "test key should exist")
	headers := testutils.NewSignedBusinessUserDataHeaders(t, clientData, privateKey, 0)

	t.Run("Should create BYOK key in PENDING_CREATION when keystore not yet provisioned", func(t *testing.T) {
		// Arrange: no DEFAULT_KEYSTORE config seeded — provisioning is pending
		byokKey := map[string]any{
			"name":               "test-key",
			"type":               cmkapi.KeyTypeBYOK,
			"keyConfigurationID": keyConfig.ID,
			"algorithm":          cmkapi.KeyAlgorithmAES256,
			"region":             "us-west-2",
			"description":        "test key",
			"enabled":            true,
		}
		// Act
		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodPost,
			Endpoint: "keys",
			Tenant:   tenant,
			Body:     testutils.WithJSON(t, byokKey),
			Headers:  headers,
		})
		// Assert
		assert.Equal(t, http.StatusCreated, w.Code)
		response := testutils.GetJSONBody[cmkapi.Key](t, w)
		if assert.NotNil(t, response.State) {
			assert.Equal(t, cmkapi.KeyStatePENDINGCREATION, *response.State)
		}
	})
}

func TestKeyControllerPostKeysInvalidKeyAttribute(t *testing.T) {
	t.Parallel()

	db, tenants, dbCfg := testutils.NewTestDB(t, testutils.TestDBConfig{
		CreateDatabase: true,
	})
	keyStorage := testutils.NewTestSigningKeyStorage(t)
	tenant := tenants[0]

	km := testplugins.NewTestKeyManagement(true, true).WithValidRegions("us-east-1")
	sv := testutils.NewAPIServer(t, db, testutils.TestAPIServerConfig{
		Registry: testutils.NewTestPlugins(testplugins.WithKeyManagement(providerTest, km)),
		Config: config.Config{
			Database: dbCfg,
			CryptoLayer: config.CryptoLayer{
				CertX509Trusts: commoncfg.SourceRef{
					Source: commoncfg.EmbeddedSourceValue,
					Value:  "[]",
				},
			},
		},
		EnableBusinessUserDataMW: true,
		SigningKeyStorage:        keyStorage,
	})

	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	r := sql.NewRepository(db)

	authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())
	keyConfig := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {},
		testutils.WithAuthBusinessUserDataKC(authClient))
	tenantDefaultCert := testutils.NewCertificate(func(_ *model.Certificate) {})
	testutils.CreateTestEntities(ctx, t, r, tenantDefaultCert, keyConfig,
		keystore, keystoreDefaultCert, keystoreKeyMgmtCert)

	privateKey, ok := keyStorage.GetPrivateKey(0)
	assert.True(t, ok, "test key should exist")
	headers := testutils.NewSignedBusinessUserDataHeaders(t, &auth.ClientData{
		Identifier: authClient.Identifier,
		Groups:     []string{authClient.Group.IAMIdentifier},
	}, privateKey, 0)

	t.Run("POST BYOK key with unsupported region", func(t *testing.T) {
		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodPost,
			Endpoint: "keys",
			Tenant:   tenant,
			Body: testutils.WithJSON(t, map[string]any{
				"name":               "byok-bad-region",
				"type":               string(cmkapi.KeyTypeBYOK),
				"keyConfigurationID": keyConfig.ID,
				"provider":           providerTest,
				"algorithm":          string(cmkapi.KeyAlgorithmAES256),
				"region":             "eu-west-1",
			}),
			Headers: headers,
		})

		assert.Equal(t, http.StatusBadRequest, w.Code)
		response := testutils.GetJSONBody[cmkapi.ErrorMessage](t, w)
		assert.Equal(t, "INVALID_KEY_ATTRIBUTE", response.Error.Code)
		assert.NotNil(t, response.Error.Context)
		assert.Contains(t, *response.Error.Context, "reason")
	})
}

func TestKeyControllerGetKeysKeyID(t *testing.T) {
	t.Parallel()

	db, sv, tenant, keyStorage, _ := startAPIKeys(t)
	r := sql.NewRepository(db)
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)

	authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())

	keyConfig := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {},
		testutils.WithAuthBusinessUserDataKC(authClient))
	// Create a key in the database
	key := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfig.ID
	})

	testutils.CreateTestEntities(ctx, t, r, key, keyConfig)

	clientData := &auth.ClientData{
		Identifier: authClient.Identifier,
		Groups:     []string{authClient.Group.IAMIdentifier},
	}

	privateKey, ok := keyStorage.GetPrivateKey(0)
	assert.True(t, ok, "test key should exist")
	headers := testutils.NewSignedBusinessUserDataHeaders(t, clientData, privateKey, 0)

	tests := []struct {
		name           string
		keyID          string
		expectedStatus int
		expectedName   string
	}{
		{
			name:           "T200KeyGETByIdSuccess",
			keyID:          key.ID.String(),
			expectedStatus: http.StatusOK,
			expectedName:   key.Name,
		},
		{
			name:           "T201KeyGETByIdInvalidId",
			keyID:          "invalid-key-id",
			expectedStatus: http.StatusBadRequest,
			expectedName:   "",
		},
		{
			name:           "T202KeyGETByIdNotFound",
			keyID:          uuid.New().String(),
			expectedStatus: http.StatusNotFound,
			expectedName:   "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
				Method:   http.MethodGet,
				Endpoint: "/keys/" + tt.keyID,
				Tenant:   tenant,
				Headers:  headers,
			})
			assert.Equal(t, tt.expectedStatus, w.Code)

			if tt.expectedStatus == http.StatusOK {
				k := testutils.GetJSONBody[cmkapi.Key](t, w)
				assert.Equal(t, tt.expectedName, k.Name)
			}
		})
	}

	t.Run("Should fail to get when no group permission", func(t *testing.T) {
		notAllowedClientData := &auth.ClientData{
			Identifier: authClient.Identifier,
			Groups:     []string{uuid.NewString()},
		}
		headersNotAllowed := testutils.NewSignedBusinessUserDataHeaders(t, notAllowedClientData, privateKey, 0)

		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodGet,
			Endpoint: "/keys/" + key.ID.String(),
			Tenant:   tenant,
			Headers:  headersNotAllowed,
		})

		assert.Equal(t, http.StatusForbidden, w.Code)
		response := testutils.GetJSONBody[cmkapi.ErrorMessage](t, w)
		assert.Equal(t, "FORBIDDEN", response.Error.Code)
	})
}

func TestKeyControllerDeleteKeysKeyID(t *testing.T) {
	t.Parallel()

	db, sv, tenant, keyStorage, provider := startAPIKeys(t)
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	r := sql.NewRepository(db)

	// Create workflow config with workflows DISABLED by default
	testutils.WriteTenantConfig(ctx, t, r, testutils.NewWorkflowConfig(func(wc *model.WorkflowConfig) {
		wc.Enabled = false // Disable workflow requirement
	}))

	authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())

	keyConfigID := uuid.New()
	key := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfigID
		k.KeyType = cmkapi.KeyTypeHYOK
	})
	keyConfig := testutils.NewKeyConfig(func(kc *model.KeyConfiguration) {
		kc.ID = keyConfigID
	}, testutils.WithAuthBusinessUserDataKC(authClient))

	keyConfigWSysID := uuid.New()
	pkey := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfigWSysID
	})
	keyConfigWSys := testutils.NewKeyConfig(
		func(k *model.KeyConfiguration) {
			k.ID = keyConfigWSysID
			k.PrimaryKeyID = &pkey.ID
		},
		testutils.WithAuthBusinessUserDataKC(authClient),
	)
	sys := testutils.NewSystem(func(s *model.System) {
		s.KeyConfigurationID = new(keyConfigWSys.ID)
		s.Status = cmkapi.SystemStatusCONNECTED
	})

	// Primary PENDING_IMPORT BYOK key with a connected system: a reverted key, deletion safeguarded.
	pendingPKeyID := uuid.New()
	keyConfigPendingPKey := testutils.NewKeyConfig(
		func(k *model.KeyConfiguration) {
			k.PrimaryKeyID = new(pendingPKeyID)
		},
		testutils.WithAuthBusinessUserDataKC(authClient),
	)
	pendingSys := testutils.NewSystem(func(s *model.System) {
		s.KeyConfigurationID = new(keyConfigPendingPKey.ID)
		s.Status = cmkapi.SystemStatusCONNECTED
	})
	pendingProviderKey, err := provider.CreateKey(t.Context(), &keymanagement.CreateKeyRequest{
		KeyType: keymanagement.BYOK,
	})
	assert.NoError(t, err)
	pendingPKey := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfigPendingPKey.ID
		k.ID = pendingPKeyID
		k.KeyType = cmkapi.KeyTypeBYOK
		k.State = cmkapi.KeyStatePENDINGIMPORT
		k.NativeID = &pendingProviderKey.KeyID
	})

	enabledProviderKey, err := provider.CreateKey(t.Context(), &keymanagement.CreateKeyRequest{KeyType: keymanagement.BYOK})
	require.NoError(t, err)
	provider.KeyStore[enabledProviderKey.KeyID].Status = testplugins.EnabledKeyStatus
	enabledBYOK := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfigID
		k.KeyType = cmkapi.KeyTypeBYOK
		k.State = cmkapi.KeyStateENABLED
		k.NativeID = &enabledProviderKey.KeyID
	})
	errorBYOK := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfigID
		k.KeyType = cmkapi.KeyTypeBYOK
		k.State = cmkapi.KeyStateERROR
		k.NativeID = nil
	})
	pendingCreationBYOK := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfigID
		k.KeyType = cmkapi.KeyTypeBYOK
		k.State = cmkapi.KeyStatePENDINGCREATION
		k.NativeID = nil
	})

	testutils.CreateTestEntities(
		ctx,
		t,
		r,
		key,
		pkey,
		keyConfig,
		keystore,
		keystoreDefaultCert,
		keystoreKeyMgmtCert,
		keyConfigWSys,
		sys,
		pendingPKey,
		keyConfigPendingPKey,
		pendingSys,
		enabledBYOK,
		errorBYOK,
		pendingCreationBYOK,
	)

	clientData := &auth.ClientData{
		Identifier: authClient.Identifier,
		Groups:     []string{authClient.Group.IAMIdentifier},
	}

	privateKey, ok := keyStorage.GetPrivateKey(0)
	assert.True(t, ok, "test key should exist")
	headers := testutils.NewSignedBusinessUserDataHeaders(t, clientData, privateKey, 0)

	tests := []struct {
		name           string
		keyID          uuid.UUID
		expectedStatus int
		workflowEnable bool
	}{
		{
			name:           "T300KeyDELETEByIdSuccess",
			keyID:          key.ID,
			expectedStatus: http.StatusNoContent,
		},
		{
			name:           "T301KeyDELETEByIdInvalidId",
			keyID:          uuid.New(),
			expectedStatus: http.StatusNotFound,
		},
		{
			name:           "Should 400 on pkey delete with connected systems",
			keyID:          pkey.ID,
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:           "Should 400 on pkey delete and workflow is required",
			keyID:          pkey.ID,
			expectedStatus: http.StatusBadRequest,
			workflowEnable: true,
		},
		{
			name:           "Should 400 on primary PENDING_IMPORT BYOK delete with connected system",
			keyID:          pendingPKey.ID,
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:           "Should 400 on primary PENDING_IMPORT BYOK delete when workflow is required",
			keyID:          pendingPKey.ID,
			expectedStatus: http.StatusBadRequest,
			workflowEnable: true,
		},
		{
			name:           "Should 400 on ENABLED BYOK delete",
			keyID:          enabledBYOK.ID,
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:           "Should 204 on ERROR BYOK delete even when workflow is required",
			keyID:          errorBYOK.ID,
			expectedStatus: http.StatusNoContent,
			workflowEnable: true,
		},
		{
			name:           "Should 204 on PENDING_CREATION BYOK delete even when workflow is required",
			keyID:          pendingCreationBYOK.ID,
			expectedStatus: http.StatusNoContent,
			workflowEnable: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.workflowEnable {
				// Enable workflow by re-upserting the config
				testutils.WriteTenantConfig(ctx, t, r, testutils.NewWorkflowConfig(func(wc *model.WorkflowConfig) {
					wc.Enabled = true // Enable workflow requirement
				}))
			}

			w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
				Method:   http.MethodDelete,
				Endpoint: "/keys/" + tt.keyID.String(),
				Tenant:   tenant,
				Headers:  headers,
			})

			assert.Equal(t, tt.expectedStatus, w.Code)

			if tt.expectedStatus == http.StatusNoContent {
				deletedKey := &model.Key{ID: tt.keyID}

				_, err := r.First(ctx, deletedKey, *repo.NewQuery())
				assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
			}
		})
	}

	t.Run("should not delete when no group permission", func(t *testing.T) {
		kc2 := testutils.NewKeyConfig(func(k *model.KeyConfiguration) {})
		key2 := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = kc2.ID
		})

		testutils.CreateTestEntities(
			ctx,
			t,
			r,
			kc2,
			key2,
		)

		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodDelete,
			Endpoint: "/keys/" + key2.ID.String(),
			Tenant:   tenant,
			Headers:  headers,
		})

		assert.Equal(t, http.StatusNotFound, w.Code)
		response := testutils.GetJSONBody[cmkapi.ErrorMessage](t, w)
		assert.Equal(t, "KEY_CONFIGURATION_NOT_FOUND", response.Error.Code)
	})
}

func TestKeyControllerUpdateKey(t *testing.T) {
	t.Parallel()

	db, sv, tenant, keyStorage, provider := startAPIKeys(t)
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	r := sql.NewRepository(db)

	// Create workflow config with workflows DISABLED by default
	testutils.WriteTenantConfig(ctx, t, r, testutils.NewWorkflowConfig(func(wc *model.WorkflowConfig) {
		wc.Enabled = false // Disable workflow requirement by default
	}))

	regionEditable := "region1"
	regionNonEditable := "region2"

	cryptoData, err := json.Marshal(model.KeyAccessData{
		regionEditable:    cmkapi.KeyAccessDetailsRegion{},
		regionNonEditable: cmkapi.KeyAccessDetailsRegion{},
	})
	assert.NoError(t, err)

	authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())

	validMgmtData, err := json.Marshal(testutils.ValidKeystoreAccountInfo)
	assert.NoError(t, err)

	providerKeyBYOK, err := provider.CreateKey(t.Context(), &keymanagement.CreateKeyRequest{
		KeyType: keymanagement.BYOK,
	})
	assert.NoError(t, err)
	provider.KeyStore[providerKeyBYOK.KeyID].Status = testplugins.EnabledKeyStatus

	keyConfigID := uuid.New()
	key := testutils.NewKey(func(k *model.Key) {
		k.CryptoAccessData = cryptoData
		k.ManagementAccessData = validMgmtData
		k.KeyConfigurationID = keyConfigID
		k.Provider = providerTest
		k.NativeID = &providerKeyBYOK.KeyID
	})

	kc := testutils.NewKeyConfig(func(k *model.KeyConfiguration) {
		k.ID = keyConfigID
		k.PrimaryKeyID = &key.ID
	}, testutils.WithAuthBusinessUserDataKC(authClient))

	sysFailed := testutils.NewSystem(func(sys *model.System) {
		sys.KeyConfigurationID = new(kc.ID)
		sys.Region = regionEditable
		sys.Status = cmkapi.SystemStatusFAILED
	})

	sys := testutils.NewSystem(func(sys *model.System) {
		sys.KeyConfigurationID = new(kc.ID)
		sys.Region = regionNonEditable
		sys.Status = cmkapi.SystemStatusCONNECTED
	})

	hyokKey := testutils.NewKey(func(k *model.Key) {
		k.IsPrimary = true
		k.KeyType = cmkapi.KeyTypeHYOK
		k.CryptoAccessData = cryptoData
		k.ManagementAccessData = validMgmtData
		k.KeyConfigurationID = kc.ID
		k.Provider = providerTest
	})

	keyPendingRegistration := testutils.NewKey(func(k *model.Key) {
		k.Description = "pending registration key"
		k.CryptoAccessData = cryptoData
		k.ManagementAccessData = validMgmtData
		k.KeyConfigurationID = keyConfigID
		k.Provider = providerTest
		k.KeyType = cmkapi.KeyTypeHYOK
		k.State = cmkapi.KeyStatePENDINGREGISTRATION
	})

	hyokKeyInvalidMgmt := testutils.NewKey(func(k *model.Key) {
		k.KeyType = cmkapi.KeyTypeHYOK
		k.CryptoAccessData = cryptoData
		k.ManagementAccessData = json.RawMessage("{\"wrong\":\"data\"}")
		k.KeyConfigurationID = kc.ID
		k.Provider = providerTest
	})

	// Primary PENDING_IMPORT BYOK key: enable/disable bypasses the workflow gate, returns state error.
	pendingKeyID := uuid.New()
	pendingKC := testutils.NewKeyConfig(func(k *model.KeyConfiguration) {
		k.PrimaryKeyID = new(pendingKeyID)
	}, testutils.WithAuthBusinessUserDataKC(authClient))
	pendingProviderKey, err := provider.CreateKey(t.Context(), &keymanagement.CreateKeyRequest{KeyType: keymanagement.BYOK})
	require.NoError(t, err)
	pendingKey := testutils.NewKey(func(k *model.Key) {
		k.ID = pendingKeyID
		k.KeyType = cmkapi.KeyTypeBYOK
		k.State = cmkapi.KeyStatePENDINGIMPORT
		k.KeyConfigurationID = pendingKC.ID
		k.Provider = providerTest
		k.NativeID = &pendingProviderKey.KeyID
	})

	testutils.CreateTestEntities(
		ctx,
		t,
		r,
		key,
		keyPendingRegistration,
		hyokKey,
		hyokKeyInvalidMgmt,
		kc,
		pendingKey,
		pendingKC,
		keystore,
		keystoreDefaultCert,
		keystoreKeyMgmtCert,
		testutils.NewCertificate(func(_ *model.Certificate) {}),
		sysFailed,
		sys,
	)

	clientData := &auth.ClientData{
		Identifier: authClient.Identifier,
		Groups:     []string{authClient.Group.IAMIdentifier},
	}

	privateKey, ok := keyStorage.GetPrivateKey(0)
	assert.True(t, ok, "test key should exist")
	headers := testutils.NewSignedBusinessUserDataHeaders(t, clientData, privateKey, 0)

	notAllowedClientData := &auth.ClientData{
		Identifier: authClient.Identifier,
		Groups:     []string{uuid.NewString()},
	}
	headersNotAllowed := testutils.NewSignedBusinessUserDataHeaders(t, notAllowedClientData, privateKey, 0)

	tests := []struct {
		name              string
		keyID             string
		input             cmkapi.KeyPatch
		headers           http.Header
		expectedStatus    int
		expectedName      string
		expectedDesc      string
		expectedErrorCode string
		workflowEnable    bool
	}{
		{
			name:  "T400KeyUPDATESuccess",
			keyID: key.ID.String(),
			input: cmkapi.KeyPatch{
				Description: new("updated description"),
				Name:        new("updated-key"),
				Enabled:     new(true),
			},
			expectedStatus: http.StatusOK,
			expectedName:   "updated-key",
			expectedDesc:   "updated description",
		},
		{
			name:  "T400KeyUPDATESuccessDisable",
			keyID: key.ID.String(),
			input: cmkapi.KeyPatch{
				Description: new("updated description"),
				Name:        new("updated-key"),
				Enabled:     new(false),
			},
			expectedStatus: http.StatusOK,
			expectedName:   "updated-key",
			expectedDesc:   "updated description",
		},
		{
			name:  "T400KeyUPDATESuccessEnable",
			keyID: key.ID.String(),
			input: cmkapi.KeyPatch{
				Description: new("updated description"),
				Name:        new("updated-key"),
				Enabled:     new(true),
			},
			expectedStatus: http.StatusOK,
			expectedName:   "updated-key",
			expectedDesc:   "updated description",
		},
		{
			name:  "T401KeyUPDATEInvalidId",
			keyID: "invalid-key-id",
			input: cmkapi.KeyPatch{
				Description: new("updated description"),
				Name:        new("updated-key"),
				Enabled:     new(true),
			},
			expectedStatus: http.StatusBadRequest,
			expectedName:   "",
			expectedDesc:   "",
		},
		{
			name:  "T402KeyUPDATENotFound",
			keyID: uuid.New().String(),
			input: cmkapi.KeyPatch{
				Description: new("updated description"),
				Name:        new("updated-key"),
				Enabled:     new(true),
			},
			expectedStatus: http.StatusNotFound,
			expectedName:   "",
			expectedDesc:   "",
		},
		{
			name:  "Should code 403 on management role update on enabled key",
			keyID: key.ID.String(),
			input: cmkapi.KeyPatch{
				AccessDetails: &cmkapi.KeyAccessDetails{
					Management: &cmkapi.KeyAccessDetailsRegion{
						AdditionalProperties: map[string]any{
							"a": "b",
						},
					},
				},
			},
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:  "Should code 200 on management role update on pending registration key",
			keyID: keyPendingRegistration.ID.String(),
			input: cmkapi.KeyPatch{
				AccessDetails: &cmkapi.KeyAccessDetails{
					Management: &cmkapi.KeyAccessDetailsRegion{
						AdditionalProperties: map[string]any{
							"AccountID": "111111111",
							"UserID":    "111111111",
						},
					},
				},
			},
			expectedStatus: http.StatusOK,
			expectedName:   keyPendingRegistration.Name,
			expectedDesc:   keyPendingRegistration.Description,
		},
		{
			name:  "Should code 403 on non editable crypto region",
			keyID: key.ID.String(),
			input: cmkapi.KeyPatch{
				AccessDetails: &cmkapi.KeyAccessDetails{
					Crypto: &map[string]cmkapi.KeyAccessDetailsRegion{
						regionNonEditable: {
							AdditionalProperties: map[string]any{
								"key": "value",
							},
						},
					},
				},
			},
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:  "Should 200 on valid crypto access data update",
			keyID: hyokKey.ID.String(),
			input: cmkapi.KeyPatch{
				Description: new("updated description"),
				Name:        new("updated-hyok-key"),
				AccessDetails: &cmkapi.KeyAccessDetails{
					Crypto: &map[string]cmkapi.KeyAccessDetailsRegion{
						regionEditable: {
							AdditionalProperties: map[string]any{
								"key": "value",
							},
						},
						"new-region": {
							AdditionalProperties: map[string]any{
								"key": "value",
							},
						},
					},
				},
			},
			expectedStatus: http.StatusOK,
			expectedName:   "updated-hyok-key",
			expectedDesc:   "updated description",
		},
		{
			name:  "Should 400 when update primary key and workflow is required",
			keyID: key.ID.String(),
			input: cmkapi.KeyPatch{
				IsPrimary: new(true),
			},
			expectedStatus: http.StatusBadRequest,
			workflowEnable: true,
		},
		{
			name:  "Should 400 on byok state update and workflow is required",
			keyID: key.ID.String(),
			input: cmkapi.KeyPatch{
				Enabled:   new(true),
				IsPrimary: new(true),
			},
			expectedStatus: http.StatusBadRequest,
			workflowEnable: true,
		},
		{
			name:  "Should 400 INVALID_KEY_STATE on primary PENDING_IMPORT enable despite workflow",
			keyID: pendingKey.ID.String(),
			input: cmkapi.KeyPatch{
				Enabled: new(true),
			},
			expectedStatus:    http.StatusBadRequest,
			expectedErrorCode: "INVALID_KEY_STATE",
			workflowEnable:    true,
		},
		{
			name:              "should not update when no group permission",
			keyID:             key.ID.String(),
			input:             cmkapi.KeyPatch{Name: new("new-name")},
			headers:           headersNotAllowed,
			expectedStatus:    http.StatusForbidden,
			expectedErrorCode: "FORBIDDEN",
		},
		{
			name:  "Should 400 INVALID_ACCESS_DATA on invalid crypto",
			keyID: hyokKeyInvalidMgmt.ID.String(),
			input: cmkapi.KeyPatch{
				AccessDetails: &cmkapi.KeyAccessDetails{
					Crypto: &map[string]cmkapi.KeyAccessDetailsRegion{
						regionEditable: {
							AdditionalProperties: map[string]any{
								"key": "value",
							},
						},
					},
				},
			},
			expectedStatus:    http.StatusBadRequest,
			expectedErrorCode: "INVALID_ACCESS_DATA",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.workflowEnable {
				// Enable workflow by re-upserting the config
				testutils.WriteTenantConfig(ctx, t, r, testutils.NewWorkflowConfig(func(wc *model.WorkflowConfig) {
					wc.Enabled = true // Enable workflow requirement
				}))
			}
			reqHeaders := headers
			if tt.headers != nil {
				reqHeaders = tt.headers
			}

			w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
				Method:   http.MethodPatch,
				Endpoint: "/keys/" + tt.keyID,
				Tenant:   tenant,
				Body:     testutils.WithJSON(t, tt.input),
				Headers:  reqHeaders,
			})

			assert.Equal(t, tt.expectedStatus, w.Code)

			if tt.expectedStatus == http.StatusOK {
				response := testutils.GetJSONBody[cmkapi.Key](t, w)
				assert.Equal(t, tt.expectedName, response.Name)
				assert.Equal(t, tt.expectedDesc, *response.Description)
			}

			if tt.expectedErrorCode != "" {
				response := testutils.GetJSONBody[cmkapi.ErrorMessage](t, w)
				assert.Equal(t, tt.expectedErrorCode, response.Error.Code)
			}
		})
	}
}

func TestKeyControllerGetImportParams(t *testing.T) {
	t.Parallel()

	db, sv, tenant, keyStorage, _ := startAPIKeys(t)
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	r := sql.NewRepository(db)

	authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())

	keyConfigID := uuid.New()
	// Create a BYOK key and import params in the database
	key := testutils.NewKey(func(k *model.Key) {
		k.KeyType = cmkapi.KeyTypeBYOK
		k.State = cmkapi.KeyStatePENDINGIMPORT
		k.KeyConfigurationID = keyConfigID
	})

	importParams := testutils.NewImportParams(func(ip *model.ImportParams) {
		ip.PublicKeyPEM = key.Name
		ip.KeyID = key.ID
	})

	byokEnabled := testutils.NewKey(func(k *model.Key) {
		k.KeyType = cmkapi.KeyTypeBYOK
		k.State = cmkapi.KeyStateENABLED
		k.KeyConfigurationID = keyConfigID
	})

	sysManagedKey := testutils.NewKey(func(_ *model.Key) {})

	hyokKey := testutils.NewKey(func(k *model.Key) {
		k.KeyType = cmkapi.KeyTypeHYOK
		k.KeyConfigurationID = keyConfigID
	})

	kc := testutils.NewKeyConfig(func(kc *model.KeyConfiguration) {
		kc.ID = keyConfigID
	}, testutils.WithAuthBusinessUserDataKC(authClient))

	testutils.CreateTestEntities(
		ctx,
		t,
		r,
		kc,
		key,
		byokEnabled,
		sysManagedKey,
		hyokKey,
		importParams,
		keystore,
		keystoreDefaultCert,
		keystoreKeyMgmtCert,
	)

	clientData := &auth.ClientData{
		Identifier: authClient.Identifier,
		Groups:     []string{authClient.Group.IAMIdentifier},
	}

	privateKey, ok := keyStorage.GetPrivateKey(0)
	assert.True(t, ok, "test key should exist")
	headers := testutils.NewSignedBusinessUserDataHeaders(t, clientData, privateKey, 0)

	t.Run("GetImportParamsSuccess", func(t *testing.T) {
		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodGet,
			Endpoint: fmt.Sprintf("/keys/%s/importParams", key.ID.String()),
			Tenant:   tenant,
			Headers:  headers,
		})

		assert.Equal(t, http.StatusOK, w.Code)

		response := testutils.GetJSONBody[cmkapi.ImportParams](t, w)

		assert.Equal(t, key.Name, *response.PublicKey)
		assert.EqualValues(t, "CKM_RSA_AES_KEY_WRAP", response.WrappingAlgorithm.Name)
		assert.EqualValues(t, "SHA256", response.WrappingAlgorithm.HashFunction)
	})
	t.Run("GetImportParamsUnknownReplicaRegion", func(t *testing.T) {
		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method: http.MethodGet, Endpoint: fmt.Sprintf("/keys/%s/importParams?region=unknown", key.ID),
			Tenant: tenant, Headers: headers,
		})
		assert.Equal(t, http.StatusBadRequest, w.Code)
		response := testutils.GetJSONBody[cmkapi.ErrorMessage](t, w)
		assert.Equal(t, "INVALID_REPLICA_REGION", response.Error.Code)
	})

	t.Run("GetImportParamsInvalidKeyTypeHYOK", func(t *testing.T) {
		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodGet,
			Endpoint: fmt.Sprintf("/keys/%s/importParams", hyokKey.ID.String()),
			Tenant:   tenant,
			Headers:  headers,
		})
		assert.Equal(t, http.StatusBadRequest, w.Code)

		response := testutils.GetJSONBody[cmkapi.ErrorMessage](t, w)

		assert.Equal(t, "INVALID_ACTION_FOR_KEY_TYPE", response.Error.Code)
		assert.Equal(
			t, "The action cannot be performed for the key type. Only BYOK keys can get import parameters.",
			response.Error.Message,
		)
	})

	t.Run("GetImportParamsInvalidKeyState", func(t *testing.T) {
		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodGet,
			Endpoint: fmt.Sprintf("/keys/%s/importParams", byokEnabled.ID.String()),
			Tenant:   tenant,
			Headers:  headers,
		})

		assert.Equal(t, http.StatusBadRequest, w.Code)

		response := testutils.GetJSONBody[cmkapi.ErrorMessage](t, w)

		assert.Equal(t, "INVALID_KEY_STATE", response.Error.Code)
		assert.Equal(t, "Key must be in PENDING_IMPORT state",
			response.Error.Message)
	})

	t.Run("GetImportParamsInvalidId", func(t *testing.T) {
		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodGet,
			Endpoint: "/keys/a/importParams",
			Tenant:   tenant,
			Headers:  headers,
		})

		assert.Equal(t, http.StatusBadRequest, w.Code)
	})

	t.Run("GetImportParamsNotFound", func(t *testing.T) {
		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodGet,
			Endpoint: fmt.Sprintf("/keys/%s/importParams", uuid.New()),
			Tenant:   tenant,
			Headers:  headers,
		})
		assert.Equal(t, http.StatusNotFound, w.Code)
	})

	t.Run("GetImportParamsDBError", func(t *testing.T) {
		forced := testutils.NewDBErrorForced(db, ErrForced)

		forced.Register()
		defer forced.Unregister()

		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodGet,
			Endpoint: fmt.Sprintf("/keys/%s/importParams", key.ID.String()),
			Tenant:   tenant,
			Headers:  headers,
		})
		assert.Equal(t, http.StatusInternalServerError, w.Code)
	})
}

func TestKeyControllerImportKeyMaterial(t *testing.T) {
	t.Parallel()

	db, sv, tenant, keyStorage, provider := startAPIKeys(t)
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	r := sql.NewRepository(db)

	authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())

	keyConfig := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {},
		testutils.WithAuthBusinessUserDataKC(authClient))

	providerKey, err := provider.CreateKey(t.Context(), &keymanagement.CreateKeyRequest{
		KeyType: keymanagement.HYOK,
	})
	assert.NoError(t, err)

	key := testutils.NewKey(func(k *model.Key) {
		k.KeyType = cmkapi.KeyTypeBYOK
		k.State = cmkapi.KeyStatePENDINGIMPORT
		k.NativeID = &providerKey.KeyID
		k.KeyConfigurationID = keyConfig.ID
	})

	paramsJSON, err := json.Marshal(testutils.ValidKeystoreAccountInfo)
	assert.NoError(t, err)

	importParams := model.ImportParams{
		KeyID:              key.ID,
		PublicKeyPEM:       "test-public-key",
		WrappingAlg:        "CKM_RSA_AES_KEY_WRAP",
		HashFunction:       "SHA256",
		ProviderParameters: paramsJSON,
	}

	testutils.CreateTestEntities(
		ctx,
		t,
		r,
		keyConfig,
		key,
		&importParams,
		keystore,
		keystoreDefaultCert,
		keystoreKeyMgmtCert,
	)

	clientData := &auth.ClientData{
		Identifier: authClient.Identifier,
		Groups:     []string{authClient.Group.IAMIdentifier},
	}

	privateKey, ok := keyStorage.GetPrivateKey(0)
	assert.True(t, ok, "test key should exist")
	headers := testutils.NewSignedBusinessUserDataHeaders(t, clientData, privateKey, 0)

	t.Run("ImportKeyMaterialSuccess", func(t *testing.T) {
		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodPost,
			Endpoint: fmt.Sprintf("/keys/%s/importKeyMaterial", key.ID.String()),
			Tenant:   tenant,
			Body: testutils.WithJSON(t, cmkapi.KeyImport{
				WrappedKeyMaterial: base64.StdEncoding.EncodeToString([]byte("test-wrapped-key-material")),
			}),
			Headers: headers,
		})

		assert.Equal(t, http.StatusCreated, w.Code)
	})
	t.Run("ImportReplicaKeyMaterialResponse", func(t *testing.T) {
		primary := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
			k.NativeID = &providerKey.KeyID
			k.State = cmkapi.KeyStateENABLED
			k.Region = "eu-west-1"
		})
		providerReplica, err := provider.CreateKey(t.Context(), &keymanagement.CreateKeyRequest{KeyType: keymanagement.BYOK})
		require.NoError(t, err)
		replica := testutils.NewReplicaKey(func(r *model.ReplicaKey) {
			r.KeyID, r.NativeID, r.Region = primary.ID, providerReplica.KeyID, "eu-central-1"
		})
		require.NotEqual(t, primary.Region, replica.Region)
		testutils.CreateTestEntities(ctx, t, r, primary, replica)
		params := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodGet,
			Endpoint: fmt.Sprintf("/keys/%s/importParams?region=%s", primary.ID, replica.Region),
			Tenant:   tenant, Headers: headers,
		})
		require.Equal(t, http.StatusOK, params.Code)
		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodPost,
			Endpoint: fmt.Sprintf("/keys/%s/importKeyMaterial", primary.ID),
			Tenant:   tenant, Headers: headers,
			Body: testutils.WithJSON(t, cmkapi.KeyImport{WrappedKeyMaterial: "dGVzdA==", Region: &replica.Region}),
		})
		require.Equal(t, http.StatusCreated, w.Code)
		response := testutils.GetJSONBody[cmkapi.Key](t, w)
		assert.Equal(t, &primary.Region, response.Region)
		require.NotNil(t, response.Replicas)
		require.Len(t, *response.Replicas, 1)
		assert.Equal(t, replica.Region, (*response.Replicas)[0].Region)
		assert.Equal(t, replica.NativeID, (*response.Replicas)[0].NativeID)
	})
	t.Run("ImportKeyMaterialUnknownReplicaRegion", func(t *testing.T) {
		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method: http.MethodPost, Endpoint: fmt.Sprintf("/keys/%s/importKeyMaterial", key.ID),
			Tenant: tenant, Headers: headers,
			Body: testutils.WithJSON(t, cmkapi.KeyImport{WrappedKeyMaterial: "dGVzdA==", Region: new("unknown")}),
		})
		assert.Equal(t, http.StatusBadRequest, w.Code)
		response := testutils.GetJSONBody[cmkapi.ErrorMessage](t, w)
		assert.Equal(t, "INVALID_REPLICA_REGION", response.Error.Code)
	})

	t.Run("ImportKeyMaterialFailedEmptyKeyMaterial", func(t *testing.T) {
		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodPost,
			Endpoint: fmt.Sprintf("/keys/%s/importKeyMaterial", key.ID.String()),
			Tenant:   tenant,
			Body: testutils.WithJSON(t, cmkapi.KeyImport{
				WrappedKeyMaterial: "",
			}),
			Headers: headers,
		})
		assert.Equal(t, http.StatusBadRequest, w.Code)

		response := testutils.GetJSONBody[cmkapi.ErrorMessage](t, w)

		assert.Equal(t, "IMPORT_KEY_MATERIAL", response.Error.Code)
		assert.Equal(t, "Key material cannot be empty.", response.Error.Message)
	})

	t.Run("ImportKeyMaterialFailedNonBase64KeyMaterial", func(t *testing.T) {
		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodPost,
			Endpoint: fmt.Sprintf("/keys/%s/importKeyMaterial", key.ID.String()),
			Tenant:   tenant,
			Body: testutils.WithJSON(t, cmkapi.KeyImport{
				WrappedKeyMaterial: "non-base64-key-material",
			}),
			Headers: headers,
		})

		assert.Equal(t, http.StatusBadRequest, w.Code)

		response := testutils.GetJSONBody[cmkapi.ErrorMessage](t, w)
		assert.Equal(t, "IMPORT_KEY_MATERIAL", response.Error.Code)
		assert.Equal(t, "Key material must be base64 encoded.", response.Error.Message)
	})

	t.Run("ImportKeyMaterialFailedNoImportParams", func(t *testing.T) {
		byokNoImportParams := testutils.NewKey(func(k *model.Key) {
			k.Name = "byok-no-import-params"
			k.KeyType = cmkapi.KeyTypeBYOK
			k.State = cmkapi.KeyStatePENDINGIMPORT
			k.NativeID = new("arn:aws:kms:us-west-2:123456789012:key/12345678-90ab-cdef-6789-567890abcdef")
			k.KeyConfigurationID = keyConfig.ID
		})
		testutils.CreateTestEntities(ctx, t, r, byokNoImportParams)

		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodPost,
			Endpoint: fmt.Sprintf("/keys/%s/importKeyMaterial", byokNoImportParams.ID.String()),
			Tenant:   tenant,
			Body: testutils.WithJSON(t, cmkapi.KeyImport{
				WrappedKeyMaterial: base64.StdEncoding.EncodeToString([]byte("test-wrapped-key-material")),
			}),
			Headers: headers,
		})

		assert.Equal(t, http.StatusBadRequest, w.Code)

		response := testutils.GetJSONBody[cmkapi.ErrorMessage](t, w)
		assert.Equal(t, "IMPORT_KEY_MATERIAL", response.Error.Code)
		assert.Equal(t, "Import parameters missing or expired. Please request new import parameters.", response.Error.Message)
	})

	t.Run("ImportKeyMaterialFailedInvalidKeyTypeHYOK", func(t *testing.T) {
		hyokKey := testutils.NewKey(func(k *model.Key) {
			k.Name = "hyok-key"
			k.KeyType = cmkapi.KeyTypeHYOK
			k.KeyConfigurationID = keyConfig.ID
		})

		params := model.ImportParams{
			KeyID:              key.ID,
			PublicKeyPEM:       "test-public-key",
			WrappingAlg:        "CKM_RSA_AES_KEY_WRAP",
			HashFunction:       "SHA256",
			ProviderParameters: paramsJSON,
			Expires:            new(time.Now().Add(1 * time.Hour)),
		}

		testutils.CreateTestEntities(ctx, t, r, hyokKey, &params)
		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodPost,
			Endpoint: fmt.Sprintf("/keys/%s/importKeyMaterial", hyokKey.ID.String()),
			Tenant:   tenant,
			Body: testutils.WithJSON(t, cmkapi.KeyImport{
				WrappedKeyMaterial: base64.StdEncoding.EncodeToString([]byte("test-wrapped-key-material")),
			}),
			Headers: headers,
		})

		// Assert
		assert.Equal(t, http.StatusBadRequest, w.Code)

		response := testutils.GetJSONBody[cmkapi.ErrorMessage](t, w)
		assert.Equal(t, "INVALID_ACTION_FOR_KEY_TYPE", response.Error.Code)
		assert.Contains(t, response.Error.Message, "The action cannot be performed for the key type")
	})

	t.Run("ImportKeyMaterialFailedInvalidKeyState", func(t *testing.T) {
		// Prepare
		byokEnabled := testutils.NewKey(func(k *model.Key) {
			k.KeyType = cmkapi.KeyTypeBYOK
			k.State = cmkapi.KeyStateENABLED
			k.KeyConfigurationID = keyConfig.ID
		})

		testutils.CreateTestEntities(ctx, t, r, byokEnabled)

		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodPost,
			Endpoint: fmt.Sprintf("/keys/%s/importKeyMaterial", byokEnabled.ID.String()),
			Tenant:   tenant,
			Body: testutils.WithJSON(t, cmkapi.KeyImport{
				WrappedKeyMaterial: base64.StdEncoding.EncodeToString([]byte("test-wrapped-key-material")),
			}),
			Headers: headers,
		})

		// Assert
		assert.Equal(t, http.StatusBadRequest, w.Code)

		response := testutils.GetJSONBody[cmkapi.ErrorMessage](t, w)
		assert.Equal(t, "INVALID_KEY_STATE", response.Error.Code)
		assert.Equal(t, "Key must be in PENDING_IMPORT state", response.Error.Message)
	})

	t.Run("ImportKeyMaterialFailedInvalidKeyID", func(t *testing.T) {
		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodPost,
			Endpoint: fmt.Sprintf("/keys/%s/importKeyMaterial", "error"),
			Tenant:   tenant,
			Body: testutils.WithJSON(t, cmkapi.KeyImport{
				WrappedKeyMaterial: base64.StdEncoding.EncodeToString([]byte("test-wrapped-key-material")),
			}),
			Headers: headers,
		})

		assert.Equal(t, http.StatusBadRequest, w.Code)

		response := testutils.GetJSONBody[cmkapi.ErrorMessage](t, w)
		assert.Equal(t, "PARAMS_ERROR", response.Error.Code)
		assert.Contains(t, response.Error.Message, "Invalid format for parameter keyID")
	})

	t.Run("ImportKeyMaterialFailedNotFound", func(t *testing.T) {
		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodPost,
			Endpoint: fmt.Sprintf("/keys/%s/importKeyMaterial", uuid.NewString()),
			Tenant:   tenant,
			Body: testutils.WithJSON(t, cmkapi.KeyImport{
				WrappedKeyMaterial: base64.StdEncoding.EncodeToString([]byte("test-wrapped-key-material")),
			}),
			Headers: headers,
		})

		assert.Equal(t, http.StatusNotFound, w.Code)

		response := testutils.GetJSONBody[cmkapi.ErrorMessage](t, w)
		assert.Equal(t, "KEY_ID", response.Error.Code)
		assert.Equal(t, "Failed to get Key by KeyID", response.Error.Message)
	})

	t.Run("ImportKeyMaterialFailedDBError", func(t *testing.T) {
		forced := testutils.NewDBErrorForced(db, ErrForced)

		forced.Register()
		defer forced.Unregister()

		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodPost,
			Endpoint: fmt.Sprintf("/keys/%s/importKeyMaterial", uuid.NewString()),
			Tenant:   tenant,
			Body: testutils.WithJSON(t, cmkapi.KeyImport{
				WrappedKeyMaterial: base64.StdEncoding.EncodeToString([]byte("test-wrapped-key-material")),
			}),
			Headers: headers,
		})

		assert.Equal(t, http.StatusInternalServerError, w.Code)
	})

	t.Run("ImportKeyMaterialFailedDecryptionError", func(t *testing.T) {
		provider.WithImportKeyMaterialErr(keymanagement.ErrImportKeyMaterialFailed)
		defer provider.WithImportKeyMaterialErr(nil)

		keyForImport := testutils.NewKey(func(k *model.Key) {
			k.KeyType = cmkapi.KeyTypeBYOK
			k.State = cmkapi.KeyStatePENDINGIMPORT
			k.NativeID = &providerKey.KeyID
			k.KeyConfigurationID = keyConfig.ID
		})
		decryptionErrorImportParams := model.ImportParams{
			KeyID:              keyForImport.ID,
			PublicKeyPEM:       "test-public-key",
			WrappingAlg:        "CKM_RSA_AES_KEY_WRAP",
			HashFunction:       "SHA256",
			ProviderParameters: paramsJSON,
		}
		testutils.CreateTestEntities(ctx, t, r, keyForImport, &decryptionErrorImportParams)

		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodPost,
			Endpoint: fmt.Sprintf("/keys/%s/importKeyMaterial", keyForImport.ID.String()),
			Tenant:   tenant,
			Body: testutils.WithJSON(t, cmkapi.KeyImport{
				WrappedKeyMaterial: base64.StdEncoding.EncodeToString([]byte("test-wrapped-key-material")),
			}),
			Headers: headers,
		})

		assert.Equal(t, http.StatusBadRequest, w.Code)

		response := testutils.GetJSONBody[cmkapi.ErrorMessage](t, w)
		assert.Equal(t, "INVALID_WRAPPED_KEY_MATERIAL", response.Error.Code)
		assert.Equal(t, "Key material decryption failed: invalid or incorrectly wrapped key material, or the key material is wrapped with expired import parameters.", response.Error.Message)
	})
}

func TestKeyControllerPostKeys_KeyLimitExceeded(t *testing.T) {
	t.Parallel()

	db, tenants, dbCfg := testutils.NewTestDB(t, testutils.TestDBConfig{
		CreateDatabase: true,
	})

	keyStorage := testutils.NewTestSigningKeyStorage(t)
	pluginOp := testplugins.NewTestKeyManagement(true, true)
	apiCfg := config.Config{
		Database: dbCfg,
		Tenant:   config.Tenant{KeyLimit: 1},
		CryptoLayer: config.CryptoLayer{
			CertX509Trusts: commoncfg.SourceRef{
				Source: commoncfg.EmbeddedSourceValue,
				Value:  "[]",
			},
		},
	}
	apiCfg.FeatureFlags.Enabled = true
	sv := testutils.NewAPIServer(t, db, testutils.TestAPIServerConfig{
		Registry: testutils.NewTestPlugins(testplugins.WithKeyManagement(testplugins.Name, pluginOp)),
		Config:   apiCfg,
		Flags: testutils.NewTestFlagClient(map[string]bool{
			"enable_byok_" + strings.ToLower(testplugins.Name): true,
		}),
		EnableBusinessUserDataMW: true,
		SigningKeyStorage:        keyStorage,
	})
	tenant := tenants[0]
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	r := sql.NewRepository(db)

	authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())
	businessUserData := &auth.ClientData{
		Identifier: authClient.Identifier,
		Groups:     []string{authClient.Group.IAMIdentifier},
	}
	privateKey, ok := keyStorage.GetPrivateKey(0)
	require.True(t, ok)
	headers := testutils.NewSignedBusinessUserDataHeaders(t, businessUserData, privateKey, 0)

	keyConfig := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {},
		testutils.WithAuthBusinessUserDataKC(authClient))
	tenantDefaultCert := testutils.NewCertificate(func(_ *model.Certificate) {})
	testutils.CreateTestEntities(ctx, t, r, tenantDefaultCert, keyConfig, keystore, keystoreDefaultCert, keystoreKeyMgmtCert)

	makeKeyBody := func(name string) map[string]any {
		return map[string]any{
			"name":               name,
			"type":               cmkapi.KeyTypeBYOK,
			"keyConfigurationID": keyConfig.ID,
			"provider":           providerTest,
			"algorithm":          cmkapi.KeyAlgorithmAES256,
			"region":             "us-west-2",
		}
	}

	// First key creation should succeed.
	w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
		Method:   http.MethodPost,
		Endpoint: "/keys",
		Tenant:   tenant,
		Body:     testutils.WithJSON(t, makeKeyBody("key-one")),
		Headers:  headers,
	})
	assert.Equal(t, http.StatusCreated, w.Code)

	// Second key creation must be rejected because the limit (1) is reached.
	w = testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
		Method:   http.MethodPost,
		Endpoint: "/keys",
		Tenant:   tenant,
		Body:     testutils.WithJSON(t, makeKeyBody("key-two")),
		Headers:  headers,
	})
	assert.Equal(t, http.StatusConflict, w.Code)

	var response cmkapi.ErrorMessage
	err := json.Unmarshal(w.Body.Bytes(), &response)
	require.NoError(t, err)
	assert.Equal(t, "KEY_LIMIT_EXCEEDED", response.Error.Code)
}
