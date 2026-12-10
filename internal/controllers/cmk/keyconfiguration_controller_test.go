package cmk_test

import (
	"context"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/openkcm/common-sdk/pkg/auth"
	"github.com/openkcm/common-sdk/pkg/commoncfg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	cmkapi "github.com/openkcm/cmk/internal/api/cmk/generated"
	"github.com/openkcm/cmk/internal/config"
	"github.com/openkcm/cmk/internal/constants"
	"github.com/openkcm/cmk/internal/manager"
	"github.com/openkcm/cmk/internal/model"
	"github.com/openkcm/cmk/internal/multitenancy"
	"github.com/openkcm/cmk/internal/pluginregistry/service/api/identitymanagement"
	"github.com/openkcm/cmk/internal/repo"
	"github.com/openkcm/cmk/internal/repo/sql"
	"github.com/openkcm/cmk/internal/testutils"
	"github.com/openkcm/cmk/internal/testutils/testplugins"
	cmkcontext "github.com/openkcm/cmk/utils/context"
	"github.com/openkcm/cmk/utils/crypto"
)

func startAPIKeyConfig(t *testing.T, idmPlugin identitymanagement.IdentityManagement) (
	cmkapi.ServeMux,
	string,
	context.Context,
	*sql.ResourceRepository,
	*testutils.TestSigningKeyStorage,
) {
	t.Helper()
	db, tenants, dbCfg := testutils.NewTestDB(t, testutils.TestDBConfig{})

	tenant := tenants[0]

	keyStorage := testutils.NewTestSigningKeyStorage(t)

	sv := testutils.NewAPIServer(t, db, testutils.TestAPIServerConfig{
		Config:                   config.Config{Database: dbCfg},
		Registry:                 testutils.NewTestPlugins(testplugins.WithIdentityManagement(idmPlugin)),
		EnableBusinessUserDataMW: true,
		SigningKeyStorage:        keyStorage,
	})
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	r := sql.NewRepository(db)

	return sv, tenant, ctx, r, keyStorage
}

func signedHeadersFromClientMap(
	t *testing.T,
	keyStorage *testutils.TestSigningKeyStorage,
	clientMap map[any]any,
) http.Header {
	t.Helper()
	clientData, ok := clientMap[constants.BusinessUserData].(*auth.ClientData)
	require.True(t, ok, "client data should be present in client map")
	privateKey, keyOK := keyStorage.GetPrivateKey(0)
	require.True(t, keyOK, "test key should exist")
	return testutils.NewSignedBusinessUserDataHeaders(t, clientData, privateKey, 0)
}

func TestKeyConfigurationGetConfiguration(t *testing.T) {
	t.Parallel()

	idmPlugin := testplugins.NewTestIdentityManagement()
	sv, tenant, ctx, r, keyStorage := startAPIKeyConfig(t, idmPlugin)

	authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())

	keyConfigID := uuid.New()
	key := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfigID
	})
	keyConfig := testutils.NewKeyConfig(func(k *model.KeyConfiguration) {
		k.ID = keyConfigID
		k.PrimaryKeyID = &key.ID
	}, testutils.WithAuthBusinessUserDataKC(authClient), testutils.WithIDMPluginKC(idmPlugin))

	authClient2 := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())

	keyConfigID2 := uuid.New()
	key2 := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfigID2
	})
	keyConfig2 := testutils.NewKeyConfig(func(k *model.KeyConfiguration) {
		k.ID = keyConfigID2
		k.PrimaryKeyID = &key2.ID
	}, testutils.WithAuthBusinessUserDataKC(authClient2), testutils.WithIDMPluginKC(idmPlugin))

	keyConfig3 := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {},
		testutils.WithAuthBusinessUserDataKC(authClient), testutils.WithIDMPluginKC(idmPlugin))

	testutils.CreateTestEntities(ctx, t, r, key, key2, keyConfig, keyConfig2, keyConfig3)
	clientData := &auth.ClientData{
		Identifier: authClient.Identifier,
		Groups:     []string{authClient.Group.IAMIdentifier},
	}
	privateKey, ok := keyStorage.GetPrivateKey(0)
	assert.True(t, ok, "test key should exist")
	headers := testutils.NewSignedBusinessUserDataHeaders(t, clientData, privateKey, 0)

	grouplessClientData := &auth.ClientData{
		Identifier: uuid.NewString(),
		Groups:     []string{},
	}
	headersWithoutGroups := testutils.NewSignedBusinessUserDataHeaders(t, grouplessClientData, privateKey, 0)

	t.Run("Should get keyConfig", func(t *testing.T) {
		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodGet,
			Endpoint: "/keyConfigurations/" + keyConfig.ID.String(),
			Tenant:   tenant,
			Headers:  headers,
		})
		assert.Equal(t, http.StatusOK, w.Code)

		response := testutils.GetJSONBody[cmkapi.KeyConfiguration](t, w)

		assert.Equal(t, keyConfig.PrimaryKeyID, response.PrimaryKeyID)
		assert.Equal(t, keyConfig.Name, response.Name)
		assert.True(t, *response.CanConnectSystems)
	})

	t.Run("Should get keyConfigs with permissions", func(t *testing.T) {
		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodGet,
			Endpoint: "/keyConfigurations?$skip=0&$top=10&$count=true",
			Tenant:   tenant,
			Headers: signedHeadersFromClientMap(t, keyStorage, authClient.GetClientMap(
				testutils.WithAdditionalGroup(uuid.NewString()),
			)),
		})

		assert.Equal(t, http.StatusOK, w.Code)

		response := testutils.GetJSONBody[cmkapi.KeyConfigurationList](t, w)

		assert.Equal(t, 2, *response.Count)
	})

	t.Run("Should order keyConfigs by name", func(t *testing.T) {
		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodGet,
			Endpoint: "/keyConfigurations?$count=true&$orderby=name+desc",
			Tenant:   tenant,
			Headers: signedHeadersFromClientMap(t, keyStorage, authClient.GetClientMap(
				testutils.WithAdditionalGroup(uuid.NewString()),
			)),
		})

		assert.Equal(t, http.StatusOK, w.Code)
	})

	t.Run("Should fail on invalid orderby field", func(t *testing.T) {
		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodGet,
			Endpoint: "/keyConfigurations?$orderby=bogus",
			Tenant:   tenant,
			Headers: signedHeadersFromClientMap(t, keyStorage, authClient.GetClientMap(
				testutils.WithAdditionalGroup(uuid.NewString()),
			)),
		})

		assert.Equal(t, http.StatusBadRequest, w.Code)
	})

	t.Run("Should not get keyConfig without permissions", func(t *testing.T) {
		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodGet,
			Endpoint: "/keyConfigurations?$skip=0&$top=10&$count=true",
			Tenant:   tenant,
			Headers:  headersWithoutGroups,
		})

		assert.Equal(t, http.StatusForbidden, w.Code)
	})
}

func TestKeyConfigurationGetConfigurationsWithGroups(t *testing.T) {
	t.Parallel()

	idmPlugin := testplugins.NewTestIdentityManagement()
	sv, tenant, ctx, r, keyStorage := startAPIKeyConfig(t, idmPlugin)

	authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())

	keyConfigID := uuid.New()
	key := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfigID
	})
	keyConfig := testutils.NewKeyConfig(func(k *model.KeyConfiguration) {
		k.ID = keyConfigID
		k.PrimaryKeyID = &key.ID
	}, testutils.WithAuthBusinessUserDataKC(authClient), testutils.WithIDMPluginKC(idmPlugin))
	testutils.CreateTestEntities(ctx, t, r, key, keyConfig)

	t.Run("Should get keyConfig", func(t *testing.T) {
		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodGet,
			Endpoint: "/keyConfigurations?expandGroup=true",
			Tenant:   tenant,
			Headers: signedHeadersFromClientMap(t, keyStorage, authClient.GetClientMap(
				testutils.WithAdditionalGroup(uuid.NewString()),
			)),
		})
		assert.Equal(t, http.StatusOK, w.Code)

		response := testutils.GetJSONBody[cmkapi.KeyConfigurationList](t, w)

		assert.Equal(t, keyConfig.PrimaryKeyID, response.Value[0].PrimaryKeyID)
		assert.Equal(t, keyConfig.Name, response.Value[0].Name)
		assert.Equal(t, keyConfig.AdminGroupID, response.Value[0].AdminGroupID)

		assert.Equal(t, authClient.Group.ID, *response.Value[0].AdminGroup.Id)
		assert.Equal(t, authClient.Group.Name, response.Value[0].AdminGroup.Name)
		assert.Equal(t, string(constants.KeyAdminRole),
			string(response.Value[0].AdminGroup.Role))

		assert.True(t, *response.Value[0].CanConnectSystems)
	})
}

func TestKeyconfigurationControllerGetKeyconfigurationsPagination(t *testing.T) {
	t.Parallel()

	idmPlugin := testplugins.NewTestIdentityManagement()
	sv, tenant, ctx, r, keyStorage := startAPIKeyConfig(t, idmPlugin)

	authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())

	groups := make([]string, totalRecordCount)
	for i := range totalRecordCount {
		keyConfig := testutils.NewKeyConfig(func(kc *model.KeyConfiguration) {},
			testutils.WithAuthBusinessUserDataKC(authClient), testutils.WithIDMPluginKC(idmPlugin))
		testutils.CreateTestEntities(ctx, t, r, keyConfig)
		groups[i] = keyConfig.AdminGroup.IAMIdentifier
	}

	tests := []struct {
		name               string
		query              string
		count              bool
		expectedStatus     int
		expectedCount      int
		expectedTotalCount int
	}{
		{
			name:           "GETKeyConfigurationsPaginationDefaultValues",
			query:          "/keyConfigurations",
			count:          false,
			expectedStatus: http.StatusOK,
			expectedCount:  20,
		},
		{
			name:               "GETKeyConfigurationsPaginationDefaultValuesWithCount",
			query:              "/keyConfigurations?$count=true",
			count:              true,
			expectedStatus:     http.StatusOK,
			expectedCount:      20,
			expectedTotalCount: totalRecordCount,
		},
		{
			name:           "GETKeyConfigurationsPaginationTopZero",
			query:          "/keyConfigurations?$top=0",
			count:          false,
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:           "GETKeyConfigurationsPaginationTopZeroWithCount",
			query:          "/keyConfigurations?$top=0&$count=true",
			count:          true,
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:           "GETKeyConfigurationsPaginationOnlyTopParam",
			query:          "/keyConfigurations?$top=3",
			count:          false,
			expectedStatus: http.StatusOK,
			expectedCount:  3,
		},
		{
			name:               "GETKeyConfigurationsPaginationOnlyTopParamWithCount",
			query:              "/keyConfigurations?$top=3&$count=true",
			count:              true,
			expectedStatus:     http.StatusOK,
			expectedCount:      3,
			expectedTotalCount: totalRecordCount,
		},
		{
			name:           "GETKeyConfigurationsPaginationTopAndSkipParams",
			query:          "/keyConfigurations?$skip=0&$top=10",
			count:          false,
			expectedStatus: http.StatusOK,
			expectedCount:  10,
		},
		{
			name:               "GETKeyConfigurationsPaginationTopAndSkipParamsWithCount",
			query:              "/keyConfigurations?$skip=0&$top=10&$count=true",
			count:              true,
			expectedStatus:     http.StatusOK,
			expectedCount:      10,
			expectedTotalCount: totalRecordCount,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
				Method:   http.MethodGet,
				Endpoint: tt.query,
				Tenant:   tenant,
				Headers: signedHeadersFromClientMap(t, keyStorage, authClient.GetClientMap(
					testutils.WithAdditionalGroup(uuid.NewString()),
				)),
			})
			assert.Equal(t, tt.expectedStatus, w.Code)

			if tt.expectedCount < 1 {
				return
			}

			response := testutils.GetJSONBody[cmkapi.KeyConfigurationList](t, w)

			if tt.count {
				assert.Equal(t, tt.expectedTotalCount, *response.Count)
			}

			assert.Len(t, response.Value, tt.expectedCount)
			assert.Nil(t, response.Value[0].AdminGroup)
		})
	}
}

func TestKeyConfigurationController_PostKeyConfigurations(t *testing.T) {
	t.Parallel()

	expectedIdentifier := uuid.NewString()
	expectedEmail := "bob@"
	idmPlugin := testplugins.NewTestIdentityManagement(
		testplugins.WithUsers([]identitymanagement.User{
			{ID: expectedIdentifier, Email: expectedEmail},
		}),
	)
	sv, tenant, ctx, r, keyStorage := startAPIKeyConfig(t, idmPlugin)

	authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())
	type testCase struct {
		name              string
		input             cmkapi.KeyConfiguration
		expectedStatus    int
		expectedCode      string
		expectedBody      string
		additionalContext map[any]any
	}
	tests := []testCase{
		{
			name: "KeyConfigPOST_Failed_WithoutBusinessUserDataIdentifier",
			input: cmkapi.KeyConfiguration{
				Name:         "test-config",
				Description:  new("test-config"),
				AdminGroupID: authClient.Group.ID,
			},
			expectedStatus: http.StatusInternalServerError,
			expectedCode:   "NO_BUSINESS_DATA",
		},
		{
			name: "KeyConfigPOST_Success_WithBusinessUserDataUserGroups",
			input: cmkapi.KeyConfiguration{
				Name:         "test-config-2",
				Description:  new("test-config"),
				AdminGroupID: authClient.Group.ID,
			},
			additionalContext: map[any]any{
				constants.BusinessUserData: &auth.ClientData{
					Groups:     []string{"some-group", authClient.Group.IAMIdentifier},
					Identifier: expectedIdentifier,
					Email:      expectedEmail,
				},
				constants.UserType: constants.BusinessUser,
			},
			expectedStatus: http.StatusCreated,
			expectedBody:   "test-config-2",
		},
		{
			name: "KeyConfigPOST_Unauthorised_WithWrongBusinessUserDataUserGroups",
			input: cmkapi.KeyConfiguration{
				Name:         "test-config-2",
				Description:  new("test-config"),
				AdminGroupID: authClient.Group.ID,
			},
			additionalContext: testutils.GetInvalidClientMap(),
			expectedStatus:    http.StatusForbidden,
			expectedCode:      "FORBIDDEN",
			expectedBody:      "error",
		},
		{
			name: "KeyConfigPOST_Unauthorised_WithEmptyBusinessUserDataUserGroups",
			input: cmkapi.KeyConfiguration{
				Name:         "test-config-2",
				Description:  new("test-config"),
				AdminGroupID: authClient.Group.ID,
			},
			additionalContext: testutils.GetGrouplessClientMap(),
			expectedStatus:    http.StatusForbidden,
			expectedCode:      "ZERO_ROLES_NOT_ALLOWED",
			expectedBody:      "error",
		},
		{
			name: "KeyConfigPOST_MissingName",
			input: cmkapi.KeyConfiguration{
				Description:  new("test-config"),
				AdminGroupID: authClient.Group.ID,
			},
			expectedStatus:    http.StatusBadRequest,
			expectedBody:      "error",
			additionalContext: authClient.GetClientMap(),
		},
		{
			name: "KeyConfigPOST_EmptyName",
			input: cmkapi.KeyConfiguration{
				Name:         "",
				Description:  new("test-config"),
				AdminGroupID: authClient.Group.ID,
			},
			expectedStatus:    http.StatusBadRequest,
			expectedBody:      "error",
			additionalContext: authClient.GetClientMap(),
		},
		{
			name: "KeyConfigPOST_MissingAdminGroupID",
			input: cmkapi.KeyConfiguration{
				Name:        "",
				Description: new("test-config"),
			},
			expectedStatus:    http.StatusBadRequest,
			expectedBody:      "error",
			additionalContext: authClient.GetClientMap(),
		},
		{
			name: "KeyConfigPOST_NonExistentAdminGroupID",
			input: cmkapi.KeyConfiguration{
				Name:         "",
				Description:  new("test-config"),
				AdminGroupID: uuid.New(),
			},
			expectedStatus:    http.StatusBadRequest,
			expectedBody:      "error",
			additionalContext: authClient.GetClientMap(),
		},
		{
			name: "KeyConfigPOST_DuplicateName",
			input: cmkapi.KeyConfiguration{
				Name:         "test-config-2",
				Description:  new("test-config-2"),
				AdminGroupID: authClient.Group.ID,
			},
			additionalContext: authClient.GetClientMap(
				testutils.WithAdditionalGroup(uuid.NewString()),
			),
			expectedStatus: http.StatusConflict,
			expectedCode:   "UNIQUE_ERROR",
			expectedBody:   "error",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var headers http.Header
			if tt.additionalContext != nil {
				headers = signedHeadersFromClientMap(t, keyStorage, tt.additionalContext)
			}

			w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
				Method:   http.MethodPost,
				Endpoint: "/keyConfigurations",
				Tenant:   tenant,
				Body:     testutils.WithJSON(t, tt.input),
				Headers:  headers,
			})
			assert.Equal(t, tt.expectedStatus, w.Code)
			body := w.Body.String()
			assert.Contains(t, body, tt.expectedBody)

			if w.Code == http.StatusCreated {
				assert.Contains(t, body, expectedIdentifier)
			}

			if tt.expectedCode != "" {
				response := testutils.GetJSONBody[cmkapi.ErrorMessage](t, w)
				assert.Equal(t, tt.expectedCode, response.Error.Code)
			}
		})
	}
}

func TestKeyConfigurationController_UpdateByID(t *testing.T) {
	t.Parallel()

	idmPlugin := testplugins.NewTestIdentityManagement()
	sv, tenant, ctx, r, keyStorage := startAPIKeyConfig(t, idmPlugin)
	newAdminGroupID := uuid.New()

	authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())

	key := testutils.NewKey(func(_ *model.Key) {})

	keyConfig := testutils.NewKeyConfig(func(k *model.KeyConfiguration) {
		k.PrimaryKeyID = new(key.ID)
	}, testutils.WithAuthBusinessUserDataKC(authClient), testutils.WithIDMPluginKC(idmPlugin))
	existingKeyConfig := testutils.NewKeyConfig(func(k *model.KeyConfiguration) {
		k.Name = "existing-config"
	}, testutils.WithAuthBusinessUserDataKC(authClient), testutils.WithIDMPluginKC(idmPlugin))

	testutils.CreateTestEntities(ctx, t, r, key, keyConfig, existingKeyConfig)

	type testCase struct {
		name              string
		keyConfigID       string
		inputJSON         string
		expectedStatus    int
		expectedBody      string
		expectedCode      string
		additionalContext map[any]any
		validate          func(*testing.T, *httptest.ResponseRecorder)
	}

	tests := []testCase{
		{
			name:        "KeyConfigPATCH_Success_WithoutBusinessUserDataUserGroups (backward compatibility)",
			keyConfigID: keyConfig.ID.String(),
			inputJSON: `{
                "name": "updated-config",
                "description": "updated description"
            }`,
			expectedStatus:    http.StatusOK,
			expectedBody:      "updated-config",
			additionalContext: authClient.GetClientMap(),
			validate: func(t *testing.T, w *httptest.ResponseRecorder) {
				t.Helper()

				response := testutils.GetJSONBody[cmkapi.KeyConfiguration](t, w)
				assert.Equal(t, "updated-config", response.Name)
				assert.Equal(t, "updated description", *response.Description)
			},
		},
		{
			name:        "KeyConfigPATCH_NameOnly",
			keyConfigID: keyConfig.ID.String(),
			inputJSON: `{
                "name": "updated-name-only"
            }`,
			expectedStatus:    http.StatusOK,
			expectedBody:      "updated-name-only",
			additionalContext: authClient.GetClientMap(),
		},
		{
			name:        "KeyConfigPATCH_WithBusinessUserDataUserGroups",
			keyConfigID: keyConfig.ID.String(),
			inputJSON: `{
                "name": "updated-name-only-client-data"
            }`,
			expectedStatus: http.StatusOK,
			expectedBody:   "updated-name-only-client-data",
			additionalContext: authClient.GetClientMap(
				testutils.WithAdditionalGroup(uuid.NewString()),
			),
		},
		{
			name:        "KeyConfigPATCH_Unauthorised_WithWrongBusinessUserDataUserGroups",
			keyConfigID: keyConfig.ID.String(),
			inputJSON: `{
                "name": "updated-name-only-client-data"
            }`,
			expectedStatus:    http.StatusForbidden,
			expectedBody:      "error",
			expectedCode:      "FORBIDDEN",
			additionalContext: authClient.GetClientMap(testutils.WithOverriddenGroup(2)),
		},
		{
			name:        "KeyConfigPATCH_Unauthorised_WithEmptyBusinessUserDataUserGroups",
			keyConfigID: keyConfig.ID.String(),
			inputJSON: `{
                "name": "updated-name-only-client-data"
            }`,
			expectedStatus:    http.StatusForbidden,
			expectedBody:      "error",
			expectedCode:      "ZERO_ROLES_NOT_ALLOWED",
			additionalContext: testutils.GetGrouplessClientMap(),
		},
		{
			name:        "KeyConfigPATCH_DescriptionOnly",
			keyConfigID: keyConfig.ID.String(),
			inputJSON: `{
                "description": "updated description only"
            }`,
			expectedStatus:    http.StatusOK,
			expectedBody:      "updated description only",
			additionalContext: authClient.GetClientMap(),
		},
		{
			name:        "KeyConfigPATCH_EmptyName",
			keyConfigID: keyConfig.ID.String(),
			inputJSON: `{
                "name": ""
            }`,
			expectedStatus:    http.StatusBadRequest,
			expectedBody:      "error",
			additionalContext: authClient.GetClientMap(),
		},
		{
			name:        "KeyConfigPATCH_AdminGroupIDNotAllowed",
			keyConfigID: keyConfig.ID.String(),
			inputJSON: `{
                "name": "updated-config",
                "adminGroupID": "` + newAdminGroupID.String() + `"
            }`,
			expectedStatus: http.StatusBadRequest,
			expectedBody:   "error",
			validate: func(t *testing.T, _ *httptest.ResponseRecorder) {
				t.Helper()

				c := &model.KeyConfiguration{ID: keyConfig.ID}
				_, err := r.First(ctx, c, *repo.NewQuery())
				assert.NoError(t, err)
			},
			additionalContext: authClient.GetClientMap(),
		},
		{
			name:        "KeyConfigPATCH_NameConflict",
			keyConfigID: keyConfig.ID.String(),
			inputJSON: `{
                "name": "existing-config"
            }`,
			expectedStatus:    http.StatusConflict,
			expectedCode:      "UNIQUE_ERROR",
			expectedBody:      "error",
			additionalContext: authClient.GetClientMap(),
		},
		{
			name:        "KeyConfigPATCH_InvalidID",
			keyConfigID: "invalid-uuid",
			inputJSON: `{
                "name": "updated-config"
				"adminGroupID": "invalid-id"
            }`,
			expectedStatus: http.StatusBadRequest,
			expectedBody:   "error",
		},
		{
			name:        "KeyConfigPATCH_NotFound",
			keyConfigID: uuid.New().String(),
			inputJSON: `{
                "name": "updated-config"
            }`,
			expectedStatus:    http.StatusNotFound,
			expectedBody:      "error",
			additionalContext: authClient.GetClientMap(),
		},
		{
			name:        "KeyConfigPATCH_InvalidJSON",
			keyConfigID: keyConfig.ID.String(),
			inputJSON: `{
                "name": "updated-config",
                invalid json
            }`,
			expectedStatus:    http.StatusBadRequest,
			expectedBody:      "error",
			additionalContext: authClient.GetClientMap(),
		},
		{
			name:        "Should 403 when update primary key and workflow is required",
			keyConfigID: keyConfig.ID.String(),
			inputJSON: fmt.Sprintf(`{
                "primaryKeyID": "%s"
            }`, uuid.New()),
			expectedStatus:    http.StatusBadRequest,
			additionalContext: authClient.GetClientMap(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var headers http.Header
			if tt.additionalContext != nil {
				headers = signedHeadersFromClientMap(t, keyStorage, tt.additionalContext)
			}

			w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
				Method:   http.MethodPatch,
				Endpoint: "/keyConfigurations/" + tt.keyConfigID,
				Tenant:   tenant,
				Body:     testutils.WithString(t, tt.inputJSON),
				Headers:  headers,
			})

			assert.Equal(t, tt.expectedStatus, w.Code)
			assert.Contains(t, w.Body.String(), tt.expectedBody)

			if tt.expectedCode != "" {
				response := testutils.GetJSONBody[cmkapi.ErrorMessage](t, w)
				assert.Equal(t, tt.expectedCode, response.Error.Code)
			}

			if tt.validate != nil {
				tt.validate(t, w)
			}
		})
	}
}

func TestKeyConfigurationController_DeleteByID(t *testing.T) {
	t.Parallel()

	idmPlugin := testplugins.NewTestIdentityManagement()
	sv, tenant, ctx, r, keyStorage := startAPIKeyConfig(t, idmPlugin)

	authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())

	keyConfig := testutils.NewKeyConfig(func(k *model.KeyConfiguration) {},
		testutils.WithAuthBusinessUserDataKC(authClient))

	keyConfig2 := testutils.NewKeyConfig(func(k *model.KeyConfiguration) {},
		testutils.WithAuthBusinessUserDataKC(authClient))

	keyConfigWithSystems := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {},
		testutils.WithAuthBusinessUserDataKC(authClient))
	sys := testutils.NewSystem(func(s *model.System) {
		s.KeyConfigurationID = new(keyConfigWithSystems.ID)
	})

	testutils.CreateTestEntities(ctx, t, r, keyConfig, keyConfigWithSystems, sys, keyConfig2)

	type testCase struct {
		name              string
		configID          string
		expectedStatus    int
		expectedCode      string
		additionalContext map[any]any
	}

	tests := []testCase{
		{
			name:           "DeleteKeyConfig_Deny_WithoutBusinessUserDataUserGroups",
			configID:       keyConfig.ID.String(),
			expectedStatus: http.StatusInternalServerError,
			expectedCode:   "NO_BUSINESS_DATA",
		},
		{
			name:              "DeleteKeyConfig_Unauthorised_WithEmptyBusinessUserDataUserGroups",
			configID:          keyConfig2.ID.String(),
			expectedStatus:    http.StatusForbidden,
			expectedCode:      "ZERO_ROLES_NOT_ALLOWED",
			additionalContext: testutils.GetGrouplessClientMap(),
		},
		{
			name:              "DeleteKeyConfig_Unauthorised_WithWrongBusinessUserDataUserGroups",
			configID:          keyConfig2.ID.String(),
			expectedStatus:    http.StatusForbidden,
			expectedCode:      "FORBIDDEN",
			additionalContext: authClient.GetClientMap(testutils.WithOverriddenGroup(2)),
		},
		{
			name:           "DeleteKeyConfig_Authorised_WithBusinessUserDataUserGroups",
			configID:       keyConfig2.ID.String(),
			expectedStatus: http.StatusNoContent,
			additionalContext: authClient.GetClientMap(
				testutils.WithAdditionalGroup(uuid.NewString()),
			),
		},
		{
			name:           "DeleteKeyConfig_InvalidID",
			configID:       "invalid-id",
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:              "Should 400 on deletion with connected systems",
			configID:          keyConfigWithSystems.ID.String(),
			expectedStatus:    http.StatusBadRequest,
			additionalContext: authClient.GetClientMap(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var headers http.Header
			if tt.additionalContext != nil {
				headers = signedHeadersFromClientMap(t, keyStorage, tt.additionalContext)
			}

			w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
				Method:   http.MethodDelete,
				Endpoint: "/keyConfigurations/" + tt.configID,
				Tenant:   tenant,
				Headers:  headers,
			})

			assert.Equal(t, tt.expectedStatus, w.Code)

			if tt.expectedCode != "" {
				response := testutils.GetJSONBody[cmkapi.ErrorMessage](t, w)
				assert.Equal(t, tt.expectedCode, response.Error.Code)
			}
		})
	}
}

func TestKeyConfigurationController_GetByID(t *testing.T) {
	t.Parallel()

	idmPlugin := testplugins.NewTestIdentityManagement()
	sv, tenant, ctx, r, keyStorage := startAPIKeyConfig(t, idmPlugin)

	authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())

	keyConfig := testutils.NewKeyConfig(func(k *model.KeyConfiguration) {},
		testutils.WithAuthBusinessUserDataKC(authClient), testutils.WithIDMPluginKC(idmPlugin))

	testutils.CreateTestEntities(ctx, t, r, keyConfig)

	type testCase struct {
		name              string
		configID          string
		expectedStatus    int
		expectedCode      string
		additionalContext map[any]any
	}

	tests := []testCase{
		{
			name:              "GetKeyConfig_Success",
			configID:          keyConfig.ID.String(),
			expectedStatus:    http.StatusOK,
			additionalContext: authClient.GetClientMap(),
		},
		{
			name:           "GetKeyConfig_InvalidID",
			configID:       "invalid-uuid",
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:           "GetKeyConfig_Authorised_WithBusinessUserDataUserGroups",
			configID:       keyConfig.ID.String(),
			expectedStatus: http.StatusOK,
			additionalContext: authClient.GetClientMap(
				testutils.WithAdditionalGroup(uuid.NewString()),
			),
		},
		{
			name:              "GetKeyConfig_Unauthorised_WithEmptyBusinessUserDataUserGroups",
			configID:          keyConfig.ID.String(),
			expectedStatus:    http.StatusForbidden,
			expectedCode:      "ZERO_ROLES_NOT_ALLOWED",
			additionalContext: testutils.GetGrouplessClientMap(),
		},
		{
			name:              "GetKeyConfig_Unauthorised_WithWrongBusinessUserDataUserGroups",
			configID:          keyConfig.ID.String(),
			expectedStatus:    http.StatusForbidden,
			expectedCode:      "FORBIDDEN",
			additionalContext: authClient.GetClientMap(testutils.WithOverriddenGroup(2)),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var headers http.Header
			if tt.additionalContext != nil {
				headers = signedHeadersFromClientMap(t, keyStorage, tt.additionalContext)
			}

			w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
				Method:   http.MethodGet,
				Endpoint: "/keyConfigurations/" + tt.configID,
				Tenant:   tenant,
				Headers:  headers,
			})

			assert.Equal(t, tt.expectedStatus, w.Code)

			if tt.expectedCode != "" {
				response := testutils.GetJSONBody[cmkapi.ErrorMessage](t, w)
				assert.Equal(t, tt.expectedCode, response.Error.Code)
			} else if tt.expectedStatus == http.StatusOK {
				response := testutils.GetJSONBody[cmkapi.KeyConfiguration](t, w)
				assert.Equal(t, keyConfig.ID, *response.Id)
				assert.Equal(t, keyConfig.PrimaryKeyID, response.PrimaryKeyID)
				assert.Equal(t, keyConfig.Name, response.Name)
				assert.Equal(t, authClient.Group.ID, response.AdminGroupID)
				assert.Equal(t, authClient.Group.ID, *response.AdminGroup.Id)
				assert.Equal(t, authClient.Group.Name, response.AdminGroup.Name)
				assert.Equal(t, string(constants.KeyAdminRole), string(response.AdminGroup.Role))
			}
		})
	}
}

func TestAPIController_GetCertificates(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name                    string
		expectedStatus          int
		expectedError           string
		setupFunc               func(t *testing.T, db *multitenancy.DB, tenant string)
		expectedRecordCount     int
		expectedRootCA          string
		expectedSubject         model.CertificateSubject
		expectedType            string
		disableAuthzMW          bool
		disableHYOKCertAuth     bool
		expectedNotRequiredFlag bool
	}{
		{
			name:                "Success - Multiple OUs Certificate",
			expectedStatus:      http.StatusOK,
			expectedRecordCount: 1,
			expectedRootCA:      testutils.TestCertURL,
			expectedSubject: model.CertificateSubject{
				Locality:           []string{"LOCAL"},
				OrganizationalUnit: []string{"EXAMPLE OU1", "EXAMPLE OU2", "EXAMPLE OU3"},
				Organization:       []string{"EXAMPLE"},
				Country:            []string{"DE"},
				CommonName:         "myCert",
			},
			expectedType: "TENANT_DEFAULT",
			setupFunc: func(t *testing.T, db *multitenancy.DB, tenant string) {
				t.Helper()

				r := sql.NewRepository(db)
				privateKey, err := crypto.GeneratePrivateKey(manager.DefaultKeyBitSize)
				assert.NoError(t, err)

				ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)

				certPEM := testutils.CreateCertificatePEM(t, &x509.CertificateRequest{
					Subject: pkix.Name{
						Country:            []string{"DE"},
						Organization:       []string{"EXAMPLE_O"},
						OrganizationalUnit: []string{"EXAMPLE OU1", "EXAMPLE OU2", "EXAMPLE-OU3"},
						Locality:           []string{"LOCAL/CMK"},
						CommonName:         "myCert",
					},
				}, privateKey)

				cert := testutils.NewCertificate(func(c *model.Certificate) {
					c.CommonName = "myCert"
					c.CertPEM = string(certPEM)
					c.Purpose = model.CertificatePurposeHYOKManagement
				})

				err = r.Create(ctx, cert)
				require.NoError(t, err)
			},
		},
		{
			name:                "Success - Single OU Certificate",
			expectedStatus:      http.StatusOK,
			expectedRecordCount: 1,
			expectedRootCA:      testutils.TestCertURL,
			expectedSubject: model.CertificateSubject{
				Locality:           []string{"LOCAL"},
				OrganizationalUnit: []string{"EXAMPLE OU1"},
				Organization:       []string{"EXAMPLE"},
				Country:            []string{"DE"},
				CommonName:         "myCert",
			},
			expectedType: "TENANT_DEFAULT",
			setupFunc: func(t *testing.T, db *multitenancy.DB, tenant string) {
				t.Helper()

				r := sql.NewRepository(db)
				privateKey, err := crypto.GeneratePrivateKey(manager.DefaultKeyBitSize)
				assert.NoError(t, err)

				ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)

				certPEM := testutils.CreateCertificatePEM(t, &x509.CertificateRequest{
					Subject: pkix.Name{
						Country:            []string{"DE"},
						Organization:       []string{"EXAMPLE_O"},
						OrganizationalUnit: []string{"EXAMPLE OU1"},
						Locality:           []string{"LOCAL/CMK"},
						CommonName:         "myCert",
					},
				}, privateKey)

				cert := testutils.NewCertificate(func(c *model.Certificate) {
					c.CommonName = "singleOuCert"
					c.CertPEM = string(certPEM)
					c.Purpose = model.CertificatePurposeHYOKManagement
				})

				err = r.Create(ctx, cert)
				require.NoError(t, err)
			},
		},
		{
			name:                "Success - No OU Certificate",
			expectedStatus:      http.StatusOK,
			expectedRecordCount: 1,
			expectedRootCA:      testutils.TestCertURL,
			expectedSubject: model.CertificateSubject{
				Locality:           []string{"LOCAL"},
				OrganizationalUnit: []string{},
				Organization:       []string{"EXAMPLE"},
				Country:            []string{"DE"},
				CommonName:         "myCert",
			},
			expectedType: "TENANT_DEFAULT",
			setupFunc: func(t *testing.T, db *multitenancy.DB, tenant string) {
				t.Helper()

				r := sql.NewRepository(db)
				privateKey, err := crypto.GeneratePrivateKey(manager.DefaultKeyBitSize)
				assert.NoError(t, err)

				ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)

				certPEM := testutils.CreateCertificatePEM(t, &x509.CertificateRequest{
					Subject: pkix.Name{
						Country:      []string{"DE"},
						Organization: []string{"EXAMPLE_O"},
						Locality:     []string{"LOCAL/CMK"},
						CommonName:   "myCert",
					},
				}, privateKey)

				cert := testutils.NewCertificate(func(c *model.Certificate) {
					c.CommonName = "noOuCert"
					c.CertPEM = string(certPEM)
					c.Purpose = model.CertificatePurposeHYOKManagement
				})

				err = r.Create(ctx, cert)
				require.NoError(t, err)
			},
		},
		{
			name: "Failed - Database error",
			setupFunc: func(t *testing.T, db *multitenancy.DB, _ string) {
				t.Helper()

				forced := testutils.NewDBErrorForced(db, ErrForced)
				forced.Register()
				t.Cleanup(func() {
					forced.Unregister()
				})
			},
			expectedStatus:      http.StatusForbidden,
			expectedError:       "FORBIDDEN",
			expectedRecordCount: 0,
			disableAuthzMW:      true,
		},
		{
			name:                    "Success - DisableHYOKCertAuth",
			expectedStatus:          http.StatusOK,
			expectedRecordCount:     0,
			disableHYOKCertAuth:     true,
			expectedNotRequiredFlag: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			subj := tt.expectedSubject
			cryptoCerts := []*model.ClientCertificate{
				{
					RootCA:  tt.expectedRootCA,
					Subject: subj,
					Name:    "crypto-1",
				},
			}
			bytes, err := yaml.Marshal(cryptoCerts)
			assert.NoError(t, err)

			db, sv, tenant, keyStorage := startAPIServerTenantConfig(t, testutils.TestAPIServerConfig{
				Config: config.Config{
					CryptoLayer: config.CryptoLayer{
						CertX509Trusts: commoncfg.SourceRef{
							Source: commoncfg.EmbeddedSourceValue,
							Value:  string(bytes),
						},
					},
					Certificates: config.Certificates{
						RootCertURL:         testutils.TestCertURL,
						DisableHYOKCertAuth: tt.disableHYOKCertAuth,
					},
				},
			})

			r := sql.NewRepository(db)
			ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)

			key1 := testutils.NewKey(func(_ *model.Key) {})

			authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())
			headers := signedHeadersFromClientMap(t, keyStorage, authClient.GetClientMap())

			keyconfig := testutils.NewKeyConfig(func(c *model.KeyConfiguration) {
				c.PrimaryKeyID = &key1.ID
			}, testutils.WithAuthBusinessUserDataKC(authClient))

			testutils.CreateTestEntities(ctx, t, r, key1, keyconfig)

			if tt.setupFunc != nil {
				tt.setupFunc(t, db, tenant)
			}

			w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
				Method:   http.MethodGet,
				Endpoint: fmt.Sprintf("/keyConfigurations/%s/certificates", uuid.NewString()),
				Tenant:   tenant,
				Headers:  headers,
			})
			assert.Equal(t, tt.expectedStatus, w.Code)

			if tt.expectedStatus == http.StatusOK {
				response := testutils.GetJSONBody[cmkapi.ClientCertificates](t, w)
				assert.Equal(t, tt.expectedRecordCount, *response.TenantDefault.Count)
				if tt.expectedNotRequiredFlag {
					assert.Equal(t, new(true), response.NotRequiredForHYOK)
				}
			} else {
				response := testutils.GetJSONBody[cmkapi.ErrorMessage](t, w)
				assert.Equal(t, tt.expectedError, response.Error.Code)
			}
		})
	}
}
