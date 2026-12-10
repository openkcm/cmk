package cmk_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/openkcm/common-sdk/pkg/auth"
	"github.com/stretchr/testify/assert"

	cmkapi "github.com/openkcm/cmk/internal/api/cmk/generated"
	"github.com/openkcm/cmk/internal/apierrors"
	"github.com/openkcm/cmk/internal/config"
	"github.com/openkcm/cmk/internal/constants"
	"github.com/openkcm/cmk/internal/manager"
	"github.com/openkcm/cmk/internal/model"
	"github.com/openkcm/cmk/internal/multitenancy"
	"github.com/openkcm/cmk/internal/pluginregistry/service/api/identitymanagement"
	"github.com/openkcm/cmk/internal/repo"
	cmksql "github.com/openkcm/cmk/internal/repo/sql"
	"github.com/openkcm/cmk/internal/testutils"
	"github.com/openkcm/cmk/internal/testutils/testplugins"
	cmkcontext "github.com/openkcm/cmk/utils/context"
)

func signedHeadersFromClientMapWorkflow(
	t *testing.T,
	keyStorage *testutils.TestSigningKeyStorage,
	clientMap map[any]any,
) http.Header {
	t.Helper()
	businessUserData, ok := clientMap[constants.BusinessUserData].(*auth.ClientData)
	if !ok {
		t.Fatalf("client data should be present in client map")
	}
	privateKey, keyOK := keyStorage.GetPrivateKey(0)
	if !keyOK {
		t.Fatalf("test key should exist")
	}
	return testutils.NewSignedBusinessUserDataHeaders(t, businessUserData, privateKey, 0)
}

var errMockInternalError = errors.New("internal error")

func startAPIWorkflows(
	t *testing.T,
	idmPlugin identitymanagement.IdentityManagement,
) (*multitenancy.DB, cmkapi.ServeMux, string, *testutils.TestSigningKeyStorage) {
	t.Helper()

	db, tenants, dbCfg := testutils.NewTestDB(t, testutils.TestDBConfig{})

	keyStorage := testutils.NewTestSigningKeyStorage(t)

	sv := testutils.NewAPIServer(t, db, testutils.TestAPIServerConfig{
		Config:                   config.Config{Database: dbCfg},
		Registry:                 testutils.NewTestPlugins(testplugins.WithIdentityManagement(idmPlugin)),
		EnableBusinessUserDataMW: true,
		SigningKeyStorage:        keyStorage,
	})

	return db, sv, tenants[0], keyStorage
}

var (
	userID      = "008cfcb6-0a68-449e-bbf3-ef6ee8537f02"
	keyConfigID = "7a3834b8-1e41-4adc-bda2-73c72ad1d561"
	key1ID      = "7a3834b8-1e41-4adc-bda2-73c72ad1d562"
	key2ID      = "7a3834b8-1e41-4adc-bda2-73c72ad1d563"
	systemID    = "7a3834b8-1e41-4adc-bda2-73c72ad1d564"
)

func createTestWorkflows(ctx context.Context, tb testing.TB, r repo.Repo,
	authClient testutils.AuthBusinessUserData, idmPlugin *testplugins.TestIdentityManagement,
) []*model.Workflow {
	tb.Helper()

	system := testutils.NewSystem(func(w *model.System) {})
	keyConfig := testutils.NewKeyConfig(func(w *model.KeyConfiguration) {
	}, testutils.WithAuthBusinessUserDataKC(authClient))

	key := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfig.ID
	})
	key2 := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfig.ID
	})

	workflow := testutils.NewWorkflow(func(w *model.Workflow) {
		w.Tasks = []model.WorkflowTask{{ID: uuid.New(), UserID: authClient.Identifier, AssigneeRole: model.AssigneeRoleApprover}}
		w.State = model.WorkflowStateWaitApproval
		w.ArtifactType = model.WorkflowArtifactTypeKey
		w.ActionType = model.WorkflowActionTypeDelete
		w.ArtifactID = key.ID
		w.ArtifactName = &key.Name
	})
	workflowApproverGroups := testutils.NewWorkflowApproverGroup(func(wag *model.WorkflowApproverGroup) {
		wag.WorkflowID = workflow.ID
		wag.GroupID = authClient.Group.ID
	})
	idmPlugin.PutUser(identitymanagement.User{ID: workflow.InitiatorID})

	workflow2 := testutils.NewWorkflow(func(w *model.Workflow) {
		w.State = model.WorkflowStateRevoked
		w.ActionType = model.WorkflowActionTypeUpdateState
		w.ArtifactType = model.WorkflowArtifactTypeKey
		w.ArtifactID = key2.ID
		w.ArtifactName = &key2.Name
		w.Tasks = []model.WorkflowTask{{ID: uuid.New(), UserID: uuid.NewString(), AssigneeRole: model.AssigneeRoleApprover}}
		w.Parameters = "DISABLED"
	})
	workflow2ApproverGroups := testutils.NewWorkflowApproverGroup(func(wag *model.WorkflowApproverGroup) {
		wag.WorkflowID = workflow2.ID
		wag.GroupID = authClient.Group.ID
	})
	idmPlugin.PutUser(identitymanagement.User{ID: workflow2.InitiatorID})

	wfID := uuid.New()
	workflow3 := testutils.NewWorkflow(func(w *model.Workflow) {
		w.Tasks = []model.WorkflowTask{
			{
				ID:           uuid.New(),
				UserID:       authClient.Identifier,
				AssigneeRole: model.AssigneeRoleApprover,
				Approved:     sql.NullBool{Bool: true, Valid: true},
				WorkflowID:   wfID,
			},
			{
				ID:           uuid.New(),
				UserID:       uuid.NewString(),
				AssigneeRole: model.AssigneeRoleApprover,
				Approved:     sql.NullBool{Bool: false, Valid: true},
				WorkflowID:   wfID,
			},
			{
				ID:           uuid.New(),
				UserID:       uuid.NewString(),
				AssigneeRole: model.AssigneeRoleApprover,
				Approved:     sql.NullBool{Bool: false, Valid: false},
				WorkflowID:   wfID,
			},
		}
		w.ID = wfID
		w.State = model.WorkflowStateWaitApproval
		w.ActionType = model.WorkflowActionTypeLink
		w.ArtifactType = model.WorkflowArtifactTypeSystem
		w.ArtifactID = system.ID
		w.ArtifactName = &system.Identifier
		w.Parameters = keyConfig.ID.String()
		w.ParametersResourceName = &keyConfig.Name
		w.ParametersResourceType = new(model.WorkflowParametersResourceTypeKeyConfiguration)
	})
	workflow3ApproverGroups := testutils.NewWorkflowApproverGroup(func(wag *model.WorkflowApproverGroup) {
		wag.WorkflowID = workflow3.ID
		wag.GroupID = authClient.Group.ID
	})
	idmPlugin.PutUser(identitymanagement.User{ID: workflow3.InitiatorID})

	testutils.CreateTestEntities(
		ctx,
		tb,
		r,
		key,
		key2,
		system,
		keyConfig,
		workflow,
		workflowApproverGroups,
		workflow2,
		workflow2ApproverGroups,
		workflow3,
		workflow3ApproverGroups,
	)

	// Register all approver IDs so GetUser lookups succeed in detailed workflow responses
	for _, wf := range []*model.Workflow{workflow, workflow2, workflow3} {
		for _, approver := range wf.Tasks {
			idmPlugin.PutUser(identitymanagement.User{ID: approver.UserID})
		}
	}

	return []*model.Workflow{workflow, workflow2, workflow3}
}

func setupTestWorkflowControllerCreateWorkflow(t *testing.T, r *cmksql.ResourceRepository,
	ctx context.Context, authClient testutils.AuthBusinessUserData, idmPlugin *testplugins.TestIdentityManagement,
) {
	t.Helper()
	createTestWorkflows(ctx, t, r, authClient, idmPlugin)

	key := testutils.NewKey(func(k *model.Key) {
		k.ID = uuid.MustParse(key1ID)
		k.KeyConfigurationID = uuid.MustParse(keyConfigID)
	})

	keyConfig := testutils.NewKeyConfig(func(c *model.KeyConfiguration) {
		c.ID = uuid.MustParse(keyConfigID)
		c.PrimaryKeyID = &key.ID
	}, testutils.WithAuthBusinessUserDataKC(authClient))

	key2 := testutils.NewKey(func(k *model.Key) {
		k.ID = uuid.MustParse(key2ID)
		k.KeyConfigurationID = uuid.MustParse(keyConfigID)
	})

	system := testutils.NewSystem(func(w *model.System) {
		w.ID = uuid.MustParse(systemID)
		w.KeyConfigurationID = new(uuid.MustParse(keyConfigID))
	})

	testutils.CreateTestEntities(ctx, t, r, key, key2, keyConfig, system)
}

func forceConfig(t *testing.T, tenant string, sv cmkapi.ServeMux,
	headers http.Header,
) {
	// Do a dummy check to ensure that the config is created. We need this for any
	// tests simulating a DB failure, otherwise the config creation will hit the
	// simulated error.
	t.Helper()

	wf := cmkapi.Workflow{
		ActionType:   cmkapi.WorkflowActionType(model.WorkflowActionTypeUnlink),
		ArtifactID:   uuid.MustParse(systemID),
		ArtifactType: cmkapi.WorkflowArtifactType(model.WorkflowArtifactTypeSystem),
	}

	w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
		Method:   http.MethodPost,
		Endpoint: "/workflows/check",
		Tenant:   tenant,
		Body:     testutils.WithJSON(t, wf),
		Headers:  headers,
	})

	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
}

func TestWorkflowControllerCheckWorkflow(t *testing.T) {
	t.Parallel()

	t.Run("should 200 with valid and canCreate as true", func(t *testing.T) {
		idmPlugin := testplugins.NewTestIdentityManagement()
		db, sv, tenant, keyStorage := startAPIWorkflows(t, idmPlugin)
		ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
		r := cmksql.NewRepository(db)

		authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())

		// Register the authClient's group in the IDM plugin so CheckWorkflow can auto-assign approvers
		groupSCIMID := uuid.NewString()
		idmPlugin.PutGroup(authClient.Group.IAMIdentifier, groupSCIMID)
		// Add test users to the group (at least 2 required for minimum approval count)
		idmPlugin.PutGroupMembers(groupSCIMID, []string{
			"00000000-0000-0000-0000-100000000001", // user1 from default IDM users
			"00000000-0000-0000-0000-100000000002", // user2 from default IDM users
		})

		setupTestWorkflowControllerCreateWorkflow(t, r, ctx, authClient, idmPlugin)

		businessUserData := &auth.ClientData{
			Identifier: authClient.Identifier,
			Groups:     []string{authClient.Group.IAMIdentifier},
		}

		privateKey, ok := keyStorage.GetPrivateKey(0)
		assert.True(t, ok, "test key should exist")
		headers := testutils.NewSignedBusinessUserDataHeaders(t, businessUserData, privateKey, 0)

		wf := cmkapi.Workflow{
			ActionType:   cmkapi.WorkflowActionType(model.WorkflowActionTypeUnlink),
			ArtifactID:   uuid.MustParse(systemID),
			ArtifactType: cmkapi.WorkflowArtifactType(model.WorkflowArtifactTypeSystem),
		}

		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodPost,
			Endpoint: "/workflows/check",
			Tenant:   tenant,
			Body:     testutils.WithJSON(t, wf),
			Headers:  headers,
		})

		assert.Equal(t, http.StatusOK, w.Code)

		res := testutils.GetJSONBody[cmkapi.CheckWorkflow200JSONResponse](t, w)
		assert.False(t, *res.Exists)
		assert.True(t, *res.Valid)
		assert.True(t, *res.CanCreate)
		assert.True(t, *res.Required)
		assert.Nil(t, res.Details)
	})

	t.Run("Should 200 with valid and canCreate as false on wf system connect invalid key state", func(t *testing.T) {
		idmPlugin := testplugins.NewTestIdentityManagement()
		db, sv, tenant, keyStorage := startAPIWorkflows(t, idmPlugin)
		ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
		r := cmksql.NewRepository(db)

		authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())
		setupTestWorkflowControllerCreateWorkflow(t, r, ctx, authClient, idmPlugin)

		key := testutils.NewKey(func(k *model.Key) {
			k.State = cmkapi.KeyStateUNKNOWN
		})

		keyConfig := testutils.NewKeyConfig(func(c *model.KeyConfiguration) {
			c.PrimaryKeyID = &key.ID
		}, testutils.WithAuthBusinessUserDataKC(authClient))

		system := testutils.NewSystem(func(w *model.System) {
			w.KeyConfigurationID = &keyConfig.ID
		})

		testutils.CreateTestEntities(ctx, t, r, key, keyConfig, system)

		businessUserData := &auth.ClientData{
			Identifier: authClient.Identifier,
			Groups:     []string{authClient.Group.IAMIdentifier},
		}

		privateKey, ok := keyStorage.GetPrivateKey(0)
		assert.True(t, ok, "test key should exist")
		headers := testutils.NewSignedBusinessUserDataHeaders(t, businessUserData, privateKey, 0)

		wf := cmkapi.Workflow{
			ActionType:   cmkapi.WorkflowActionTypeEnumLINK,
			ArtifactID:   system.ID,
			ArtifactType: cmkapi.WorkflowArtifactTypeEnumSYSTEM,
			Parameters:   new(keyConfig.ID.String()),
		}

		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodPost,
			Endpoint: "/workflows/check",
			Tenant:   tenant,
			Body:     testutils.WithJSON(t, wf),
			Headers:  headers,
		})

		assert.Equal(t, http.StatusOK, w.Code)

		res := testutils.GetJSONBody[cmkapi.CheckWorkflow200JSONResponse](t, w)
		assert.False(t, *res.Exists)
		assert.False(t, *res.Valid)
		assert.False(t, *res.CanCreate)
		assert.True(t, *res.Required)
		assert.Equal(t, manager.ErrConnectSystemNoPrimaryKey.Error(), *res.Details)
	})

	t.Run("Should 200 with insufficient approvers error", func(t *testing.T) {
		idmPlugin := testplugins.NewTestIdentityManagement()
		db, sv, tenant, keyStorage := startAPIWorkflows(t, idmPlugin)
		ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
		r := cmksql.NewRepository(db)

		authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())

		// Register the authClient's group in the IDM plugin with only 1 member (insufficient)
		groupSCIMID := uuid.NewString()
		idmPlugin.PutGroup(authClient.Group.IAMIdentifier, groupSCIMID)
		// Add only 1 user to the group (insufficient for minimum approval count of 2)
		idmPlugin.PutGroupMembers(groupSCIMID, []string{
			"00000000-0000-0000-0000-100000000001", // only one user
		})

		// Create a system to unlink via workflow
		key := testutils.NewKey(func(k *model.Key) {})
		keyConfig := testutils.NewKeyConfig(func(c *model.KeyConfiguration) {
			c.PrimaryKeyID = &key.ID
		}, testutils.WithAuthBusinessUserDataKC(authClient))
		system := testutils.NewSystem(func(s *model.System) {
			s.KeyConfigurationID = &keyConfig.ID
			s.Status = cmkapi.SystemStatusCONNECTED
		})
		testutils.CreateTestEntities(ctx, t, r, key, keyConfig, system)

		wf := cmkapi.Workflow{
			ActionType:   cmkapi.WorkflowActionTypeEnumUNLINK,
			ArtifactID:   system.ID,
			ArtifactType: cmkapi.WorkflowArtifactType(model.WorkflowArtifactTypeSystem),
		}

		w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
			Method:   http.MethodPost,
			Endpoint: "/workflows/check",
			Tenant:   tenant,
			Body:     testutils.WithJSON(t, wf),
			Headers:  signedHeadersFromClientMapWorkflow(t, keyStorage, authClient.GetClientMap()),
		})

		assert.Equal(t, http.StatusOK, w.Code)

		res := testutils.GetJSONBody[cmkapi.CheckWorkflow200JSONResponse](t, w)
		assert.False(t, *res.Exists)
		assert.True(t, *res.Valid)
		assert.False(t, *res.CanCreate) // Cannot create due to insufficient approvers
		assert.True(t, *res.Required)
		assert.NotNil(t, res.Details)
		assert.Equal(t, apierrors.WorkflowGroupNotSufficientMembers, *res.Details)
	})
}

func TestWorkflowControllerCreateWorkflow(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		extraResource  []repo.Resource
		request        string
		sideEffect     func(db *multitenancy.DB) func()
		expectedStatus int
	}{
		{
			name: "TestWorkflowControllerCreateWorkflow_Okay_NoParams",
			request: `{
				"actionType":"UNLINK",
				"artifactID":"` + systemID + `",
				"artifactType":"SYSTEM"
			}`,
			expectedStatus: http.StatusCreated,
		},
		{
			name: "TestWorkflowControllerCreateWorkflow_Okay_WithParams",
			request: `{
				"actionType":"LINK",
				"artifactID":"` + systemID + `",
				"artifactType":"SYSTEM",
				"parameters": "` + keyConfigID + `"
			}`,
			expectedStatus: http.StatusCreated,
		},
		{
			name: "TestWorkflowControllerCreateWorkflow_WithExpires",
			request: `{
				"actionType":"UNLINK",
				"artifactID":"` + systemID + `",
				"artifactType":"SYSTEM",
				"expiresAt": "2002-10-02T10:00:00-05:00"
			}`,
			expectedStatus: http.StatusCreated,
		},
		{
			name: "TestWorkflowControllerCreateWorkflow_ValidationError_WithExpires",
			request: `{
				"actionType":"UNLINK",
				"artifactID":"` + systemID + `",
				"artifactType":"SYSTEM",
				"expiresAt": "xsxs"
			}`,
			expectedStatus: http.StatusBadRequest,
		},
		{
			name: "TestWorkflowControllerCreateWorkflow_OngoingWorkflow",
			extraResource: []repo.Resource{
				testutils.NewWorkflow(func(w *model.Workflow) {
					w.ArtifactID = uuid.MustParse(systemID)
					w.ArtifactType = model.WorkflowArtifactTypeSystem
					w.ActionType = model.WorkflowActionTypeUnlink
					w.State = model.WorkflowStateExecuting
					w.Parameters = keyConfigID
				}),
			},
			request: `{
				"actionType":"LINK",
				"artifactID":"` + systemID + `",
				"artifactType":"SYSTEM"
				"parameters": "` + keyConfigID + `"
			}`,
			expectedStatus: http.StatusBadRequest,
		},
		{
			name: "TestWorkflowControllerCreateWorkflow_InternalError",
			request: `{
				"actionType":"UNLINK",
				"artifactID":"` + systemID + `",
				"artifactType":"SYSTEM"
			}`,
			sideEffect: func(db *multitenancy.DB) func() {
				errForced := testutils.NewDBErrorForced(db, errMockInternalError)
				errForced.WithCreate().Register()

				return errForced.Unregister
			},
			expectedStatus: http.StatusInternalServerError,
		},
		{
			name:           "TestWorkflowControllerCreateWorkflow_InvalidBody",
			request:        "some-string",
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:           "TestWorkflowControllerCreateWorkflow_NotJSON",
			request:        "{,,}",
			expectedStatus: http.StatusBadRequest,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			idmPlugin := testplugins.NewTestIdentityManagement()
			db, sv, tenant, keyStorage := startAPIWorkflows(t, idmPlugin)
			ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
			r := cmksql.NewRepository(db)

			authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())

			// Register the authClient's group in the IDM plugin so CheckWorkflow can auto-assign approvers
			groupSCIMID := uuid.NewString()
			idmPlugin.PutGroup(authClient.Group.IAMIdentifier, groupSCIMID)
			// Add test users to the group (at least 2 required for minimum approval count)
			idmPlugin.PutGroupMembers(groupSCIMID, []string{
				"00000000-0000-0000-0000-100000000001", // user1 from default IDM users
				"00000000-0000-0000-0000-100000000002", // user2 from default IDM users
			})

			idmPlugin.PutUser(identitymanagement.User{ID: authClient.Identifier})
			setupTestWorkflowControllerCreateWorkflow(t, r, ctx, authClient, idmPlugin)

			businessUserData := &auth.ClientData{
				Identifier: authClient.Identifier,
				Groups:     []string{authClient.Group.IAMIdentifier},
			}

			privateKey, ok := keyStorage.GetPrivateKey(0)
			assert.True(t, ok, "test key should exist")
			headers := testutils.NewSignedBusinessUserDataHeaders(t, businessUserData, privateKey, 0)

			if tt.sideEffect != nil {
				forceConfig(t, tenant, sv, headers)
				teardown := tt.sideEffect(db)
				defer teardown()
			}

			testutils.CreateTestEntities(ctx, t, cmksql.NewRepository(db), tt.extraResource...)
			w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
				Method:   http.MethodPost,
				Endpoint: "/workflows",
				Tenant:   tenant,
				Body:     testutils.WithString(t, tt.request),
				Headers:  headers,
			})
			assert.Equal(t, tt.expectedStatus, w.Code, w.Body.String())
		})
	}
}

func TestWorkflowControllerCreateWorkflow_InsufficientApprovers(t *testing.T) {
	t.Parallel()

	idmPlugin := testplugins.NewTestIdentityManagement()
	db, sv, tenant, keyStorage := startAPIWorkflows(t, idmPlugin)
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	r := cmksql.NewRepository(db)

	authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())

	// Register user first
	idmPlugin.PutUser(identitymanagement.User{ID: authClient.Identifier})

	// Register the authClient's group in the IDM plugin with only 1 member (insufficient)
	groupSCIMID := uuid.NewString()
	idmPlugin.PutGroup(authClient.Group.IAMIdentifier, groupSCIMID)
	// Add only 1 member (initiator) - insufficient for requiredApprovals=2
	idmPlugin.PutGroupMembers(groupSCIMID, []string{
		authClient.Identifier,
	})

	setupTestWorkflowControllerCreateWorkflow(t, r, ctx, authClient, idmPlugin)

	requestBody := `{
		"actionType":"UNLINK",
		"artifactID":"` + systemID + `",
		"artifactType":"SYSTEM"
	}`

	w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
		Method:   http.MethodPost,
		Endpoint: "/workflows",
		Tenant:   tenant,
		Body:     testutils.WithString(t, requestBody),
		Headers:  signedHeadersFromClientMapWorkflow(t, keyStorage, authClient.GetClientMap()),
	})

	// Verify HTTP 400 error response
	assert.Equal(t, http.StatusBadRequest, w.Code)

	// Parse error response
	var errResponse cmkapi.ErrorMessage
	err := json.Unmarshal(w.Body.Bytes(), &errResponse)
	assert.NoError(t, err)

	// Verify error code
	assert.Equal(t, apierrors.WorkflowGroupNotSufficientMembers, errResponse.Error.Code)

	// Verify context fields are present
	assert.NotNil(t, errResponse.Error.Context, "error context should be present")
}

func TestWorkflowControllerCheckCreateWorkflowAuthz(t *testing.T) {
	t.Parallel()

	requests := []string{
		`{
			"actionType":"UNLINK",
			"artifactID":"` + systemID + `",
			"artifactType":"SYSTEM"
		}`,
		`{
			"actionType":"LINK",
			"artifactID":"` + systemID + `",
			"artifactType":"SYSTEM",
			"parameters": "` + keyConfigID + `"
		}`,
		`{
			"actionType":"SWITCH",
			"artifactID":"` + systemID + `",
			"artifactType":"SYSTEM",
			"parameters": "` + keyConfigID + `"
		}`,
	}

	// Test allowed scenarios
	for _, request := range requests {
		t.Run("TestWorkflowControllerCheckCreateWorkflowAuthz_InKAGroup", func(t *testing.T) {
			idmPlugin := testplugins.NewTestIdentityManagement()
			db, sv, tenant, keyStorage := startAPIWorkflows(t, idmPlugin)
			ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
			r := cmksql.NewRepository(db)

			keyAdminAuthClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())

			// Register the authClient's group in the IDM plugin so CheckWorkflow can auto-assign approvers
			groupSCIMID := uuid.NewString()
			idmPlugin.PutGroup(keyAdminAuthClient.Group.IAMIdentifier, groupSCIMID)
			// Add test users to the group (at least 2 required for minimum approval count)
			idmPlugin.PutGroupMembers(groupSCIMID, []string{
				"00000000-0000-0000-0000-100000000001", // user1 from default IDM users
				"00000000-0000-0000-0000-100000000002", // user2 from default IDM users
			})

			setupTestWorkflowControllerCreateWorkflow(t, r, ctx, keyAdminAuthClient, idmPlugin)

			businessUserData := &auth.ClientData{
				Identifier: keyAdminAuthClient.Identifier,
				Groups:     []string{keyAdminAuthClient.Group.IAMIdentifier},
			}

			privateKey, ok := keyStorage.GetPrivateKey(0)
			assert.True(t, ok, "test key should exist")
			headers := testutils.NewSignedBusinessUserDataHeaders(t, businessUserData, privateKey, 0)

			w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
				Method:   http.MethodPost,
				Endpoint: "/workflows/check",
				Tenant:   tenant,
				Body:     testutils.WithString(t, request),
				Headers:  headers,
			})
			assert.Equal(t, http.StatusOK, w.Code, w.Body.String())

			w = testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
				Method:   http.MethodPost,
				Endpoint: "/workflows",
				Tenant:   tenant,
				Body:     testutils.WithString(t, request),
				Headers:  headers,
			})
			assert.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		})
	}

	// Test forbidden scenarios
	idmPlugin := testplugins.NewTestIdentityManagement()
	db, sv, tenant, keyStorage := startAPIWorkflows(t, idmPlugin)
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	r := cmksql.NewRepository(db)

	keyAdminAuthClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())

	// Register the authClient's group in the IDM plugin so CheckWorkflow can auto-assign approvers
	groupSCIMID := uuid.NewString()
	idmPlugin.PutGroup(keyAdminAuthClient.Group.IAMIdentifier, groupSCIMID)
	// Add test users to the group (at least 2 required for minimum approval count)
	idmPlugin.PutGroupMembers(groupSCIMID, []string{
		"00000000-0000-0000-0000-100000000001", // user1 from default IDM users
		"00000000-0000-0000-0000-100000000002", // user2 from default IDM users
	})

	setupTestWorkflowControllerCreateWorkflow(t, r, ctx, keyAdminAuthClient, idmPlugin)

	keyAdmin2AuthClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())
	tenantAdminAuthClient := testutils.NewAuthClient(ctx, t, r, testutils.WithTenantAdminRole())
	auditorAuthClient := testutils.NewAuthClient(ctx, t, r, testutils.WithAuditorRole())

	tests := []struct {
		name                 string
		clientMap            map[any]any
		expectedCheckStatus  int
		expectedCreateStatus int
	}{
		{
			name:      "TestWorkflowControllerCheckCreateWorkflowAuthz_InOtherKAGroup",
			clientMap: keyAdmin2AuthClient.GetClientMap(),
		},
		{
			name:      "TestWorkflowControllerCheckCreateWorkflowAuthz_InTAGroup",
			clientMap: tenantAdminAuthClient.GetClientMap(),
		},
		{
			name:      "TestWorkflowControllerCheckCreateWorkflowAuthz_InTAuditGroup",
			clientMap: auditorAuthClient.GetClientMap(),
		},
	}

	for _, tt := range tests {
		for _, request := range requests {
			t.Run(tt.name, func(t *testing.T) {
				w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
					Method:   http.MethodPost,
					Endpoint: "/workflows/check",
					Tenant:   tenant,
					Body:     testutils.WithString(t, request),
					Headers:  signedHeadersFromClientMapWorkflow(t, keyStorage, tt.clientMap),
				})
				assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())

				w = testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
					Method:   http.MethodPost,
					Endpoint: "/workflows",
					Tenant:   tenant,
					Body:     testutils.WithString(t, request),
					Headers:  signedHeadersFromClientMapWorkflow(t, keyStorage, tt.clientMap),
				})
				assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
			})
		}
	}

	keyConfigWithoutUserID := "7a3834b8-1e41-4adc-cda2-73c72ad1d561"

	keyConfigWithoutUser := testutils.NewKeyConfig(func(c *model.KeyConfiguration) {
		c.ID = uuid.MustParse(keyConfigWithoutUserID)
	})

	tests2 := []struct {
		name                 string
		request              string
		expectedCheckStatus  int
		expectedCreateStatus int
	}{
		{
			name: "TestWorkflowControllerCheckCreateWorkflowAuthz_InLinkSystem",
			request: `{
				"actionType":"LINK",
				"artifactID":"` + systemID + `",
				"artifactType":"SYSTEM",
				"parameters": "` + keyConfigID + `"}`,
			expectedCheckStatus:  http.StatusOK,
			expectedCreateStatus: http.StatusCreated,
		},
		{
			name: "TestWorkflowControllerCheckCreateWorkflowAuthz_InSwitchSystem",
			request: `{
				"actionType":"SWITCH",
				"artifactID":"` + systemID + `",
				"artifactType":"SYSTEM",
				"parameters": "` + keyConfigID + `"}`,
			expectedCheckStatus:  http.StatusOK,
			expectedCreateStatus: http.StatusCreated,
		},
		{
			name: "TestWorkflowControllerCheckCreateWorkflowAuthz_NotInLinkSystem",
			request: `{
				"actionType":"LINK",
				"artifactID":"` + systemID + `",
				"artifactType":"SYSTEM",
				"parameters": "` + keyConfigWithoutUserID + `"}`,
			expectedCheckStatus:  http.StatusForbidden,
			expectedCreateStatus: http.StatusForbidden,
		},
		{
			name: "TestWorkflowControllerCheckCreateWorkflowAuthz_NotInSwitchSystem",
			request: `{
				"actionType":"SWITCH",
				"artifactID":"` + systemID + `",
				"artifactType":"SYSTEM",
				"parameters": "` + keyConfigWithoutUserID + `"}`,
			expectedCheckStatus:  http.StatusForbidden,
			expectedCreateStatus: http.StatusForbidden,
		},
	}

	for _, tt := range tests2 {
		t.Run(tt.name, func(t *testing.T) {
			idmPlugin := testplugins.NewTestIdentityManagement()
			db, sv, tenant, keyStorage := startAPIWorkflows(t, idmPlugin)
			ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
			r := cmksql.NewRepository(db)

			authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())
			// Register the authClient's group in the IDM plugin so CheckWorkflow can auto-assign approvers
			groupSCIMID := uuid.NewString()
			idmPlugin.PutGroup(authClient.Group.IAMIdentifier, groupSCIMID)
			// Add test users to the group (at least 2 required for minimum approval count)
			idmPlugin.PutGroupMembers(groupSCIMID, []string{
				"00000000-0000-0000-0000-100000000001", // user1 from default IDM users
				"00000000-0000-0000-0000-100000000002", // user2 from default IDM users
			})

			idmPlugin.PutUser(identitymanagement.User{ID: authClient.Identifier})
			setupTestWorkflowControllerCreateWorkflow(t, r, ctx, authClient, idmPlugin)
			businessUserData := &auth.ClientData{
				Identifier: authClient.Identifier,
				Groups:     []string{authClient.Group.IAMIdentifier},
			}
			privateKey, ok := keyStorage.GetPrivateKey(0)
			assert.True(t, ok, "test key should exist")
			headers := testutils.NewSignedBusinessUserDataHeaders(t, businessUserData, privateKey, 0)

			testutils.CreateTestEntities(ctx, t, r, keyConfigWithoutUser)

			w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
				Method:   http.MethodPost,
				Endpoint: "/workflows/check",
				Tenant:   tenant,
				Body:     testutils.WithString(t, tt.request),
				Headers:  headers,
			})
			assert.Equal(t, tt.expectedCheckStatus, w.Code, w.Body.String())

			w = testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
				Method:   http.MethodPost,
				Endpoint: "/workflows",
				Tenant:   tenant,
				Body:     testutils.WithString(t, tt.request),
				Headers:  headers,
			})
			assert.Equal(t, tt.expectedCreateStatus, w.Code, w.Body.String())
		})
	}
}

func TestWorkflowControllerGetByID(t *testing.T) {
	t.Parallel()

	idmPlugin := testplugins.NewTestIdentityManagement(
		testplugins.WithGroups(map[string]string{}),
		testplugins.WithGroupMembership(map[string][]string{}),
	)
	db, sv, tenant, keyStorage := startAPIWorkflows(t, idmPlugin)
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	r := cmksql.NewRepository(db)

	authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole(), testutils.WithIdentifier(userID))

	// Register the authClient's group with the test identity management plugin
	// so eligibility checks can query group membership
	testGroupSCIMID := authClient.Group.IAMIdentifier + "-SCIM"
	idmPlugin.PutUser(identitymanagement.User{ID: authClient.Identifier})
	idmPlugin.PutGroup(authClient.Group.IAMIdentifier, testGroupSCIMID)
	idmPlugin.PutGroupMembers(testGroupSCIMID, []string{authClient.Identifier})

	workflows := createTestWorkflows(ctx, t, r, authClient, idmPlugin)

	tests := []struct {
		name              string
		workflowID        string
		sideEffect        func() func()
		userID            string
		expectedStatus    int
		approverGroupName string
	}{
		{
			name:           "TestWorkflowControllerGetByID_Okay_KeyDelete",
			workflowID:     workflows[0].ID.String(),
			userID:         workflows[0].InitiatorID,
			expectedStatus: http.StatusOK,
		},
		{
			name:           "TestWorkflowControllerGetByID_Okay_SystemLink",
			workflowID:     workflows[2].ID.String(),
			userID:         workflows[2].InitiatorID,
			expectedStatus: http.StatusOK,
		},
		{
			name:           "TestWorkflowControllerGetByID_InvalidUUID",
			workflowID:     "invalid-uuid",
			userID:         userID,
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:           "TestWorkflowControllerGetByID_NotFound",
			workflowID:     uuid.NewString(),
			userID:         userID,
			expectedStatus: http.StatusNotFound,
		},
		{
			name: "TestWorkflowControllerGetByID_InternalError",
			sideEffect: func() func() {
				errForced := testutils.NewDBErrorForced(db, errMockInternalError)
				errForced.WithQuery().Register()

				return errForced.Unregister
			},
			workflowID:     workflows[0].ID.String(),
			userID:         userID,
			expectedStatus: http.StatusInternalServerError,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.sideEffect != nil {
				teardown := tt.sideEffect()
				defer teardown()
			}

			w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
				Method:   http.MethodGet,
				Endpoint: "/workflows/" + tt.workflowID,
				Tenant:   tenant,
				Headers: signedHeadersFromClientMapWorkflow(t, keyStorage, authClient.GetClientMap(
					testutils.WithOverriddenIdentifier(tt.userID))),
			})

			assert.Equal(t, tt.expectedStatus, w.Code)

			if tt.expectedStatus == http.StatusOK {
				response := testutils.GetJSONBody[cmkapi.Workflow](t, w)
				assert.Equal(t, tt.workflowID, response.Id.String())
				assert.Equal(t, tt.userID, response.InitiatorID)
				assert.NotNil(t, response.ArtifactName)
				assert.NotEmpty(t, response.AvailableTransitions)
				assert.NotNil(t, response.ApprovalSummary)
			}
		})
	}
}

func TestWorkflowControllerListWorkflows(t *testing.T) {
	t.Parallel()

	idmPlugin := testplugins.NewTestIdentityManagement()
	db, sv, tenant, keyStorage := startAPIWorkflows(t, idmPlugin)
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	r := cmksql.NewRepository(db)

	keyAdminAuthClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())
	workflows := createTestWorkflows(ctx, t, r, keyAdminAuthClient, idmPlugin)

	auditorAuthClient := testutils.NewAuthClient(ctx, t, r,
		testutils.WithAuditorRole(), testutils.WithIdentifier(keyAdminAuthClient.Identifier))

	tests := []struct {
		name           string
		sideEffect     func() func()
		clientMap      map[any]any
		expectedStatus int
		expectedCount  int
		count          bool
		orderby        string
	}{
		{
			name:           "TestWorkflowControllerListWorkflows_Okay_AsAuditor",
			clientMap:      auditorAuthClient.GetClientMap(),
			expectedStatus: http.StatusOK,
			expectedCount:  3,
			count:          false,
		},
		{
			name: "TestWorkflowControllerListWorkflows_Okay_AsInitiator",
			clientMap: keyAdminAuthClient.GetClientMap(
				testutils.WithOverriddenIdentifier(workflows[0].InitiatorID)),
			expectedStatus: http.StatusOK,
			expectedCount:  1,
			count:          false,
		},
		{
			name:           "TestWorkflowControllerListWorkflows_Okay_AsApprover",
			clientMap:      keyAdminAuthClient.GetClientMap(),
			expectedStatus: http.StatusOK,
			expectedCount:  2,
			count:          false,
		},
		{
			name:           "TestWorkflowControllerListWorkflowsWithCount_Okay_AsAuditor",
			clientMap:      auditorAuthClient.GetClientMap(),
			expectedStatus: http.StatusOK,
			expectedCount:  3,
			count:          true,
		},
		{
			name: "TestWorkflowControllerListWorkflowsWithCount_Okay_AsInitiator",
			clientMap: keyAdminAuthClient.GetClientMap(
				testutils.WithOverriddenIdentifier(workflows[0].InitiatorID)),
			expectedStatus: http.StatusOK,
			expectedCount:  1,
			count:          true,
		},
		{
			name:           "TestWorkflowControllerListWorkflowsWithCount_Okay_AsApprover",
			clientMap:      keyAdminAuthClient.GetClientMap(),
			expectedStatus: http.StatusOK,
			expectedCount:  2,
			count:          true,
		},
		{
			name:           "TestWorkflowControllerListWorkflows_OrderByCreatedAt",
			clientMap:      auditorAuthClient.GetClientMap(),
			expectedStatus: http.StatusOK,
			expectedCount:  3,
			orderby:        "createdAt desc",
		},
		{
			name:           "TestWorkflowControllerListWorkflows_InvalidOrderby",
			clientMap:      auditorAuthClient.GetClientMap(),
			expectedStatus: http.StatusBadRequest,
			orderby:        "bogus",
		},
		{
			name:      "TestWorkflowControllerListWorkflows_InternalError",
			clientMap: auditorAuthClient.GetClientMap(),
			sideEffect: func() func() {
				errForced := testutils.NewDBErrorForced(db, errMockInternalError)
				errForced.WithQuery().Register()

				return errForced.Unregister
			},
			expectedStatus: http.StatusInternalServerError,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.sideEffect != nil {
				teardown := tt.sideEffect()
				defer teardown()
			}

			path := "/workflows"
			if tt.count {
				path += "?$count=true"
			}
			if tt.orderby != "" {
				sep := "?"
				if strings.Contains(path, "?") {
					sep = "&"
				}
				path += sep + "$orderby=" + url.QueryEscape(tt.orderby)
			}

			w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
				Method:   http.MethodGet,
				Endpoint: path,
				Tenant:   tenant,
				Headers:  signedHeadersFromClientMapWorkflow(t, keyStorage, tt.clientMap),
			})

			assert.Equal(t, tt.expectedStatus, w.Code)

			if tt.expectedStatus == http.StatusOK {
				response := testutils.GetJSONBody[cmkapi.WorkflowList](t, w)

				if tt.count {
					assert.Equal(t, tt.expectedCount, *response.Count)
					assert.Len(t, response.Value, tt.expectedCount)
				} else {
					assert.Nil(t, response.Count)
					assert.Len(t, response.Value, tt.expectedCount)
				}
			}
		})
	}
}

func TestWorkflowControllerListWorkflows_OrderedByCreatedAtDesc(t *testing.T) {
	t.Parallel()

	idmPlugin := testplugins.NewTestIdentityManagement()
	db, sv, tenant, keyStorage := startAPIWorkflows(t, idmPlugin)
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	r := cmksql.NewRepository(db)

	auditorAuthClient := testutils.NewAuthClient(ctx, t, r, testutils.WithAuditorRole())

	baseTime := time.Now()

	wf1 := testutils.NewWorkflow(func(w *model.Workflow) {
		w.State = model.WorkflowStateInitial
		w.ActionType = model.WorkflowActionTypeDelete
		w.ArtifactType = model.WorkflowArtifactTypeKey
		w.ArtifactID = uuid.New()
		w.CreatedAt = baseTime.Add(-2 * time.Hour)
		w.UpdatedAt = baseTime.Add(-2 * time.Hour)
	})
	wf2 := testutils.NewWorkflow(func(w *model.Workflow) {
		w.State = model.WorkflowStateInitial
		w.ActionType = model.WorkflowActionTypeDelete
		w.ArtifactType = model.WorkflowArtifactTypeKey
		w.ArtifactID = uuid.New()
		w.CreatedAt = baseTime.Add(-1 * time.Hour)
		w.UpdatedAt = baseTime.Add(-1 * time.Hour)
	})
	wf3 := testutils.NewWorkflow(func(w *model.Workflow) {
		w.State = model.WorkflowStateInitial
		w.ActionType = model.WorkflowActionTypeDelete
		w.ArtifactType = model.WorkflowArtifactTypeKey
		w.ArtifactID = uuid.New()
		w.CreatedAt = baseTime
		w.UpdatedAt = baseTime
	})

	testutils.CreateTestEntities(ctx, t, r, wf1, wf2, wf3)

	w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
		Method:   http.MethodGet,
		Endpoint: "/workflows",
		Tenant:   tenant,
		Headers:  signedHeadersFromClientMapWorkflow(t, keyStorage, auditorAuthClient.GetClientMap()),
	})

	assert.Equal(t, http.StatusOK, w.Code)

	response := testutils.GetJSONBody[cmkapi.WorkflowList](t, w)
	assert.Len(t, response.Value, 3)

	assert.Equal(t, wf3.ID, *response.Value[0].Id, "First result should be the newest workflow")
	assert.Equal(t, wf2.ID, *response.Value[1].Id, "Second result should be the middle workflow")
	assert.Equal(t, wf1.ID, *response.Value[2].Id, "Third result should be the oldest workflow")
}

func TestWorkflowControllerGetWorkflowsAuthz(t *testing.T) {
	t.Parallel()

	idmPlugin := testplugins.NewTestIdentityManagement()
	db, sv, tenant, keyStorage := startAPIWorkflows(t, idmPlugin)
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	r := cmksql.NewRepository(db)

	auditorAuthClient := testutils.NewAuthClient(ctx, t, r,
		testutils.WithAuditorRole(), testutils.WithIdentifier(userID))
	keyAdminAuthClient := testutils.NewAuthClient(ctx, t, r,
		testutils.WithKeyAdminRole(), testutils.WithIdentifier(userID))

	user1ID := uuid.NewString()
	user2ID := uuid.NewString()

	idmPlugin.PutUser(identitymanagement.User{ID: user1ID})
	idmPlugin.PutUser(identitymanagement.User{ID: userID})
	idmPlugin.PutGroup(keyAdminAuthClient.Group.IAMIdentifier, keyAdminAuthClient.Group.IAMIdentifier)

	workflow := testutils.NewWorkflow(func(w *model.Workflow) {
		w.Tasks = []model.WorkflowTask{{ID: uuid.New(), UserID: user2ID, AssigneeRole: model.AssigneeRoleApprover}}
		w.InitiatorID = user1ID
	})

	workflow2 := testutils.NewWorkflow(func(w *model.Workflow) {
		w.Tasks = []model.WorkflowTask{{ID: uuid.New(), UserID: userID, AssigneeRole: model.AssigneeRoleApprover}}
		w.InitiatorID = user1ID
	})

	workflow3 := testutils.NewWorkflow(func(w *model.Workflow) {
		w.Tasks = []model.WorkflowTask{{ID: uuid.New(), UserID: user2ID, AssigneeRole: model.AssigneeRoleApprover}}
		w.InitiatorID = userID
	})

	workflow4 := testutils.NewWorkflow(func(w *model.Workflow) {
		w.Tasks = []model.WorkflowTask{{ID: uuid.New(), UserID: user2ID, AssigneeRole: model.AssigneeRoleApprover}}
		w.InitiatorID = userID
	})

	allWorkflows := []*model.Workflow{workflow, workflow2, workflow3, workflow4}

	testutils.CreateTestEntities(
		ctx,
		t,
		r,
		workflow,
		workflow2,
		workflow3,
		workflow4,
		testutils.NewWorkflowApproverGroup(func(wag *model.WorkflowApproverGroup) {
			wag.WorkflowID = workflow.ID
			wag.GroupID = keyAdminAuthClient.Group.ID
		}),
		testutils.NewWorkflowApproverGroup(func(wag *model.WorkflowApproverGroup) {
			wag.WorkflowID = workflow2.ID
			wag.GroupID = keyAdminAuthClient.Group.ID
		}),
		testutils.NewWorkflowApproverGroup(func(wag *model.WorkflowApproverGroup) {
			wag.WorkflowID = workflow3.ID
			wag.GroupID = keyAdminAuthClient.Group.ID
		}),
		testutils.NewWorkflowApproverGroup(func(wag *model.WorkflowApproverGroup) {
			wag.WorkflowID = workflow4.ID
			wag.GroupID = keyAdminAuthClient.Group.ID
		}),
	)

	tests := []struct {
		name             string
		authClient       testutils.AuthBusinessUserData
		allowedWorkflows []*model.Workflow
	}{
		{
			name:             "user in key admin group",
			authClient:       keyAdminAuthClient,
			allowedWorkflows: []*model.Workflow{workflow2, workflow3, workflow4},
		},
		{
			name:             "user in auditor group",
			authClient:       auditorAuthClient,
			allowedWorkflows: []*model.Workflow{workflow, workflow2, workflow3, workflow4},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
				Method:   http.MethodGet,
				Endpoint: "/workflows?$count=true",
				Tenant:   tenant,
				Headers:  signedHeadersFromClientMapWorkflow(t, keyStorage, tt.authClient.GetClientMap()),
			})

			assert.Equal(t, http.StatusOK, w.Code)
			response := testutils.GetJSONBody[cmkapi.WorkflowList](t, w)
			assert.Equal(t, len(tt.allowedWorkflows), *response.Count)

			for _, wf := range allWorkflows {
				w = testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
					Method:   http.MethodGet,
					Endpoint: "/workflows/" + wf.ID.String(),
					Tenant:   tenant,
					Headers:  signedHeadersFromClientMapWorkflow(t, keyStorage, tt.authClient.GetClientMap()),
				})

				containsFunc := func(allowedWf *model.Workflow) bool {
					return allowedWf.ID == wf.ID
				}

				if slices.ContainsFunc(tt.allowedWorkflows, containsFunc) {
					assert.Equal(t, http.StatusOK, w.Code)
				} else {
					assert.Equal(t, http.StatusNotFound, w.Code)
				}
			}
		})
	}
}

func TestWorkflowControllerListWorkflowsWithPagination(t *testing.T) {
	t.Parallel()

	idmPlugin := testplugins.NewTestIdentityManagement()
	db, sv, tenant, keyStorage := startAPIWorkflows(t, idmPlugin)
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	r := cmksql.NewRepository(db)

	authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithAuditorRole())

	for range totalRecordCount {
		workflow := testutils.NewWorkflow(func(_ *model.Workflow) {})
		idmPlugin.PutUser(identitymanagement.User{ID: workflow.InitiatorID})
		testutils.CreateTestEntities(ctx, t, r, workflow)
	}

	tests := []struct {
		name               string
		query              string
		sideEffect         func() func()
		expectedStatus     int
		expectedSize       int
		expectedTotalCount int
		count              bool
	}{
		{
			name:               "GetWorkflowsDefaultPaginationValuesWithCount",
			query:              "/workflows?$count=true",
			expectedStatus:     http.StatusOK,
			expectedTotalCount: 21,
			expectedSize:       20,
			count:              true,
		},
		{
			name:           "GetWorkflowsDefaultPaginationValues",
			query:          "/workflows",
			expectedStatus: http.StatusOK,
			count:          false,
			expectedSize:   20,
		},
		{
			name:           "GetWorkflowsTopZero",
			query:          "/workflows?$top=0",
			count:          false,
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:               "GetWorkflowsOnlyTopParam",
			query:              "/workflows?$top=1",
			expectedStatus:     http.StatusOK,
			count:              false,
			expectedTotalCount: totalRecordCount,
			expectedSize:       1,
		},
		{
			name:           "GetWorkflows_Skip_0_Top_10",
			query:          "/workflows?$skip=0&$top=10",
			expectedStatus: http.StatusOK,
			count:          false,
			expectedSize:   10,
		},
		{
			name:               "GetWorkflows_Skip_0_Top_10_Count",
			query:              "/workflows?$skip=0&$top=10&$count=true",
			expectedStatus:     http.StatusOK,
			count:              true,
			expectedTotalCount: 21,
			expectedSize:       10,
		},
		{
			name:               "GetWorkflows_Skip_20_Top_10_Count",
			query:              "/workflows?$skip=20&$top=10&$count=true",
			expectedStatus:     http.StatusOK,
			count:              true,
			expectedTotalCount: 21,
			expectedSize:       1,
		},
		{
			name:           "GetWorkflows_Skip_20_Top_10",
			query:          "/workflows?$skip=20&$top=10",
			expectedStatus: http.StatusOK,
			count:          false,
			expectedSize:   1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.sideEffect != nil {
				teardown := tt.sideEffect()
				defer teardown()
			}

			w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
				Method:   http.MethodGet,
				Endpoint: tt.query,
				Tenant:   tenant,
				Headers:  signedHeadersFromClientMapWorkflow(t, keyStorage, authClient.GetClientMap()),
			})

			assert.Equal(t, tt.expectedStatus, w.Code)

			if tt.expectedStatus == http.StatusOK {
				response := testutils.GetJSONBody[cmkapi.WorkflowList](t, w)
				assert.Len(t, response.Value, tt.expectedSize)

				if tt.count {
					assert.Equal(t, tt.expectedTotalCount, *response.Count)
				} else {
					assert.Nil(t, response.Count)
				}
			}
		})
	}
}

func TestWorkflowControllerTransitionWorkflow(t *testing.T) {
	t.Parallel()

	idmPlugin := testplugins.NewTestIdentityManagement()
	db, sv, tenant, keyStorage := startAPIWorkflows(t, idmPlugin)
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	r := cmksql.NewRepository(db)

	authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithKeyAdminRole())
	createTestWorkflows(ctx, t, r, authClient, idmPlugin)

	workflowID := uuid.New()
	initiatorID := uuid.NewString()
	approverID01 := uuid.NewString()
	approverID02 := uuid.NewString()

	idmPlugin.PutUser(identitymanagement.User{ID: initiatorID})

	wfMutator := testutils.NewMutator(func() model.Workflow {
		return model.Workflow{
			ID:           workflowID,
			State:        model.WorkflowStateInitial,
			InitiatorID:  initiatorID,
			ArtifactType: "KEY",
			ArtifactID:   uuid.New(),
			ActionType:   "DELETE",
			Tasks: []model.WorkflowTask{
				{ID: uuid.New(), UserID: approverID01, AssigneeRole: model.AssigneeRoleApprover, Approved: repo.SQLNullBoolNull, WorkflowID: workflowID},
				{ID: uuid.New(), UserID: approverID02, AssigneeRole: model.AssigneeRoleApprover, Approved: repo.SQLNullBoolNull, WorkflowID: workflowID},
			},
		}
	})

	tests := []struct {
		name           string
		workflow       model.Workflow
		workflowID     string
		actorID        string
		request        string
		expectedStatus int
		expectedState  model.WorkflowState
	}{
		{
			name:       "TestWorkflowControllerTransitionWorkflow_Approve_From_Initial",
			workflow:   wfMutator(),
			workflowID: workflowID.String(),
			request: `{
				"transition": "APPROVE"
			}`,
			actorID:        approverID01,
			expectedStatus: http.StatusBadRequest,
		},
		{
			name: "TestWorkflowControllerTransitionWorkflow_Approve_As_Initiator",
			workflow: wfMutator(func(w *model.Workflow) {
				w.State = model.WorkflowStateWaitApproval
			}),
			workflowID: workflowID.String(),
			request: `{
				"transition": "APPROVE"
			}`,
			actorID:        initiatorID,
			expectedStatus: http.StatusBadRequest,
		},
		{
			name: "TestWorkflowControllerTransitionWorkflow_Approve_As_First_Approver",
			workflow: wfMutator(func(w *model.Workflow) {
				w.State = model.WorkflowStateWaitApproval
			}),
			workflowID: workflowID.String(),
			request: `{
				"transition": "APPROVE"
			}`,
			actorID:        approverID01,
			expectedStatus: http.StatusOK,
			expectedState:  model.WorkflowStateWaitApproval,
		},
		{
			name: "TestWorkflowControllerTransitionWorkflow_Approve_As_Second_Approver",
			workflow: wfMutator(func(w *model.Workflow) {
				w.State = model.WorkflowStateWaitApproval
				w.Tasks = []model.WorkflowTask{
					{ID: uuid.New(), UserID: approverID01, AssigneeRole: model.AssigneeRoleApprover, Approved: sql.NullBool{Bool: true, Valid: true}, WorkflowID: workflowID},
					{ID: uuid.New(), UserID: approverID02, AssigneeRole: model.AssigneeRoleApprover, Approved: repo.SQLNullBoolNull, WorkflowID: workflowID},
				}
			}),
			workflowID: workflowID.String(),
			request: `{
				"transition": "APPROVE"
			}`,
			actorID:        approverID02,
			expectedStatus: http.StatusOK,
			expectedState:  model.WorkflowStateWaitConfirmation,
		},
		{
			name:       "TestWorkflowControllerTransitionWorkflow_Reject_From_Initial",
			workflow:   wfMutator(),
			workflowID: workflowID.String(),
			request: `{
				"transition": "REJECT"
			}`,
			actorID:        approverID01,
			expectedStatus: http.StatusBadRequest,
		},
		{
			name: "TestWorkflowControllerTransitionWorkflow_Reject_As_Initiator",
			workflow: wfMutator(func(w *model.Workflow) {
				w.State = model.WorkflowStateWaitApproval
			}),
			workflowID: workflowID.String(),
			request: `{
				"transition": "REJECT"
			}`,
			actorID:        initiatorID,
			expectedStatus: http.StatusBadRequest,
		},
		{
			name: "TestWorkflowControllerTransitionWorkflow_Revoke",
			workflow: wfMutator(func(w *model.Workflow) {
				w.State = model.WorkflowStateWaitApproval
			}),
			workflowID: workflowID.String(),
			request: `{
				"transition": "REVOKE"
			}`,
			actorID:        initiatorID,
			expectedStatus: http.StatusOK,
			expectedState:  model.WorkflowStateRevoked,
		},
		{
			name: "TestWorkflowControllerTransitionWorkflow_Revoke_From_Revoked",
			workflow: wfMutator(func(w *model.Workflow) {
				w.State = model.WorkflowStateRevoked
			}),
			workflowID: workflowID.String(),
			request: `{
				"transition": "REVOKE"
			}`,
			actorID:        initiatorID,
			expectedStatus: http.StatusBadRequest,
		},
		{
			name: "TestWorkflowControllerTransitionWorkflow_Confirm",
			workflow: wfMutator(func(w *model.Workflow) {
				w.State = model.WorkflowStateWaitConfirmation
			}),
			workflowID: workflowID.String(),
			request: `{
				"transition": "CONFIRM"
			}`,
			actorID:        initiatorID,
			expectedStatus: http.StatusOK,
			expectedState:  model.WorkflowStateFailed,
		},
		{
			name: "TestWorkflowControllerTransitionWorkflow_Confirm_As_Approver",
			workflow: wfMutator(func(w *model.Workflow) {
				w.State = model.WorkflowStateWaitConfirmation
			}),
			workflowID: workflowID.String(),
			request: `{
				"transition": "CONFIRM"
			}`,
			actorID:        approverID01,
			expectedStatus: http.StatusBadRequest,
		},
		{
			name: "TestWorkflowControllerTransitionWorkflow_Confirm_From_Wait_Approval",
			workflow: wfMutator(func(w *model.Workflow) {
				w.State = model.WorkflowStateWaitApproval
			}),
			workflowID: workflowID.String(),
			request: `{
				"transition": "CONFIRM"
			}`,
			actorID:        initiatorID,
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:           "TestWorkflowControllerTransitionWorkflow_MalformedRequest",
			workflow:       wfMutator(),
			workflowID:     workflowID.String(),
			request:        `invalid-json`,
			actorID:        approverID01,
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:       "TestWorkflowControllerTransitionWorkflow_InvalidUUID",
			workflow:   wfMutator(),
			workflowID: "invalid-uuid",
			request: `{
				"transition": "APPROVE"
			}`,
			actorID:        approverID01,
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:       "TestWorkflowControllerTransitionWorkflow_NotFound",
			workflow:   wfMutator(),
			workflowID: uuid.NewString(),
			request: `{
				"transition": "APPROVE"
			}`,
			actorID:        approverID01,
			expectedStatus: http.StatusNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutils.CreateTestEntities(ctx, t, r, &tt.workflow)

			defer func() {
				for _, approver := range tt.workflow.Tasks {
					testutils.DeleteTestEntities(ctx, t, r, &approver)
				}

				testutils.DeleteTestEntities(ctx, t, r, &tt.workflow)
			}()

			w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
				Method:   http.MethodPost,
				Endpoint: fmt.Sprintf("/workflows/%s/state", tt.workflowID),
				Tenant:   tenant,
				Body:     testutils.WithString(t, tt.request),
				Headers: signedHeadersFromClientMapWorkflow(t, keyStorage, authClient.GetClientMap(
					testutils.WithOverriddenIdentifier(tt.actorID))),
			})

			assert.Equal(t, tt.expectedStatus, w.Code)

			if tt.expectedState != "" {
				id, err := uuid.Parse(tt.workflowID)
				assert.NoError(t, err)

				workflow := &model.Workflow{ID: id}

				_, err = r.First(ctx, workflow, *repo.NewQuery())
				assert.NoError(t, err)
				assert.Equal(t, tt.expectedState, workflow.State)
			}
		})
	}
}

func TestWorkflowControllerListWorkflows_WithFilters(t *testing.T) {
	t.Parallel()

	idmPlugin := testplugins.NewTestIdentityManagement()
	db, sv, tenant, keyStorage := startAPIWorkflows(t, idmPlugin)
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	r := cmksql.NewRepository(db)

	authClient := testutils.NewAuthClient(ctx, t, r, testutils.WithAuditorRole())
	workflows := createTestWorkflows(ctx, t, r, authClient, idmPlugin)

	tests := []struct {
		name           string
		query          string
		expectedStatus int
		expectedCount  int
	}{
		{
			name:           "FilterByState_ValidState",
			query:          "/workflows?$filter=state eq 'REVOKED'",
			expectedStatus: http.StatusOK,
			expectedCount:  1,
		},
		{
			name:           "FilterByState_InvalidState",
			query:          "/workflows?$filter=state eq 'INVALID_STATE'",
			expectedStatus: http.StatusBadRequest,
			expectedCount:  0,
		},
		{
			name:           "FilterByArtifactType_ValidType",
			query:          "/workflows?$filter=artifactType eq 'KEY'",
			expectedStatus: http.StatusOK,
			expectedCount:  2,
		},
		{
			name:           "FilterByArtifactType_InvalidType",
			query:          "/workflows?$filter=artifactType eq 'INVALID_TYPE'",
			expectedStatus: http.StatusBadRequest,
			expectedCount:  0,
		},
		{
			name:           "FilterByActionType_ValidType",
			query:          "/workflows?$filter=actionType eq 'UPDATE_STATE'",
			expectedStatus: http.StatusOK,
			expectedCount:  1,
		},
		{
			name:           "FilterByActionType_ValidArtifactName",
			query:          fmt.Sprintf("/workflows?$filter=artifactName eq '%s'", *workflows[1].ArtifactName),
			expectedStatus: http.StatusOK,
			expectedCount:  1,
		},
		{
			name: "FilterByActionType_ValidParametersResourceName",
			query: fmt.Sprintf("/workflows?$filter=parametersResourceName eq '%s'",
				*workflows[2].ParametersResourceName),
			expectedStatus: http.StatusOK,
			expectedCount:  1,
		},
		{
			name:           "FilterByActionType_InvalidType",
			query:          "/workflows?$filter=actionType eq 'INVALID_ACTION'",
			expectedStatus: http.StatusBadRequest,
			expectedCount:  0,
		},
		{
			name:           "FilterByMultipleParameters",
			query:          "/workflows?$filter=state eq 'REVOKED' and artifactType eq 'KEY' and actionType eq 'UPDATE_STATE'",
			expectedStatus: http.StatusOK,
			expectedCount:  1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := testutils.MakeHTTPRequest(t, sv, testutils.RequestOptions{
				Method:   http.MethodGet,
				Endpoint: tt.query,
				Tenant:   tenant,
				Headers: signedHeadersFromClientMapWorkflow(t, keyStorage, authClient.GetClientMap(
					testutils.WithOverriddenIdentifier(userID))),
			})

			assert.Equal(t, tt.expectedStatus, w.Code)

			if tt.expectedStatus == http.StatusOK {
				response := testutils.GetJSONBody[cmkapi.WorkflowList](t, w)

				assert.Len(t, response.Value, tt.expectedCount)
			}
		})
	}
}
