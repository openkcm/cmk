package cmk_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/openkcm/common-sdk/pkg/auth"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	systemgrpc "github.com/openkcm/api-sdk/proto/kms/api/cmk/registry/system/v1"

	cmkapi "github.com/openkcm/cmk/internal/api/cmk/generated"
	"github.com/openkcm/cmk/internal/apierrors"
	"github.com/openkcm/cmk/internal/clients/registry/systems"
	"github.com/openkcm/cmk/internal/config"
	"github.com/openkcm/cmk/internal/model"
	"github.com/openkcm/cmk/internal/multitenancy"
	"github.com/openkcm/cmk/internal/pluginregistry/service/api/identitymanagement"
	"github.com/openkcm/cmk/internal/repo"
	"github.com/openkcm/cmk/internal/repo/sql"
	"github.com/openkcm/cmk/internal/testutils"
	"github.com/openkcm/cmk/internal/testutils/testplugins"
	cmkcontext "github.com/openkcm/cmk/utils/context"
)

var ErrForced = errors.New("forced")

func startAPISystems(t *testing.T, cfg testutils.TestAPIServerConfig) (*multitenancy.DB, cmkapi.ServeMux, string, *testutils.TestSigningKeyStorage) {
	t.Helper()

	db, tenants, dbCfg := testutils.NewTestDB(t, testutils.TestDBConfig{})

	cfg.Config.Database = dbCfg
	cfg.EnableBusinessUserDataMW = true

	keyStorage := testutils.NewTestSigningKeyStorage(t)
	cfg.SigningKeyStorage = keyStorage

	sv := testutils.NewAPIServer(t, db, cfg)
	return db, sv, tenants[0], keyStorage
}

func TestGetSystems_WithInvalidKeyConfigurationID(t *testing.T) {
	t.Parallel()

	db, sv, tenant, keyStorage := startAPISystems(t, testutils.TestAPIServerConfig{})
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	r := sql.NewRepository(db)

	authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())

	keyConfig := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {},
		testutils.WithAuthBusinessUserDataKC(authClient))

	testutils.CreateTestEntities(
		ctx,
		t,
		r,
		keyConfig,
	)

	clientData := &auth.ClientData{
		Identifier: authClient.Identifier,
		Groups:     []string{authClient.Group.IAMIdentifier},
	}

	privateKey, ok := keyStorage.GetPrivateKey(0)
	assert.True(t, ok, "test key should exist")
	headers := testutils.NewSignedBusinessUserDataHeaders(t, clientData, privateKey, 0)

	tests := []struct {
		name               string
		expectedStatus     int
		withKeyConfig      bool
		keyConfigurationID string
	}{
		{
			name:               "GetAllSystemsEmptyKeyConfigurationID",
			expectedStatus:     http.StatusBadRequest,
			keyConfigurationID: "",
		},
		{
			name:               "GetOneSystemsNonValidKeyConfigurationID",
			expectedStatus:     http.StatusBadRequest,
			keyConfigurationID: "test",
		},
		{
			name:               "GetOneSystemsNonExistingKeyConfigurationID",
			expectedStatus:     http.StatusNotFound,
			keyConfigurationID: uuid.New().String(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
				Method:   http.MethodGet,
				Endpoint: "/systems?$filter=keyConfigurationID eq '" + tt.keyConfigurationID + "'",
				Tenant:   tenant,
				Headers:  headers,
			})

			assert.Equal(t, tt.expectedStatus, w.Code)
		})
	}
}

func TestGetSystems_AdditionalProperties(t *testing.T) {
	t.Parallel()

	db, sv, tenant, keyStorage := startAPISystems(t, testutils.TestAPIServerConfig{
		Config: config.Config{
			ContextModels: config.ContextModels{
				System: config.System{
					OptionalProperties: map[string]config.SystemProperty{
						"test": {DisplayName: "test"},
					},
				},
			},
		},
	})
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	r := sql.NewRepository(db)

	authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())

	keyConfig := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {},
		testutils.WithAuthBusinessUserDataKC(authClient))

	systemWithProps := testutils.NewSystem(func(s *model.System) {
		s.Properties = map[string]string{
			"test": "test",
		}
	})
	systemWithoutProps := testutils.NewSystem(func(_ *model.System) {})

	testutils.CreateTestEntities(
		ctx,
		t,
		r,
		keyConfig,
		systemWithProps,
		systemWithoutProps,
	)

	clientData := &auth.ClientData{
		Identifier: authClient.Identifier,
		Groups:     []string{authClient.Group.IAMIdentifier},
	}

	privateKey, ok := keyStorage.GetPrivateKey(0)
	assert.True(t, ok, "test key should exist")
	headers := testutils.NewSignedBusinessUserDataHeaders(t, clientData, privateKey, 0)

	t.Run("Should not show properties field on system without properties", func(t *testing.T) {
		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodGet,
			Endpoint: fmt.Sprintf("/systems/%s", systemWithoutProps.ID),
			Tenant:   tenant,
			Headers:  headers,
		})

		assert.Equal(t, http.StatusOK, w.Code)

		response := testutils.GetJSONBody[cmkapi.System](t, w)
		assert.Nil(t, response.Properties)
	})

	t.Run("Should show properties field on system with properties", func(t *testing.T) {
		expected := &map[string]any{"test": "test"}
		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodGet,
			Endpoint: fmt.Sprintf("/systems/%s", systemWithProps.ID),
			Tenant:   tenant,
			Headers:  headers,
		})

		assert.Equal(t, http.StatusOK, w.Code)

		response := testutils.GetJSONBody[cmkapi.System](t, w)
		assert.Equal(t, expected, response.Properties)
	})
}

func TestGetSystems_WithKeyConfigurationID(t *testing.T) {
	t.Parallel()

	db, sv, tenant, keyStorage := startAPISystems(t, testutils.TestAPIServerConfig{})
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	r := sql.NewRepository(db)

	keyConfiguration3ID := new(uuid.New())

	authClient1 := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())
	authClient2 := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())

	keyConfig1 := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {},
		testutils.WithAuthBusinessUserDataKC(authClient1))
	keyConfig2 := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {},
		testutils.WithAuthBusinessUserDataKC(authClient2))
	keyConfig3 := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {},
		testutils.WithAuthBusinessUserDataKC(authClient2))
	systems1 := testutils.NewSystem(func(s *model.System) {
		s.KeyConfigurationID = new(keyConfig1.ID)
	})
	systems2 := testutils.NewSystem(func(s *model.System) {
		s.KeyConfigurationID = new(keyConfig2.ID)
	})
	systems3 := testutils.NewSystem(func(s *model.System) {
		s.TargetKeyConfigurationID = &keyConfig3.ID
	})

	testutils.CreateTestEntities(
		ctx,
		t,
		r,
		keyConfig1,
		keyConfig2,
		keyConfig3,
		systems1,
		systems2,
		systems3,
	)

	clientData := &auth.ClientData{
		Identifier: authClient1.Identifier,
		Groups:     []string{authClient1.Group.IAMIdentifier, authClient2.Group.IAMIdentifier},
	}

	privateKey, ok := keyStorage.GetPrivateKey(0)
	assert.True(t, ok, "test key should exist")
	headers := testutils.NewSignedBusinessUserDataHeaders(t, clientData, privateKey, 0)

	tests := []struct {
		name                 string
		expectedStatus       int
		withKeyConfig        bool
		expectedSystemsCount int
		expectedSystems      []string
		expectedErrorCode    string
		filter               string
	}{
		{
			name:                 "Should get systems filtered by keyConfigID",
			expectedStatus:       http.StatusOK,
			expectedSystemsCount: 1,
			expectedSystems:      []string{systems1.Identifier},
			filter:               fmt.Sprintf("%v eq '%v'", "keyConfigurationID", keyConfig1.ID.String()),
		},
		{
			name:                 "Should get systems filtered by keyConfigName",
			expectedStatus:       http.StatusOK,
			expectedSystemsCount: 1,
			expectedSystems:      []string{systems1.Identifier},
			filter:               fmt.Sprintf("%v eq '%v'", "keyConfigurationName", keyConfig1.Name),
		},
		{
			name:                 "Should get systems filtered by targetKeyConfigurationID",
			expectedStatus:       http.StatusOK,
			expectedSystemsCount: 1,
			expectedSystems:      []string{systems3.Identifier},
			filter:               fmt.Sprintf("%v eq '%v'", "targetKeyConfigurationID", keyConfig3.ID.String()),
		},
		{
			name:                 "Should error on getting systems filtered by non-existing keyConfigID",
			expectedStatus:       http.StatusNotFound,
			expectedSystemsCount: 0,
			expectedSystems:      []string{},
			expectedErrorCode:    "KEY_CONFIGURATION_NOT_FOUND",
			filter:               fmt.Sprintf("%v eq '%v'", "keyConfigurationID", keyConfiguration3ID.String()),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			url := fmt.Sprintf("/systems?$count=true&$filter=%v", tt.filter)

			w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
				Method:   http.MethodGet,
				Endpoint: url,
				Tenant:   tenant,
				Headers:  headers,
			})

			assert.Equal(t, tt.expectedStatus, w.Code)

			if tt.expectedStatus != w.Code {
				return
			}

			if tt.expectedStatus == http.StatusOK {
				response := testutils.GetJSONBody[cmkapi.SystemList](t, w)

				if len(tt.expectedSystems) != 0 {
					assert.NotEmpty(t, response.Value)
				}

				assert.Equal(t, tt.expectedSystemsCount, *response.Count)

				systems := response.Value
				assert.Len(t, systems, tt.expectedSystemsCount)

				identifiers := make([]string, 0, len(systems))
				for _, sys := range systems {
					identifiers = append(identifiers, *sys.Identifier)
				}

				assert.ElementsMatch(t, tt.expectedSystems, identifiers)
			} else {
				response := testutils.GetJSONBody[cmkapi.ErrorMessage](t, w)
				assert.Equal(t, tt.expectedErrorCode, response.Error.Code)
			}
		})
	}
}

// TestAPIController_GetAllSystems tests the GetAllSystems function of SystemController
func TestAPIController_GetAllSystems(t *testing.T) {
	t.Parallel()

	db, sv, tenant, keyStorage := startAPISystems(t, testutils.TestAPIServerConfig{})
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	r := sql.NewRepository(db)

	authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())

	keyConfig := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {},
		testutils.WithAuthBusinessUserDataKC(authClient))

	system1 := testutils.NewSystem(func(_ *model.System) {})
	system2 := testutils.NewSystem(func(s *model.System) {
		s.KeyConfigurationID = new(keyConfig.ID)
		s.Status = cmkapi.SystemStatusPROCESSING
	})

	testutils.CreateTestEntities(
		ctx,
		t,
		r,
		keyConfig,
		system1,
		system2,
	)

	clientData := &auth.ClientData{
		Identifier: authClient.Identifier,
		Groups:     []string{authClient.Group.IAMIdentifier},
	}

	privateKey, ok := keyStorage.GetPrivateKey(0)
	assert.True(t, ok, "test key should exist")
	headers := testutils.NewSignedBusinessUserDataHeaders(t, clientData, privateKey, 0)

	longStr := "001234567890123456789012345678901234567890123456789"

	tests := []struct {
		name                string
		expectedStatus      int
		sideEffect          func() func()
		filter              string
		expectedSystemCount int
		expectedErrorCode   string
	}{
		{
			name:                "GetAllSystemsSuccess",
			expectedStatus:      http.StatusOK,
			expectedSystemCount: 2,
		},
		{
			name:                "GetAllSystems_FilterByStatus_Success",
			filter:              "status eq 'DISCONNECTED'",
			expectedStatus:      http.StatusOK,
			expectedSystemCount: 1,
		},
		{
			name:                "GetAllSystems_FilterByStatus_InvalidLength",
			filter:              "status eq '" + longStr + "'",
			expectedStatus:      http.StatusBadRequest,
			expectedSystemCount: 0,
			expectedErrorCode:   "ODATA_INVALID_FIELD_VALUE",
		},
		{
			name:                "GetAllSystems_FilterByRegion_Success",
			filter:              "region eq " + "'" + system1.Region + "'",
			expectedStatus:      http.StatusOK,
			expectedSystemCount: 1,
		},
		{
			name:                "GetAllSystems_FilterByRegion_InvalidLength",
			filter:              "region eq '" + longStr + "'",
			expectedStatus:      http.StatusBadRequest,
			expectedSystemCount: 0,
			expectedErrorCode:   "ODATA_INVALID_FIELD_VALUE",
		},
		{
			name:           "GetAllSystemsDbError",
			expectedStatus: http.StatusInternalServerError,
			sideEffect: func() func() {
				errForced := testutils.NewDBErrorForced(db, errMockInternalError)
				errForced.WithQuery().Register()

				return errForced.Unregister
			},
			expectedErrorCode: "QUERY_SYSTEM_LIST",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.sideEffect != nil {
				teardown := tt.sideEffect()
				defer teardown()
			}

			endpoint := "/systems?$count=true"

			if tt.filter != "" {
				endpoint += "&$filter=" + tt.filter
			}

			w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
				Method:   http.MethodGet,
				Endpoint: endpoint,
				Tenant:   tenant,
				Headers:  headers,
			})

			assert.Equal(t, tt.expectedStatus, w.Code)

			if tt.expectedStatus == http.StatusOK {
				response := testutils.GetJSONBody[cmkapi.SystemList](t, w)
				assert.Equal(t, tt.expectedSystemCount, *response.Count)

				retrievedSystems := response.Value
				assert.Len(t, retrievedSystems, tt.expectedSystemCount)
			} else {
				response := testutils.GetJSONBody[cmkapi.ErrorMessage](t, w)
				assert.Equal(t, tt.expectedErrorCode, response.Error.Code)
			}
		})
	}
}

func TestGetSystems_Search(t *testing.T) {
	t.Parallel()

	db, sv, tenant, keyStorage := startAPISystems(t, testutils.TestAPIServerConfig{
		Config: config.Config{
			ContextModels: config.ContextModels{
				System: config.System{
					Identifier: config.SystemProperty{Searchable: true, Internal: true},
					Region:     config.SystemProperty{Searchable: true, Internal: true},
					OptionalProperties: map[string]config.SystemProperty{
						"externalName": {DisplayName: "Name", Searchable: true},
						"description":  {DisplayName: "Description", Searchable: true},
						"hidden":       {DisplayName: "Hidden"},
					},
				},
			},
		},
	})
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	r := sql.NewRepository(db)

	authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())

	keyConfig := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {},
		testutils.WithAuthBusinessUserDataKC(authClient))

	systemA := testutils.NewSystem(func(s *model.System) {
		// Deterministic regions keep substring searches from matching random UUIDs.
		s.Region = "alpha-region"
		s.Type = "unsearchable-type"
		s.Properties = map[string]string{
			"externalName": "alpha-system",
			"description":  "alpha-details",
			"hidden":       "private-marker",
		}
	})
	systemB := testutils.NewSystem(func(s *model.System) {
		s.Region = "beta-region"
		s.Type = "unsearchable-type"
		s.Properties = map[string]string{"externalName": "beta-system"}
	})

	testutils.CreateTestEntities(ctx, t, r, keyConfig, systemA, systemB)

	clientData := &auth.ClientData{
		Identifier: authClient.Identifier,
		Groups:     []string{authClient.Group.IAMIdentifier},
	}

	privateKey, ok := keyStorage.GetPrivateKey(0)
	assert.True(t, ok, "test key should exist")
	headers := testutils.NewSignedBusinessUserDataHeaders(t, clientData, privateKey, 0)

	tests := []struct {
		name            string
		search          string
		expectedCount   int
		expectedSystems []string
	}{
		{
			name:            "Should search by searchable identifier",
			search:          strings.Split(systemA.Identifier, "-")[0],
			expectedCount:   1,
			expectedSystems: []string{systemA.Identifier},
		},
		{
			name:            "Should search by searchable optional property",
			search:          "alpha-system",
			expectedCount:   1,
			expectedSystems: []string{systemA.Identifier},
		},
		{
			name:            "Should not duplicate a system matching multiple properties",
			search:          "alpha",
			expectedCount:   1,
			expectedSystems: []string{systemA.Identifier},
		},
		{
			name:            "Should AND terms across different properties",
			search:          "alpha-system and alpha-details",
			expectedCount:   1,
			expectedSystems: []string{systemA.Identifier},
		},
		{
			name:            "Should OR terms across different properties",
			search:          "alpha-details or beta-system",
			expectedCount:   2,
			expectedSystems: []string{systemA.Identifier, systemB.Identifier},
		},
		{
			name:   "Should not search disabled properties",
			search: "private-marker or unsearchable-type",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
				Method:   http.MethodGet,
				Endpoint: "/systems?$count=true&$search=" + url.QueryEscape(tt.search),
				Tenant:   tenant,
				Headers:  headers,
			})

			assert.Equal(t, http.StatusOK, w.Code)

			response := testutils.GetJSONBody[cmkapi.SystemList](t, w)
			assert.Equal(t, tt.expectedCount, *response.Count)
			assert.Len(t, response.Value, tt.expectedCount)

			identifiers := make([]string, 0, len(response.Value))
			for _, sys := range response.Value {
				identifiers = append(identifiers, *sys.Identifier)
			}

			assert.ElementsMatch(t, tt.expectedSystems, identifiers)
		})
	}
}

func TestGetSystems_OrderBy(t *testing.T) {
	t.Parallel()

	db, sv, tenant, keyStorage := startAPISystems(t, testutils.TestAPIServerConfig{
		Config: config.Config{
			ContextModels: config.ContextModels{
				System: config.System{
					OptionalProperties: map[string]config.SystemProperty{
						"externalName": {DisplayName: "Name"},
					},
				},
			},
		},
	})
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	r := sql.NewRepository(db)

	authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())

	keyConfig := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {},
		testutils.WithAuthBusinessUserDataKC(authClient))

	systemA := testutils.NewSystem(func(s *model.System) {
		s.Identifier = "system-alpha"
		s.Properties = map[string]string{"externalName": "zeta"}
	})
	systemB := testutils.NewSystem(func(s *model.System) {
		s.Identifier = "system-bravo"
		s.Properties = map[string]string{"externalName": "alpha"}
	})

	testutils.CreateTestEntities(ctx, t, r, keyConfig, systemA, systemB)

	clientData := &auth.ClientData{
		Identifier: authClient.Identifier,
		Groups:     []string{authClient.Group.IAMIdentifier},
	}

	privateKey, ok := keyStorage.GetPrivateKey(0)
	assert.True(t, ok, "test key should exist")
	headers := testutils.NewSignedBusinessUserDataHeaders(t, clientData, privateKey, 0)

	tests := []struct {
		name           string
		orderby        string
		expectedStatus int
		expectedOrder  []string
	}{
		{
			name:           "identifier descending",
			orderby:        "identifier desc",
			expectedStatus: http.StatusOK,
			expectedOrder:  []string{"system-bravo", "system-alpha"},
		},
		{
			name:           "by valid property ascending",
			orderby:        "properties.name asc",
			expectedStatus: http.StatusOK,
			expectedOrder:  []string{"system-bravo", "system-alpha"},
		},
		{
			name:           "duplicate property clause is deduplicated",
			orderby:        "properties.name asc, properties.name desc",
			expectedStatus: http.StatusOK,
			expectedOrder:  []string{"system-bravo", "system-alpha"},
		},
		{
			name:           "unknown property is ignored, falls back to default",
			orderby:        "properties.doesNotExist desc",
			expectedStatus: http.StatusOK,
			expectedOrder:  []string{"system-alpha", "system-bravo"},
		},
		{
			name:           "unknown non-property field is rejected",
			orderby:        "bogus desc",
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:           "invalid direction is rejected",
			orderby:        "identifier sideways",
			expectedStatus: http.StatusBadRequest,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
				Method:   http.MethodGet,
				Endpoint: "/systems?$orderby=" + url.QueryEscape(tt.orderby),
				Tenant:   tenant,
				Headers:  headers,
			})

			assert.Equal(t, tt.expectedStatus, w.Code)

			if tt.expectedStatus != http.StatusOK {
				return
			}

			response := testutils.GetJSONBody[cmkapi.SystemList](t, w)
			identifiers := make([]string, 0, len(response.Value))
			for _, sys := range response.Value {
				identifiers = append(identifiers, *sys.Identifier)
			}

			assert.Equal(t, tt.expectedOrder, identifiers)
		})
	}
}

func TestAPIController_GetAllSystemsPagination(t *testing.T) {
	t.Parallel()

	db, sv, tenant, keyStorage := startAPISystems(t, testutils.TestAPIServerConfig{})
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	r := sql.NewRepository(db)

	authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())

	keyConfig := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {},
		testutils.WithAuthBusinessUserDataKC(authClient))

	testutils.CreateTestEntities(ctx, t, r, keyConfig)

	for range totalRecordCount {
		system := testutils.NewSystem(func(s *model.System) {
			s.Properties = map[string]string{
				"key-1": "val-1",
				"key-2": "val-2",
			}
			s.KeyConfigurationID = new(keyConfig.ID)
		})
		testutils.CreateTestEntities(ctx, t, r, system)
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
		expectedErrorCode  string
		expectedTotalCount int
	}{
		{
			name:           "GetAllSystemsDefaultPaginationValues",
			query:          "/systems",
			count:          false,
			expectedCount:  20,
			expectedStatus: http.StatusOK,
		},
		{
			name:               "GetAllSystemsDefaultPaginationValuesWithCount",
			query:              "/systems?$count=true",
			count:              true,
			expectedCount:      20,
			expectedStatus:     http.StatusOK,
			expectedTotalCount: totalRecordCount,
		},
		{
			name:              "GetAllSystemsTopZero",
			query:             "/systems?$top=0",
			count:             false,
			expectedStatus:    http.StatusBadRequest,
			expectedErrorCode: "VALIDATION_ERROR",
		},
		{
			name:              "GetAllSystemsTopZeroWithCount",
			query:             "/systems?$top=0&$count=true",
			count:             true,
			expectedStatus:    http.StatusBadRequest,
			expectedErrorCode: "VALIDATION_ERROR",
		},
		{
			name:           "GETSystemsPaginationOnlyTopParam",
			query:          "/systems?$top=3",
			count:          false,
			expectedStatus: http.StatusOK,
			expectedCount:  3,
		},
		{
			name:               "GETSystemsPaginationOnlyTopParamWithCount",
			query:              "/systems?$top=3&$count=true",
			count:              true,
			expectedStatus:     http.StatusOK,
			expectedCount:      3,
			expectedTotalCount: totalRecordCount,
		},
		{
			name:           "GETSystemsPaginationTopAndSkipParams",
			query:          "/systems?$skip=0&$top=10",
			count:          false,
			expectedStatus: http.StatusOK,
			expectedCount:  10,
		},
		{
			name:               "GETSystemsPaginationTopAndSkipParamsWithCount",
			query:              "/systems?$skip=0&$top=10&$count=true",
			count:              true,
			expectedStatus:     http.StatusOK,
			expectedCount:      10,
			expectedTotalCount: totalRecordCount,
		},
		{
			name:           "GETSystemsPaginationTopAndSkipParamsLast",
			query:          "/systems?$skip=20&$top=10",
			count:          false,
			expectedStatus: http.StatusOK,
			expectedCount:  1,
		},
		{
			name:               "GETSystemsPaginationTopAndSkipParamsLastWithCount",
			query:              "/systems?$skip=20&$top=10&$count=true",
			count:              true,
			expectedStatus:     http.StatusOK,
			expectedCount:      1,
			expectedTotalCount: totalRecordCount,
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

			if tt.expectedStatus == http.StatusOK {
				response := testutils.GetJSONBody[cmkapi.SystemList](t, w)

				if tt.count {
					assert.Equal(t, tt.expectedTotalCount, *response.Count)
				}

				assert.Len(t, response.Value, tt.expectedCount)
			} else {
				response := testutils.GetJSONBody[cmkapi.ErrorMessage](t, w)
				assert.Equal(t, tt.expectedErrorCode, response.Error.Code)
			}
		})
	}
}

// TestAPIController_GetSystemByID tests the GetSystemByID function of SystemController
func TestAPIController_GetSystemByID(t *testing.T) {
	t.Parallel()

	idmPlugin := testplugins.NewTestIdentityManagement()
	db, sv, tenant, keyStorage := startAPISystems(t, testutils.TestAPIServerConfig{
		Registry: testutils.NewTestPlugins(testplugins.WithIdentityManagement(idmPlugin)),
	})
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	r := sql.NewRepository(db)

	authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())
	authClientAuditor := testutils.NewAuthClient(ctx, t, r, testutils.WithAuditorRole())
	idmPlugin.PutUser(identitymanagement.User{ID: authClient.Identifier})
	idmPlugin.PutGroup(authClient.Group.IAMIdentifier, authClient.Group.IAMIdentifier)

	keyConfig := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {},
		testutils.WithAuthBusinessUserDataKC(authClient))

	keyConfig2 := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {},
		testutils.WithAuthBusinessUserDataKC(authClient))

	systemWithTarget := testutils.NewSystem(func(s *model.System) {
		s.TargetKeyConfigurationID = &keyConfig2.ID
	})
	system := testutils.NewSystem(func(s *model.System) {
		s.KeyConfigurationID = new(keyConfig.ID)
	})
	systemUnderWorkflowFullDetails := testutils.NewSystem(func(s *model.System) {
		s.KeyConfigurationID = new(keyConfig.ID)
		s.UnderWorkflow = true
	})
	wfFullDetails := testutils.NewWorkflow(func(w *model.Workflow) {
		w.InitiatorID = authClient.Identifier
		w.ArtifactType = model.WorkflowArtifactTypeSystem
		w.ArtifactID = systemUnderWorkflowFullDetails.ID
		w.State = model.WorkflowStateWaitApproval
	})
	systemUnderWorkflowApproversDetails := testutils.NewSystem(func(s *model.System) {
		s.KeyConfigurationID = new(keyConfig.ID)
		s.UnderWorkflow = true
	})
	wfApproverDetails := testutils.NewWorkflow(func(w *model.Workflow) {
		w.ArtifactType = model.WorkflowArtifactTypeSystem
		w.ArtifactID = systemUnderWorkflowApproversDetails.ID
		w.State = model.WorkflowStateWaitApproval
	})

	idmPlugin.PutUser(identitymanagement.User{ID: wfApproverDetails.InitiatorID})
	testutils.CreateTestEntities(
		ctx,
		t,
		r,
		system,
		keyConfig,
		keyConfig2,
		systemUnderWorkflowFullDetails,
		wfFullDetails,
		testutils.NewWorkflowApproverGroup(func(wag *model.WorkflowApproverGroup) {
			wag.GroupID = authClient.Group.ID
			wag.WorkflowID = wfFullDetails.ID
		}),
		systemWithTarget,
		systemUnderWorkflowApproversDetails,
		wfApproverDetails,
	)

	tests := []struct {
		name              string
		id                string
		expectedStatus    int
		expectedErrorCode string
		expectedSystem    *model.System
		assertFn          func(t *testing.T, res cmkapi.System)
		authClient        testutils.AuthBusinessUserData
	}{
		{
			name:           "SystemGETByIdSuccess",
			expectedStatus: http.StatusOK,
			id:             system.ID.String(),
			expectedSystem: system,
			authClient:     authClient,
		},
		{
			name:           "System with Target KeyConfig",
			expectedStatus: http.StatusOK,
			id:             systemWithTarget.ID.String(),
			expectedSystem: systemWithTarget,
			authClient:     authClient,
			assertFn: func(t *testing.T, res cmkapi.System) {
				t.Helper()

				assert.Equal(t, keyConfig2.ID, *res.TargetKeyConfigurationID)
				assert.Equal(t, keyConfig2.Name, *res.TargetKeyConfigurationName)
			},
		},
		{
			name:              "SystemGETByIdInvalidId",
			expectedStatus:    http.StatusBadRequest,
			id:                "invalid-id",
			expectedErrorCode: apierrors.ParamsErr,
			authClient:        authClient,
		},
		{
			name:              "SystemGETByIdNotFound",
			expectedStatus:    http.StatusNotFound,
			id:                uuid.NewString(),
			expectedErrorCode: "GET_SYSTEM_BY_ID",
			authClient:        authClient,
		},
		{
			name:           "Should get full detailed workflow on approver",
			expectedStatus: http.StatusOK,
			id:             systemUnderWorkflowFullDetails.ID.String(),
			expectedSystem: systemUnderWorkflowFullDetails,
			assertFn: func(t *testing.T, res cmkapi.System) {
				t.Helper()

				assert.NotNil(t, res.Metadata.Worfklow.ApproverGroups)
				assert.NotNil(t, res.Metadata.Worfklow.ApprovalSummary)
				assert.NotNil(t, res.Metadata.Worfklow.Decisions)
				assert.NotNil(t, res.Metadata.Worfklow.AvailableTransitions)
			},
			authClient: authClient,
		},
		{
			name:           "Should only have workflow user groups on non initiator/approver",
			expectedStatus: http.StatusOK,
			id:             systemUnderWorkflowApproversDetails.ID.String(),
			expectedSystem: systemUnderWorkflowApproversDetails,
			assertFn: func(t *testing.T, res cmkapi.System) {
				t.Helper()

				assert.NotNil(t, res.Metadata.Worfklow.ApproverGroups)
				assert.Nil(t, res.Metadata.Worfklow.ApprovalSummary)
				assert.Nil(t, res.Metadata.Worfklow.Decisions)
				assert.Nil(t, res.Metadata.Worfklow.AvailableTransitions)
			},
			authClient: authClientAuditor,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
				Method:   http.MethodGet,
				Endpoint: "/systems/" + tt.id,
				Tenant:   tenant,
				Headers:  testutils.WithBusinessUserData(t, keyStorage, tt.authClient),
			})

			assert.Equal(t, tt.expectedStatus, w.Code)

			if tt.expectedStatus == http.StatusOK {
				response := testutils.GetJSONBody[cmkapi.System](t, w)

				assert.Equal(t, &tt.expectedSystem.ID, response.ID)
				assert.Equal(t, tt.expectedSystem.Identifier, *response.Identifier)
				if tt.assertFn != nil {
					tt.assertFn(t, response)
				}
			} else {
				var response *cmkapi.ErrorMessage

				err := json.Unmarshal(w.Body.Bytes(), &response)
				assert.NoError(t, err)
				assert.Equal(t, tt.expectedErrorCode, response.Error.Code)
			}
		})
	}
}

func TestAPIController_GetSystemByIDWithDBError(t *testing.T) {
	t.Parallel()

	db, sv, tenant, keyStorage := startAPISystems(t, testutils.TestAPIServerConfig{})
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	r := sql.NewRepository(db)

	authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())

	keyConfig := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {},
		testutils.WithAuthBusinessUserDataKC(authClient))

	system := testutils.NewSystem(func(s *model.System) {
		s.KeyConfigurationID = new(keyConfig.ID)
	})
	testutils.CreateTestEntities(ctx, t, r, system, keyConfig)

	clientData := &auth.ClientData{
		Identifier: authClient.Identifier,
		Groups:     []string{authClient.Group.IAMIdentifier},
	}

	privateKey, ok := keyStorage.GetPrivateKey(0)
	assert.True(t, ok, "test key should exist")
	headers := testutils.NewSignedBusinessUserDataHeaders(t, clientData, privateKey, 0)

	forced := testutils.NewDBErrorForced(db, ErrForced)

	forced.Register()
	defer forced.Unregister()

	tests := []struct {
		name              string
		id                string
		expectedStatus    int
		expectedErrorCode string
	}{
		{
			name:              "SystemGETByIdDbError",
			expectedStatus:    http.StatusForbidden,
			id:                system.ID.String(),
			expectedErrorCode: "FORBIDDEN",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
				Method:   http.MethodGet,
				Endpoint: "/systems/" + tt.id,
				Tenant:   tenant,
				Headers:  headers,
			})

			assert.Equal(t, tt.expectedStatus, w.Code)

			response := testutils.GetJSONBody[cmkapi.ErrorMessage](t, w)
			assert.Equal(t, tt.expectedErrorCode, response.Error.Code)
		})
	}
}

func TestSendRecoveryActions(t *testing.T) {
	t.Parallel()

	db, sv, tenant, keyStorage := startAPISystems(t, testutils.TestAPIServerConfig{})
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

	t.Run("Should 400 on cancel without previous state", func(t *testing.T) {
		sys := testutils.NewSystem(func(_ *model.System) {})
		testutils.CreateTestEntities(ctx, t, r, sys)
		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodPost,
			Endpoint: fmt.Sprintf("/systems/%s/recoveryActions", sys.ID),
			Body: testutils.WithJSON(
				t,
				cmkapi.SystemRecoveryActionBody{
					Action: cmkapi.SystemRecoveryActionBodyActionCANCEL,
				},
			),
			Tenant:  tenant,
			Headers: headers,
		})

		assert.Equal(t, http.StatusBadRequest, w.Code)
	})

	t.Run("Should 200 on successful cancel", func(t *testing.T) {
		sys := testutils.NewSystem(func(s *model.System) {
			s.Status = cmkapi.SystemStatusFAILED
		})
		event := &model.Event{
			Identifier:         sys.ID.String(),
			Type:               "",
			Data:               json.RawMessage("{}"),
			PreviousItemStatus: string(cmkapi.SystemStatusCONNECTED),
		}
		testutils.CreateTestEntities(ctx, t, r, sys, event)
		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodPost,
			Endpoint: fmt.Sprintf("/systems/%s/recoveryActions", sys.ID),
			Body: testutils.WithJSON(
				t,
				cmkapi.SystemRecoveryActionBody{
					Action: cmkapi.SystemRecoveryActionBodyActionCANCEL,
				},
			),
			Tenant:  tenant,
			Headers: headers,
		})

		assert.Equal(t, http.StatusOK, w.Code)

		_, err := r.First(ctx, sys, *repo.NewQuery())
		assert.NoError(t, err)
		assert.Equal(t, cmkapi.SystemStatusCONNECTED, sys.Status)
	})
}

// TestUpdateSystemByExternalID tests the UpdateSystemByExternalID function of SystemController
func TestLinkSystemAction(t *testing.T) {
	t.Parallel()

	systemService := systems.NewFakeService(testutils.SetupLoggerWithBuffer())

	_, grpcCon := testutils.NewGRPCSuite(
		t,
		func(s *grpc.Server) {
			systemgrpc.RegisterServiceServer(s, systemService)
		},
	)

	db, sv, tenant, keyStorage := startAPISystems(t, testutils.TestAPIServerConfig{
		GRPCCon: grpcCon,
	})
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	r := sql.NewRepository(db)

	// Disable workflow to allow direct linking via system controller
	disableWorkflow(t, ctx, r)

	authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())

	keyConfig1 := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {},
		testutils.WithAuthBusinessUserDataKC(authClient))

	authClient2 := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())

	key := testutils.NewKey(func(_ *model.Key) {})
	keyConfig2 := testutils.NewKeyConfig(func(k *model.KeyConfiguration) {
		k.PrimaryKeyID = new(key.ID)
	}, testutils.WithAuthBusinessUserDataKC(authClient2))

	system := testutils.NewSystem(func(s *model.System) {
		s.KeyConfigurationID = new(keyConfig1.ID)
	})
	systemNoConfig := testutils.NewSystem(func(_ *model.System) {})
	systemWithKey := testutils.NewSystem(func(s *model.System) {
		s.KeyConfigurationID = new(keyConfig2.ID)
	})

	testutils.CreateTestEntities(
		ctx,
		t,
		r,
		key,
		keyConfig1,
		keyConfig2,
		system,
		systemNoConfig,
		systemWithKey,
	)

	clientData := &auth.ClientData{
		Identifier: authClient.Identifier,
		Groups:     []string{authClient.Group.IAMIdentifier, authClient2.Group.IAMIdentifier},
	}

	privateKey, ok := keyStorage.GetPrivateKey(0)
	assert.True(t, ok, "test key should exist")
	headers := testutils.NewSignedBusinessUserDataHeaders(t, clientData, privateKey, 0)

	tests := []struct {
		name               string
		ID                 string
		Identifier         string
		KeyConfigurationID string
		inputJSON          string
		expectedStatus     int
		errorForced        *testutils.ErrorForced
		expectedErrorCode  string
	}{
		{
			name:               "Should 200 on system link",
			ID:                 systemNoConfig.ID.String(),
			Identifier:         systemNoConfig.Identifier,
			KeyConfigurationID: "", // No key config update before event is processed
			inputJSON:          fmt.Sprintf(`{"keyConfigurationID": "%s"}`, keyConfig2.ID.String()),
			expectedStatus:     http.StatusOK,
		},
		{
			name:               "Should 200 on system switch",
			ID:                 systemWithKey.ID.String(),
			Identifier:         systemWithKey.Identifier,
			KeyConfigurationID: keyConfig2.ID.String(), // Nothing changed
			inputJSON:          fmt.Sprintf(`{"keyConfigurationID": "%s"}`, keyConfig2.ID.String()),
			expectedStatus:     http.StatusOK,
		},
		{
			name:              "SystemUPDATEIdWithInvalidKeyConfigurationUUID",
			ID:                "invalid UUID",
			inputJSON:         fmt.Sprintf(`{"keyConfigurationID": "%s"}`, keyConfig2.ID.String()),
			expectedStatus:    http.StatusBadRequest,
			expectedErrorCode: apierrors.ParamsErr,
		},
		{
			name:              "SystemUPDATEEmptyKeyConfigurationId",
			ID:                system.ID.String(),
			inputJSON:         `{"keyConfigurationID": ""}`,
			expectedStatus:    http.StatusBadRequest,
			expectedErrorCode: "JSON_DECODE_ERROR",
		},
		{
			name:              "SystemUPDATEMissingKeyConfigurationID",
			ID:                system.ID.String(),
			Identifier:        systemWithKey.Identifier,
			inputJSON:         `{}`,
			expectedStatus:    http.StatusBadRequest,
			expectedErrorCode: "VALIDATION_ERROR",
		},
		{
			name:              "SystemUPDATEEmptyKeyConfiguration",
			ID:                system.ID.String(),
			Identifier:        systemWithKey.Identifier,
			inputJSON:         ``,
			expectedStatus:    http.StatusBadRequest,
			expectedErrorCode: "VALIDATION_ERROR",
		},
		{
			name:              "SystemUPDATEIdGetDbError",
			ID:                system.ID.String(),
			inputJSON:         fmt.Sprintf(`{"keyConfigurationID": "%s"}`, keyConfig2.ID.String()),
			expectedStatus:    http.StatusInternalServerError,
			errorForced:       testutils.NewDBErrorForced(db, ErrForced).WithQuery(),
			expectedErrorCode: "GET_RESOURCE",
		},
		{
			name:              "SystemUPDATEConfigWithoutPrimaryKey",
			ID:                system.ID.String(),
			inputJSON:         fmt.Sprintf(`{"keyConfigurationID": "%s"}`, keyConfig1.ID.String()),
			expectedStatus:    http.StatusBadRequest,
			expectedErrorCode: "INVALID_TARGET_STATE",
		},
		{
			name:              "SystemUPDATEIdUpdateDbError",
			ID:                system.ID.String(),
			inputJSON:         fmt.Sprintf(`{"keyConfigurationID": "%s"}`, keyConfig2.ID.String()),
			expectedStatus:    http.StatusInternalServerError,
			errorForced:       testutils.NewDBErrorForced(db, ErrForced).WithUpdate(),
			expectedErrorCode: "UPDATE_SYSTEM",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.errorForced != nil {
				tt.errorForced.Register()
				defer tt.errorForced.Unregister()
			}

			w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
				Method:   http.MethodPatch,
				Endpoint: fmt.Sprintf("/systems/%s/link", tt.ID),
				Tenant:   tenant,
				Body:     testutils.WithString(t, tt.inputJSON),
				Headers:  headers,
			})

			assert.Equal(t, tt.expectedStatus, w.Code)

			if tt.expectedStatus == http.StatusOK {
				response := testutils.GetJSONBody[cmkapi.System](t, w)

				assert.Equal(t, tt.ID, response.ID.String())
				assert.Equal(t, tt.Identifier, *response.Identifier)
				assert.Equal(t, cmkapi.SystemStatusPROCESSING, response.Status)

				if tt.KeyConfigurationID != "" {
					configurationID := response.KeyConfigurationID.String()
					assert.Equal(t, tt.KeyConfigurationID, configurationID)
				} else {
					assert.Nil(t, response.KeyConfigurationID)
				}
			} else {
				response := testutils.GetJSONBody[cmkapi.ErrorMessage](t, w)
				assert.Equal(t, tt.expectedErrorCode, response.Error.Code)
			}
		})
	}
}

func TestUnlinkSystemAction(t *testing.T) {
	t.Parallel()

	db, sv, tenant, keyStorage := startAPISystems(t, testutils.TestAPIServerConfig{})
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	r := sql.NewRepository(db)

	// Disable workflow to allow direct unlinking via system controller
	disableWorkflow(t, ctx, r)

	authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())

	keyConfigID := uuid.New()
	key := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfigID
	})
	keyConfig := testutils.NewKeyConfig(func(k *model.KeyConfiguration) {
		k.ID = keyConfigID
		k.PrimaryKeyID = &key.ID
	}, testutils.WithAuthBusinessUserDataKC(authClient))
	system := testutils.NewSystem(func(s *model.System) {
		s.KeyConfigurationID = new(keyConfig.ID)
	})
	systemWithoutKey := testutils.NewSystem(func(_ *model.System) {})

	testutils.CreateTestEntities(ctx, t, r, key, keyConfig, system, systemWithoutKey)

	clientData := &auth.ClientData{
		Identifier: authClient.Identifier,
		Groups:     []string{authClient.Group.IAMIdentifier},
	}

	privateKey, ok := keyStorage.GetPrivateKey(0)
	assert.True(t, ok, "test key should exist")
	headers := testutils.NewSignedBusinessUserDataHeaders(t, clientData, privateKey, 0)

	tests := []struct {
		name              string
		id                uuid.UUID
		expectedStatus    int
		expectedErrorCode string
	}{
		{
			name:              "SystemLinkNoSystem",
			expectedStatus:    http.StatusNotFound,
			id:                uuid.New(),
			expectedErrorCode: "GET_SYSTEM_ID",
		},
		{
			name:           "SystemLinkDELETENoKeyConfig",
			expectedStatus: http.StatusBadRequest,
			id:             systemWithoutKey.ID,
		},
		{
			name:              "SystemLinkDELETEIdDbError",
			expectedStatus:    http.StatusInternalServerError,
			id:                system.ID,
			expectedErrorCode: "GET_SYSTEM_ID",
		},
		{
			name:           "SystemLinkDELETESuccess",
			expectedStatus: http.StatusNoContent,
			id:             system.ID,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.expectedStatus == http.StatusInternalServerError {
				forced := testutils.NewDBErrorForced(db, ErrForced)

				forced.WithUpdate().Register()
				defer forced.Unregister()
			}

			w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
				Method:   http.MethodDelete,
				Endpoint: fmt.Sprintf("/systems/%s/link", tt.id),
				Tenant:   tenant,
				Headers:  headers,
			})

			assert.Equal(t, tt.expectedStatus, w.Code)

			if w.Code == http.StatusNoContent {
				system := &model.System{ID: tt.id}

				_, err := r.First(ctx, system, *repo.NewQuery())
				assert.NoError(t, err)

				assert.NotNil(t, system.KeyConfigurationID) // KeyConfigurationID should remain until event is processed
			}
		})
	}

	t.Run("Should reject disconnect when the primary key is disabled", func(t *testing.T) {
		key.State = cmkapi.KeyStateDISABLED
		_, err := r.Patch(ctx, key, *repo.NewQuery().Update(repo.StateField))
		require.NoError(t, err)
		sys := testutils.NewSystem(func(s *model.System) {
			s.KeyConfigurationID = &keyConfig.ID
			s.Status = cmkapi.SystemStatusCONNECTED
		})
		testutils.CreateTestEntities(ctx, t, r, sys)

		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodDelete,
			Endpoint: fmt.Sprintf("/systems/%s/link", sys.ID),
			Tenant:   tenant,
			Headers:  headers,
		})
		assert.Equal(t, http.StatusConflict, w.Code)
		response := testutils.GetJSONBody[cmkapi.ErrorMessage](t, w)
		assert.Equal(t, "KEY_IS_NOT_ENABLED", response.Error.Code)
		_, err = r.First(ctx, sys, *repo.NewQuery())
		require.NoError(t, err)
		assert.Equal(t, cmkapi.SystemStatusCONNECTED, sys.Status)
		assert.Equal(t, &keyConfig.ID, sys.KeyConfigurationID)
	})
}
