package operator_test

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/openkcm/common-sdk/pkg/commoncfg"
	"github.com/openkcm/common-sdk/pkg/commongrpc"
	"github.com/openkcm/orbital"
	"github.com/openkcm/orbital/client/amqp"
	"github.com/openkcm/orbital/respondertest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	authgrpc "github.com/openkcm/api-sdk/proto/kms/api/cmk/registry/auth/v1"
	mappingv1 "github.com/openkcm/api-sdk/proto/kms/api/cmk/registry/mapping/v1"
	tenantgrpc "github.com/openkcm/api-sdk/proto/kms/api/cmk/registry/tenant/v1"
	tenantconfiggrpc "github.com/openkcm/api-sdk/proto/kms/api/cmk/registry/tenant_config/v1"
	trustmappingv1 "github.com/openkcm/api-sdk/proto/kms/api/cmk/sessionmanager/trustmapping/v1"
	slogctx "github.com/veqryn/slog-context"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	stduuid "uuid"

	"github.com/openkcm/cmk/internal/auditor"
	authz_loader "github.com/openkcm/cmk/internal/authz/loader"
	authz_repo "github.com/openkcm/cmk/internal/authz/repo"
	"github.com/openkcm/cmk/internal/clients"
	"github.com/openkcm/cmk/internal/clients/registry/tenants"
	"github.com/openkcm/cmk/internal/config"
	"github.com/openkcm/cmk/internal/constants"
	"github.com/openkcm/cmk/internal/db"
	"github.com/openkcm/cmk/internal/manager"
	"github.com/openkcm/cmk/internal/model"
	"github.com/openkcm/cmk/internal/multitenancy"
	"github.com/openkcm/cmk/internal/operator"
	serviceapi "github.com/openkcm/cmk/internal/pluginregistry/service/api"
	"github.com/openkcm/cmk/internal/repo"
	"github.com/openkcm/cmk/internal/repo/sql"
	"github.com/openkcm/cmk/internal/testutils"
	mockClient "github.com/openkcm/cmk/internal/testutils/clients"
	"github.com/openkcm/cmk/internal/testutils/clients/registry"
	sessionmanager "github.com/openkcm/cmk/internal/testutils/clients/session-manager"
	integrationutils "github.com/openkcm/cmk/test/integration/integration_utils"
	tmdb "github.com/openkcm/cmk/utils/base62"
	cmkcontext "github.com/openkcm/cmk/utils/context"
)

const RegionUSWest1 = "us-west-1"

var ErrOnboardingFailed = errors.New("onboarding failed")

type MockTenantManager struct {
	mockOffboardTenant func(ctx context.Context) (manager.OffboardingResult, error)
	mockDeleteTenant   func(ctx context.Context) error
}

func (m *MockTenantManager) GetTenant(_ context.Context) (*model.Tenant, error) {
	return &model.Tenant{}, nil
}

func (m *MockTenantManager) ListTenantInfo(_ context.Context, _ *string, _ repo.Pagination) ([]*model.Tenant, int, error) {
	return nil, 0, nil
}

func (m *MockTenantManager) CreateTenant(_ context.Context, _ *model.Tenant) error {
	return nil
}

func (m *MockTenantManager) OffboardTenant(ctx context.Context) (manager.OffboardingResult, error) {
	return m.mockOffboardTenant(ctx)
}

func (m *MockTenantManager) DeleteTenant(ctx context.Context) error {
	return m.mockDeleteTenant(ctx)
}

func createContext(t *testing.T) context.Context {
	t.Helper()

	ctx := t.Context()
	ctx, _ = cmkcontext.InjectInternalUserData(ctx, constants.InternalTenantProvisioningRole)
	return ctx
}

func createManagers(
	t *testing.T,
	dbCon *multitenancy.DB,
	cfg *config.Config,
	svcRegistry serviceapi.Registry,
) (*manager.TenantManager, *manager.GroupManager, repo.Repo, *manager.TenantConfigManager) {
	t.Helper()

	r := sql.NewRepository(dbCon)

	ctx := createContext(t)

	authzRepoLoader := authz_loader.NewRepoAuthzLoader(ctx, r, cfg)
	assert.NotNil(t, authzRepoLoader.AuthzHandler)

	authzRepo := authz_repo.NewAuthzRepo(r, authzRepoLoader)

	cmkAuditor := auditor.New(ctx, cfg)

	f, err := clients.NewFactory(&config.Config{})
	assert.NoError(t, err)

	cm := manager.NewCertificateManager(ctx, authzRepo, svcRegistry, cfg)
	um := manager.NewUserManager(authzRepo, cmkAuditor)
	rlm := manager.NewResourceLabelManager(r)
	tagm := manager.NewTagManager(rlm)
	kcm := manager.NewKeyConfigManager(authzRepo, cm, um, tagm, cmkAuditor, nil, cfg, nil)

	sys := manager.NewSystemManager(
		ctx,
		authzRepo, nil,
		f,
		nil,
		svcRegistry,
		cfg,
		kcm,
		um,
		nil,
	)

	tcm := manager.NewTenantConfigManager(r, svcRegistry, nil, nil, nil, nil)

	km := manager.NewKeyManager(
		authzRepo,
		svcRegistry,
		tcm,
		kcm,
		um,
		cm,
		nil,
		cmkAuditor,
		nil,
		nil,
		nil,
		rlm,
	)

	migrator, err := db.NewMigrator(r, cfg)
	assert.NoError(t, err)

	return manager.NewTenantManager(authzRepo, sys, km, um, cmkAuditor, migrator),
		manager.NewGroupManager(authzRepo, svcRegistry, um),
		authzRepo,
		tcm
}

func createInvalidOperatorRequest(
	t *testing.T,
	taskType string,
	cfg *config.Config,
	unusedRegistryClient tenantgrpc.ServiceClient,
	unusedDB *multitenancy.DB,
	clientCon *commongrpc.DynamicClientConn,
	tenantManager manager.Tenant,
	groupManager *manager.GroupManager,
	authzRepo repo.Repo,
) (*sessionmanager.FakeSessionManagerClient, orbital.TaskRequest, *respondertest.Responder) {
	t.Helper()

	sessionManagerClient := sessionmanager.NewFakeSessionManagerClient()
	responder := respondertest.NewResponder()
	operatorTarget := orbital.TargetOperator{
		Client: responder,
	}
	clientFactory := mockClient.NewMockFactory(
		registry.NewMockService(nil, unusedRegistryClient, mappingv1.NewServiceClient(clientCon)),
		sessionmanager.NewMockService(sessionManagerClient),
	)

	op, err := operator.NewTenantOperator(unusedDB, cfg, operatorTarget, clientFactory, tenantManager, groupManager, nil, authzRepo)
	require.NoError(t, err)

	go func() {
		err = op.RunOperator(createContext(t))
		assert.NoError(t, err)
	}()

	invalidData := []byte("invalid-proto")
	taskReq := orbital.TaskRequest{
		TaskID:        stduuid.New(),
		Type:          taskType,
		Data:          invalidData,
		TaskCreatedAt: time.Now().UnixNano(),
	}

	return sessionManagerClient, taskReq, responder
}

func TestNewTenantOperator(t *testing.T) {
	amqpClient := &amqp.Client{}
	dbConn := &multitenancy.DB{}
	fts := tenants.NewFakeTenantService()

	cfg := &config.Config{
		Database: testutils.TestDB,
	}

	_, grpcClient := testutils.NewGRPCSuite(
		t,
		func(s *grpc.Server) {
			tenantgrpc.RegisterServiceServer(s, fts)
		},
	)

	operatorTarget := orbital.TargetOperator{
		Client: amqpClient,
	}

	clientFactory := mockClient.NewMockFactory(
		registry.NewMockService(nil, tenantgrpc.NewServiceClient(grpcClient), mappingv1.NewServiceClient(grpcClient)),
		sessionmanager.NewMockService(sessionmanager.NewFakeSessionManagerClient()),
	)

	svcRegistry := testutils.NewTestPlugins()

	tenantManager, groupManager, authzRepo, _ := createManagers(t, dbConn, cfg, svcRegistry)

	t.Run(
		"nil db", func(t *testing.T) {
			op, err := operator.NewTenantOperator(nil, cfg, operatorTarget, clientFactory, tenantManager, groupManager, nil, authzRepo)
			assert.Nil(t, op)
			assert.Error(t, err)
		},
	)

	t.Run(
		"nil amqp", func(t *testing.T) {
			target := orbital.TargetOperator{}
			op, err := operator.NewTenantOperator(dbConn, cfg, target, clientFactory, tenantManager, groupManager, nil, authzRepo)
			assert.Nil(t, op)
			assert.Error(t, err)
		},
	)

	t.Run(
		"nil factory client", func(t *testing.T) {
			op, err := operator.NewTenantOperator(dbConn, cfg, operatorTarget, nil, tenantManager, groupManager, nil, authzRepo)
			assert.Nil(t, op)
			assert.Error(t, err)
		},
	)

	t.Run(
		"valid operator", func(t *testing.T) {
			op, err := operator.NewTenantOperator(dbConn, cfg, operatorTarget, clientFactory, tenantManager, groupManager, nil, authzRepo)
			require.NoError(t, err)
			assert.NotNil(t, op)
		},
	)
}

func TestRunOperator(t *testing.T) {
	testConfig := newTestOperator(t)

	ctx, cancel := context.WithCancel(createContext(t))
	defer cancel()

	done := make(chan error, 1)

	go func(ctx context.Context) {
		done <- testConfig.TenantOperator.RunOperator(ctx)
	}(ctx)

	// Cancel the context to stop the operator
	cancel()

	// Wait for the operator to finish and check for errors
	select {
	case err := <-done:
		require.NoError(t, err) // The operator should return a nil error upon graceful shutdown.
	case <-time.After(5 * time.Second):
		assert.Fail(t, "RunOperator did not stop within the expected time after context cancellation")
	}
}

func TestRunOperatorMetricsError(t *testing.T) {
	testConfig := newTestOperator(t)
	provider := &testutils.FailingMeterProvider{
		Err: errors.New("metric collector failed"), //nolint:err113
	}
	originalProvider := otel.GetMeterProvider()
	t.Cleanup(func() { otel.SetMeterProvider(originalProvider) })
	otel.SetMeterProvider(provider)

	ctx, cancel := context.WithCancel(createContext(t))
	cancel()

	require.NoError(t, testConfig.TenantOperator.RunOperator(ctx))
	assert.True(t, provider.Called.Load(), "metric creation must fail during operator initialization")
}

func TestHandleCreateTenant(t *testing.T) {
	// Initialize TenantOperator
	ctx := createContext(t)
	testConfig := newTestOperator(t)

	validTenantID := uuid.NewString()
	tenantName := "ValidTenant"
	validData, err := createValidTenantData(validTenantID, RegionUSWest1, tenantName)
	require.NoError(t, err)

	tests := []struct {
		name       string
		data       []byte
		wantDone   bool
		wantResult string
		wantState  string
		wantErr    bool
		setup      func()
		checkDB    bool
		region     string
	}{
		{
			name:       "valid tenant creation - first probe",
			data:       validData,
			wantResult: "PROCESSING",
			wantState:  operator.WorkingStateTenantCreating,
			wantErr:    false,
			setup:      func() {},
			checkDB:    false,
			region:     RegionUSWest1,
		},
		{
			name:       "valid tenant creation - second probe (idempotent)",
			data:       validData,
			wantResult: "DONE",
			wantState:  operator.WorkingStateTenantCreatedSuccessfully,
			wantErr:    false,
			setup: func() {
				// Create tenant first to simulate second probe
				req := buildRequest(stduuid.New(), tenantgrpc.ACTION_ACTION_PROVISION_TENANT.String(), validData)
				resp := orbital.ExecuteHandler(ctx, testConfig.TenantOperator.HandleCreateTenant, req)
				assert.Empty(t, resp.ErrorMessage, "Expected no error on first tenant creation")
			},
			checkDB: true,
			region:  RegionUSWest1,
		},
		{
			name:       "sending groups to registry fails",
			data:       validData,
			wantResult: "PROCESSING",
			wantState:  operator.WorkingStateSendingGroupsFailed,
			wantErr:    false,
			setup: func() {
				// First create the tenant schema and groups
				req := buildRequest(stduuid.New(), tenantgrpc.ACTION_ACTION_PROVISION_TENANT.String(), validData)
				resp := orbital.ExecuteHandler(ctx, testConfig.TenantOperator.HandleCreateTenant, req)
				assert.Empty(t, resp.ErrorMessage, "Expected no error on tenant creation")

				// Configure the fake service to fail on the second call
				testConfig.FakeTenantService.SetTenantUserGroupsError = operator.ErrSendingGroupsFailed
			},
			checkDB: true,
			region:  RegionUSWest1,
		},
		{
			name:       "invalid proto data",
			data:       []byte("invalid-proto"),
			wantResult: "FAILED",
			wantState:  operator.WorkingStateUnmarshallingFailed,
			wantErr:    true,
			setup:      func() {},
			checkDB:    false,
		},
		{
			name: "invalid tenant ID fails group creation terminally",
			data: func() []byte {
				// Tenant IDs containing characters invalid for downstream IAM use
				// (e.g. @, #, $) pass schema creation but fail group IAMIdentifier
				// validation. This must terminate rather than reconcile forever.
				d, mErr := createValidTenantData("qa-awsstagingeu-a78ecd6f35-@#$", RegionUSWest1, tenantName)
				require.NoError(t, mErr)
				return d
			}(),
			wantResult: "FAILED",
			wantState:  operator.WorkingStateGroupsCreationFailed,
			wantErr:    true,
			setup:      func() {},
			checkDB:    false,
			region:     RegionUSWest1,
		},
	}

	for _, tt := range tests {
		t.Run(
			tt.name, func(t *testing.T) {
				tt.setup()

				req := buildRequest(stduuid.New(), tenantgrpc.ACTION_ACTION_PROVISION_TENANT.String(), tt.data)
				resp := orbital.ExecuteHandler(ctx, testConfig.TenantOperator.HandleCreateTenant, req)

				if tt.wantErr {
					assert.NotEmpty(t, resp.ErrorMessage, "Expected an error message for invalid input")
				} else {
					assert.Empty(t, resp.ErrorMessage, "Expected no error message for valid input")
				}

				assert.Equal(t, tt.wantResult, resp.Status, "Unexpected task status")

				if tt.wantState != "" {
					assert.Contains(t, string(resp.WorkingState), tt.wantState,
						"Unexpected working state")
				}

				if tt.checkDB {
					schemaName, _ := tmdb.EncodeSchemaNameBase62(validTenantID)
					integrationutils.TenantExists(t, testConfig.DB, schemaName, model.Group{}.TableName())

					ctx := cmkcontext.CreateTenantContext(ctx, schemaName)
					tenant := &model.Tenant{ID: validTenantID}
					r := sql.NewRepository(testConfig.DB)
					_, err := r.First(ctx, tenant, *repo.NewQuery())
					assert.NoError(t, err)
					assert.Equal(t, tenantName, tenant.Name)
				}
			},
		)
	}
}

func TestSetErrorState(t *testing.T) {
	ctx := createContext(t)

	// A recoverable error (does not wrap model.ErrValidation) must keep reconciling,
	// while an irrecoverable validation error must transition to a terminal failure.
	recoverableErr := assert.AnError
	irrecoverableErr := model.ErrInvalidIAMIdentifier

	tests := []struct {
		name           string
		err            error
		wantStatus     string
		wantReconcile  uint64
		wantErrMessage bool
	}{
		{
			name:           "recoverable error continues reconciling",
			err:            recoverableErr,
			wantStatus:     string(orbital.TaskStatusProcessing),
			wantReconcile:  15,
			wantErrMessage: false,
		},
		{
			name:           "irrecoverable validation error fails terminally",
			err:            irrecoverableErr,
			wantStatus:     string(orbital.TaskStatusFailed),
			wantReconcile:  0,
			wantErrMessage: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := func(ctx context.Context, _ orbital.HandlerRequest, resp *orbital.HandlerResponse) {
				operator.SetErrorState(ctx, resp, tt.err, "some working state")
			}

			resp := orbital.ExecuteHandler(ctx, handler, orbital.TaskRequest{TaskID: stduuid.New()})

			assert.Equal(t, tt.wantStatus, resp.Status, "Unexpected task status")
			assert.Equal(t, tt.wantReconcile, resp.ReconcileAfterSec, "Unexpected reconcile interval")

			if tt.wantErrMessage {
				assert.Contains(t, resp.ErrorMessage, tt.err.Error(),
					"Terminal failure must surface the error message")
			} else {
				assert.Empty(t, resp.ErrorMessage,
					"Recoverable error must not set a terminal error message")
			}
		})
	}
}

func TestHandleCreateTenantConcurrent(t *testing.T) {
	ctx := createContext(t)
	handler := slogctx.NewHandler(
		slog.NewTextHandler(
			os.Stdout, &slog.HandlerOptions{
				AddSource: false,
			},
		), nil,
	)

	logger := slog.New(handler)
	slog.SetDefault(logger)

	// Initialize TenantOperator
	testConfig := newTestOperator(t)

	validTenantID := uuid.NewString()
	validData, err := createValidTenantData(validTenantID, "", "")
	require.NoError(t, err)

	taskID := stduuid.New()

	var (
		wg          sync.WaitGroup
		numRoutines = 4
	)

	errs := make(chan error, numRoutines)
	resps := make(chan orbital.TaskResponse, numRoutines)

	for i := range numRoutines {
		wg.Add(1)

		go func(i int) {
			defer wg.Done()

			rCtx := slogctx.Prepend(ctx, "Routine:", i)
			req := buildRequest(taskID, tenantgrpc.ACTION_ACTION_PROVISION_TENANT.String(), validData)

			resp := orbital.ExecuteHandler(rCtx, testConfig.TenantOperator.HandleCreateTenant, req)
			if resp.ErrorMessage != "" {
				errs <- ErrOnboardingFailed
			} else {
				errs <- nil
			}

			resps <- resp
		}(i)
	}

	wg.Wait()
	close(errs)

	var errorCount int

	for err = range errs {
		if err != nil {
			t.Logf("error: %v", err)

			errorCount++
		}
	}

	assert.Equal(
		t, 0, errorCount, "Expected no errors. UniqueConstraint should be handled"+
			" in the CreateTenantSchema function",
	)

	integrationutils.GroupsExists(ctx, t, validTenantID, testConfig.DB)
}

func TestHandleApplyAuth_InvalidData(t *testing.T) {
	taskType := authgrpc.AuthAction_AUTH_ACTION_APPLY_AUTH.String()

	tests := []struct {
		name   string
		data   []byte
		expErr error
	}{
		{
			name:   "invalid proto data",
			data:   []byte("invalid-proto"),
			expErr: operator.ErrInvalidData,
		},
		{
			name: "missing tenant ID",
			data: func() []byte {
				data, err := proto.Marshal(&authgrpc.Auth{})
				assert.NoError(t, err)

				return data
			}(),
			expErr: operator.ErrInvalidTenantID,
		},
		{
			name: "invalid auth properties",
			data: func() []byte {
				data, err := proto.Marshal(
					&authgrpc.Auth{
						TenantId: uuid.NewString(),
					},
				)
				assert.NoError(t, err)

				return data
			}(),
			expErr: operator.ErrInvalidAuthProps,
		},
	}

	for _, tt := range tests {
		t.Run(
			tt.name, func(t *testing.T) {
				unusedDB := &multitenancy.DB{}
				_, clientCon := testutils.NewGRPCSuite(t)
				unusedRegistryClient := tenantgrpc.NewServiceClient(clientCon)
				unusedSMClient := sessionmanager.NewFakeSessionManagerClient()

				clientFactory := mockClient.NewMockFactory(
					registry.NewMockService(nil, unusedRegistryClient, mappingv1.NewServiceClient(clientCon)),
					sessionmanager.NewMockService(unusedSMClient),
				)

				responder := respondertest.NewResponder()
				target := orbital.TargetOperator{
					Client: responder,
				}
				cfg := &config.Config{}
				op, err := operator.NewTenantOperator(unusedDB, cfg, target, clientFactory, nil, nil, nil, nil)
				require.NoError(t, err)

				go func() {
					err = op.RunOperator(createContext(t))
					assert.NoError(t, err)
				}()

				taskReq := orbital.TaskRequest{
					TaskID: stduuid.New(),
					Type:   taskType,
					Data:   tt.data,
				}

				responder.NewRequest(taskReq)
				taskResp := responder.NewResponse()

				assert.Equal(t, taskReq.TaskID, taskResp.TaskID)
				assert.Equal(t, string(orbital.TaskStatusFailed), taskResp.Status)
				assert.Contains(t, taskResp.ErrorMessage, tt.expErr.Error())
			},
		)
	}
}

func TestHandleApplyAuth_IssuerUpdate(t *testing.T) {
	taskType := authgrpc.AuthAction_AUTH_ACTION_APPLY_AUTH.String()

	db, _, dbCfg := testutils.NewTestDB(t, testutils.TestDBConfig{})
	cfg := &config.Config{Database: dbCfg}

	t.Run(
		"should return failed task and not update issuer if tenant is not found", func(t *testing.T) {
			_, clientCon := testutils.NewGRPCSuite(t)
			unusedRegistryClient := tenantgrpc.NewServiceClient(clientCon)
			unusedSMClient := sessionmanager.NewFakeSessionManagerClient()
			responder := respondertest.NewResponder()
			operatorTarget := orbital.TargetOperator{
				Client: responder,
			}

			clientFactory := mockClient.NewMockFactory(
				registry.NewMockService(nil, unusedRegistryClient, mappingv1.NewServiceClient(clientCon)),
				sessionmanager.NewMockService(unusedSMClient),
			)

			op, err := operator.NewTenantOperator(db, cfg, operatorTarget, clientFactory, nil, nil, nil, sql.NewRepository(db))
			require.NoError(t, err)

			go func() {
				err = op.RunOperator(createContext(t))
				assert.NoError(t, err)
			}()

			auth := authgrpc.Auth{
				TenantId: uuid.NewString(),
				Properties: map[string]string{
					"issuer": "http://issuer-url",
				},
			}
			data, err := proto.Marshal(&auth)
			assert.NoError(t, err)

			taskReq := orbital.TaskRequest{
				TaskID: stduuid.New(),
				Type:   taskType,
				Data:   data,
			}

			responder.NewRequest(taskReq)
			taskResp := responder.NewResponse()

			assert.Equal(t, taskReq.TaskID, taskResp.TaskID)
			assert.Equal(t, string(orbital.TaskStatusFailed), taskResp.Status)
			assert.Contains(t, taskResp.ErrorMessage, operator.ErrFailedApplyOIDC.Error())
		},
	)
}

func TestHandleApplyAuth_SessionManagerResponse(t *testing.T) {
	taskType := authgrpc.AuthAction_AUTH_ACTION_APPLY_AUTH.String()

	tests := []struct {
		name               string
		expTaskResponse    orbital.TaskResponse
		sessionManagerResp *trustmappingv1.ApplyTrustMappingResponse
		sessionManagerErr  error
	}{
		{
			name: "should return task in progress when session manager returns error",
			expTaskResponse: orbital.TaskResponse{
				Status:            string(orbital.TaskStatusProcessing),
				ReconcileAfterSec: 15,
			},
			sessionManagerErr: assert.AnError,
		},
		{
			name: "should return failed task when session manager returns unsuccessful response",
			expTaskResponse: orbital.TaskResponse{
				Status:       string(orbital.TaskStatusFailed),
				ErrorMessage: operator.ErrFailedApplyOIDC.Error(),
			},
			sessionManagerResp: trustmappingv1.ApplyTrustMappingResponse_builder{
				Success: false,
			}.Build(),
		},
		{
			name: "should return done task and update issuer when session manager applies successfully",
			expTaskResponse: orbital.TaskResponse{
				Status: string(orbital.TaskStatusDone),
			},
			sessionManagerResp: trustmappingv1.ApplyTrustMappingResponse_builder{
				Success: true,
			}.Build(),
		},
	}

	db, tenants, dbCfg := testutils.NewTestDB(
		t,
		testutils.TestDBConfig{},
		testutils.WithGenerateTenants(len(tests)),
	)
	assert.Len(t, tenants, len(tests))

	cfg := &config.Config{Database: dbCfg}
	r := sql.NewRepository(db)

	for i, tt := range tests {
		t.Run(
			tt.name, func(t *testing.T) {
				_, clientCon := testutils.NewGRPCSuite(t)
				unusedRegistryClient := tenantgrpc.NewServiceClient(clientCon)
				sessionManagerClient := sessionmanager.NewFakeSessionManagerClient()
				responder := respondertest.NewResponder()
				operatorTarget := orbital.TargetOperator{
					Client: responder,
				}

				clientFactory := mockClient.NewMockFactory(
					registry.NewMockService(nil, unusedRegistryClient, mappingv1.NewServiceClient(clientCon)),
					sessionmanager.NewMockService(sessionManagerClient),
				)
				op, err := operator.NewTenantOperator(db, cfg, operatorTarget, clientFactory, nil, nil, nil, r)
				require.NoError(t, err)

				go func() {
					err = op.RunOperator(createContext(t))
					assert.NoError(t, err)
				}()

				issuerURL := "http://issuer-url"
				jwksURI := "http://jwks-uri"
				audiences := "audience1"
				clientID := "clientID1"
				auth := authgrpc.Auth{
					TenantId: tenants[i],
					Properties: map[string]string{
						"issuer":    issuerURL,
						"jwks_uri":  jwksURI,
						"audiences": audiences,
						"client_id": clientID,
					},
				}
				data, err := proto.Marshal(&auth)
				assert.NoError(t, err)

				taskReq := orbital.TaskRequest{
					TaskID: stduuid.New(),
					Type:   taskType,
					Data:   data,
				}

				noOfCalls := 0
				sessionManagerClient.MockApplyTrustMapping = func(
					_ context.Context,
					req *trustmappingv1.ApplyTrustMappingRequest,
				) (*trustmappingv1.ApplyTrustMappingResponse, error) {
					assert.Equal(t, auth.GetTenantId(), req.GetTenantId())
					assert.Equal(t, issuerURL, req.GetOidc().GetIssuer())
					assert.Equal(t, jwksURI, req.GetOidc().GetJwksUri())
					assert.Equal(t, []string{audiences}, req.GetOidc().GetAudiences())
					assert.Equal(t, clientID, req.GetOidc().GetClientId())

					noOfCalls++

					return tt.sessionManagerResp, tt.sessionManagerErr
				}

				responder.NewRequest(taskReq)
				taskResp := responder.NewResponse()

				assert.Equal(t, 1, noOfCalls)
				assert.Equal(t, taskReq.TaskID, taskResp.TaskID)
				assert.Equal(t, tt.expTaskResponse.Status, taskResp.Status)
				assert.Equal(t, tt.expTaskResponse.ReconcileAfterSec, taskResp.ReconcileAfterSec)
				assert.Contains(t, taskResp.ErrorMessage, tt.expTaskResponse.ErrorMessage)

				tenant := &model.Tenant{
					ID: auth.GetTenantId(),
				}
				success, err := r.First(createContext(t), tenant, *repo.NewQuery())
				assert.NoError(t, err)
				assert.True(t, success)

				if tt.sessionManagerResp != nil && tt.sessionManagerResp.GetSuccess() {
					assert.Equal(t, issuerURL, tenant.IssuerURL)
					return
				}

				assert.Empty(t, tenant.IssuerURL)
			},
		)
	}
}

func TestHandleRemoveAuth_InvalidData(t *testing.T) {
	taskType := authgrpc.AuthAction_AUTH_ACTION_REMOVE_AUTH.String()

	tests := []struct {
		name   string
		data   []byte
		expErr error
	}{
		{
			name:   "invalid proto data",
			data:   []byte("invalid-proto"),
			expErr: operator.ErrInvalidData,
		},
		{
			name: "missing tenant ID",
			data: func() []byte {
				data, err := proto.Marshal(&authgrpc.Auth{})
				assert.NoError(t, err)

				return data
			}(),
			expErr: operator.ErrInvalidTenantID,
		},
	}

	for _, tt := range tests {
		t.Run(
			tt.name, func(t *testing.T) {
				unusedDB := &multitenancy.DB{}
				_, clientCon := testutils.NewGRPCSuite(t)
				unusedRegistryClient := tenantgrpc.NewServiceClient(clientCon)
				unusedSMClient := sessionmanager.NewFakeSessionManagerClient()

				clientFactory := mockClient.NewMockFactory(
					registry.NewMockService(nil, unusedRegistryClient, mappingv1.NewServiceClient(clientCon)),
					sessionmanager.NewMockService(unusedSMClient),
				)

				responder := respondertest.NewResponder()
				target := orbital.TargetOperator{
					Client: responder,
				}
				cfg := &config.Config{}
				op, err := operator.NewTenantOperator(unusedDB, cfg, target, clientFactory, nil, nil, nil, nil)
				require.NoError(t, err)

				go func() {
					err = op.RunOperator(createContext(t))
					assert.NoError(t, err)
				}()

				taskReq := orbital.TaskRequest{
					TaskID: stduuid.New(),
					Type:   taskType,
					Data:   tt.data,
				}

				responder.NewRequest(taskReq)
				taskResp := responder.NewResponse()

				assert.Equal(t, taskReq.TaskID, taskResp.TaskID)
				assert.Equal(t, string(orbital.TaskStatusFailed), taskResp.Status)
				assert.Contains(t, taskResp.ErrorMessage, tt.expErr.Error())
			},
		)
	}
}

func TestHandleRemoveAuth_SessionManagerResponse(t *testing.T) {
	taskType := authgrpc.AuthAction_AUTH_ACTION_REMOVE_AUTH.String()

	tests := []struct {
		name               string
		expTaskResponse    orbital.TaskResponse
		sessionManagerResp *trustmappingv1.RemoveTrustMappingResponse
		sessionManagerErr  error
	}{
		{
			name: "should return task in progress when session manager returns error",
			expTaskResponse: orbital.TaskResponse{
				Status:            string(orbital.TaskStatusProcessing),
				ReconcileAfterSec: 15,
			},
			sessionManagerResp: trustmappingv1.RemoveTrustMappingResponse_builder{
				Success: true,
			}.Build(),
			sessionManagerErr: assert.AnError,
		},
		{
			name: "should return failed task when session manager returns unsuccessful response",
			expTaskResponse: orbital.TaskResponse{
				Status:       string(orbital.TaskStatusFailed),
				ErrorMessage: operator.ErrFailedResponse.Error(),
			},
			sessionManagerResp: trustmappingv1.RemoveTrustMappingResponse_builder{
				Success: false,
			}.Build(),
		},
		{
			// codes.Internal fails terminally (not retried) by design.
			name: "should return failed task when session manager returns an internal error",
			expTaskResponse: orbital.TaskResponse{
				Status:       string(orbital.TaskStatusFailed),
				ErrorMessage: operator.ErrFailedResponse.Error(),
			},
			sessionManagerErr: status.Error(codes.Internal, "internal error"),
		},
		{
			name: "should return done task when session manager removes successfully",
			expTaskResponse: orbital.TaskResponse{
				Status: string(orbital.TaskStatusDone),
			},
			sessionManagerResp: trustmappingv1.RemoveTrustMappingResponse_builder{
				Success: true,
			}.Build(),
		},
	}

	// handleRemoveTenantAuth performs no DB interaction, only a session manager call.
	unusedDB := &multitenancy.DB{}
	cfg := &config.Config{}

	for _, tt := range tests {
		t.Run(
			tt.name, func(t *testing.T) {
				_, clientCon := testutils.NewGRPCSuite(t)
				unusedRegistryClient := tenantgrpc.NewServiceClient(clientCon)
				sessionManagerClient := sessionmanager.NewFakeSessionManagerClient()
				responder := respondertest.NewResponder()
				operatorTarget := orbital.TargetOperator{
					Client: responder,
				}

				clientFactory := mockClient.NewMockFactory(
					registry.NewMockService(nil, unusedRegistryClient, mappingv1.NewServiceClient(clientCon)),
					sessionmanager.NewMockService(sessionManagerClient),
				)
				op, err := operator.NewTenantOperator(unusedDB, cfg, operatorTarget, clientFactory, nil, nil, nil, nil)
				require.NoError(t, err)

				go func() {
					err = op.RunOperator(createContext(t))
					assert.NoError(t, err)
				}()

				auth := authgrpc.Auth{
					TenantId: uuid.NewString(),
				}
				data, err := proto.Marshal(&auth)
				assert.NoError(t, err)

				taskReq := orbital.TaskRequest{
					TaskID: stduuid.New(),
					Type:   taskType,
					Data:   data,
				}

				noOfCalls := 0
				sessionManagerClient.MockRemoveTrustMapping = func(
					_ context.Context,
					req *trustmappingv1.RemoveTrustMappingRequest,
				) (*trustmappingv1.RemoveTrustMappingResponse, error) {
					assert.Equal(t, auth.GetTenantId(), req.GetTenantId())

					noOfCalls++

					return tt.sessionManagerResp, tt.sessionManagerErr
				}

				responder.NewRequest(taskReq)
				taskResp := responder.NewResponse()

				assert.Equal(t, 1, noOfCalls)
				assert.Equal(t, taskReq.TaskID, taskResp.TaskID)
				assert.Equal(t, tt.expTaskResponse.Status, taskResp.Status)
				assert.Equal(t, tt.expTaskResponse.ReconcileAfterSec, taskResp.ReconcileAfterSec)
				assert.Contains(t, taskResp.ErrorMessage, tt.expTaskResponse.ErrorMessage)
			},
		)
	}
}

func TestHandleBlockTenant(t *testing.T) {
	unusedDB := &multitenancy.DB{}
	_, clientCon := testutils.NewGRPCSuite(t)
	unusedRegistryClient := tenantgrpc.NewServiceClient(clientCon)

	taskType := tenantgrpc.ACTION_ACTION_BLOCK_TENANT.String()

	cfg := &config.Config{
		Database: testutils.TestDB,
	}

	svcRegistry := testutils.NewTestPlugins()

	tenantManager, groupManager, authzRepo, _ := createManagers(t, unusedDB, cfg, svcRegistry)

	t.Run("should return failed task when tenant data is invalid", func(t *testing.T) {
		sessionManagerClient, taskReq, responder := createInvalidOperatorRequest(
			t, taskType, cfg, unusedRegistryClient, unusedDB, clientCon, tenantManager, groupManager, authzRepo)
		noOfCalls := 0
		sessionManagerClient.MockBlockTrustMapping = func(
			_ context.Context,
			_ *trustmappingv1.BlockTrustMappingRequest,
		) (*trustmappingv1.BlockTrustMappingResponse, error) {
			noOfCalls++
			return trustmappingv1.BlockTrustMappingResponse_builder{}.Build(), nil
		}

		responder.NewRequest(taskReq)
		taskResp := responder.NewResponse()

		assert.Equal(t, 0, noOfCalls)
		assert.Equal(t, taskReq.TaskID, taskResp.TaskID)
		assert.Equal(t, string(orbital.TaskStatusFailed), taskResp.Status)
		assert.Contains(t, taskResp.ErrorMessage, operator.ErrInvalidData.Error())
	})

	tests := []struct {
		name               string
		sessionManagerResp *trustmappingv1.BlockTrustMappingResponse
		sessionManagerErr  error
		expTaskResponse    orbital.TaskResponse
	}{
		{
			name:              "should return task in progress when session manager returns error",
			sessionManagerErr: assert.AnError,
			expTaskResponse: orbital.TaskResponse{
				Status:            string(orbital.TaskStatusProcessing),
				ReconcileAfterSec: 15,
			},
		},
		{
			name: "should return failed task when session manager returns unsuccessful response",
			sessionManagerResp: trustmappingv1.BlockTrustMappingResponse_builder{
				Success: false,
			}.Build(),
			expTaskResponse: orbital.TaskResponse{
				Status:       string(orbital.TaskStatusFailed),
				ErrorMessage: operator.ErrFailedResponse.Error(),
			},
		},
		{
			name: "should return done task when session manager blocks successfully",
			sessionManagerResp: trustmappingv1.BlockTrustMappingResponse_builder{
				Success: true,
			}.Build(),
			expTaskResponse: orbital.TaskResponse{
				Status: string(orbital.TaskStatusDone),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sessionManagerClient := sessionmanager.NewFakeSessionManagerClient()
			responder := respondertest.NewResponder()
			target := orbital.TargetOperator{
				Client: responder,
			}
			clientFactory := mockClient.NewMockFactory(
				registry.NewMockService(nil, unusedRegistryClient, mappingv1.NewServiceClient(clientCon)),
				sessionmanager.NewMockService(sessionManagerClient),
			)

			op, err := operator.NewTenantOperator(unusedDB, cfg, target, clientFactory, tenantManager, groupManager, nil, authzRepo)
			require.NoError(t, err)

			go func() {
				err = op.RunOperator(createContext(t))
				assert.NoError(t, err)
			}()

			tenant := tenantgrpc.Tenant{
				Id: uuid.NewString(),
			}
			data, err := proto.Marshal(&tenant)
			assert.NoError(t, err)

			taskReq := orbital.TaskRequest{
				TaskID: stduuid.New(),
				Type:   taskType,
				Data:   data,
			}

			noOfCalls := 0
			sessionManagerClient.MockBlockTrustMapping = func(
				_ context.Context,
				req *trustmappingv1.BlockTrustMappingRequest,
			) (*trustmappingv1.BlockTrustMappingResponse, error) {
				assert.Equal(t, tenant.GetId(), req.GetTenantId())

				noOfCalls++

				return tt.sessionManagerResp, tt.sessionManagerErr
			}

			responder.NewRequest(taskReq)
			taskResp := responder.NewResponse()

			assert.Equal(t, 1, noOfCalls)
			assert.Equal(t, taskReq.TaskID, taskResp.TaskID)
			assert.Equal(t, tt.expTaskResponse.Status, taskResp.Status)
			assert.Equal(t, tt.expTaskResponse.ReconcileAfterSec, taskResp.ReconcileAfterSec)
			assert.Contains(t, taskResp.ErrorMessage, tt.expTaskResponse.ErrorMessage)
		})
	}
}

type fakeTenantConfigClient struct {
	resp *tenantconfiggrpc.GetTenantConfigResponse
	err  error
}

func (f *fakeTenantConfigClient) GetTenantConfig(
	_ context.Context,
	_ *tenantconfiggrpc.GetTenantConfigRequest,
	_ ...grpc.CallOption,
) (*tenantconfiggrpc.GetTenantConfigResponse, error) {
	return f.resp, f.err
}

func (f *fakeTenantConfigClient) UpdateTenantConfig(
	_ context.Context,
	_ *tenantconfiggrpc.UpdateTenantConfigRequest,
	_ ...grpc.CallOption,
) (*tenantconfiggrpc.UpdateTenantConfigResponse, error) {
	return tenantconfiggrpc.UpdateTenantConfigResponse_builder{}.Build(), nil
}

type fakeLimitWriter struct {
	got    model.TenantLimits
	called bool
	err    error
}

func (f *fakeLimitWriter) SetTenantConfig(_ context.Context, _ model.TenantConfiguration) error {
	return f.err
}

func (f *fakeLimitWriter) SetTenantLimits(_ context.Context, o *model.TenantLimits) (*model.TenantLimits, error) {
	f.called = true
	f.got = *o
	return o, f.err
}

func TestHandleUpdateTenantConfig(t *testing.T) {
	unusedDB := &multitenancy.DB{}
	_, clientCon := testutils.NewGRPCSuite(t)
	unusedRegistryClient := tenantgrpc.NewServiceClient(clientCon)

	taskType := tenantconfiggrpc.TenantConfigAction_TENANT_CONFIG_ACTION_UPDATE.String()

	cfg := &config.Config{Database: testutils.TestDB}

	validData, err := proto.Marshal(&tenantgrpc.Tenant{Id: uuid.NewString()})
	require.NoError(t, err)

	emptyIDData, err := proto.Marshal(&tenantgrpc.Tenant{Id: ""})
	require.NoError(t, err)

	configResp := tenantconfiggrpc.GetTenantConfigResponse_builder{
		Values: tenantconfiggrpc.TenantConfigurationValues_builder{
			SystemLimit:    proto.Int32(5),
			KeyLimit:       proto.Int32(10),
			KeyConfigLimit: proto.Int32(3),
		}.Build(),
	}.Build()

	tests := []struct {
		name        string
		data        []byte
		configResp  *tenantconfiggrpc.GetTenantConfigResponse
		configErr   error
		writerErr   error
		wantStatus  string
		wantState   string
		wantWritten bool
		want        model.TenantLimits
	}{
		{
			name:       "invalid task data fails the task",
			data:       []byte("not a proto"),
			wantStatus: string(orbital.TaskStatusFailed),
			wantState:  operator.WorkingStateInvalidTaskData,
		},
		{
			name:       "registry fetch error reconciles without writing",
			data:       validData,
			configErr:  assert.AnError,
			wantStatus: string(orbital.TaskStatusProcessing),
			wantState:  operator.WorkingStateTenantConfigFetchFailed,
		},
		{
			name:       "empty tenant id fails the task without a fetch",
			data:       emptyIDData,
			wantStatus: string(orbital.TaskStatusFailed),
			wantState:  operator.WorkingStateInvalidTaskData,
		},
		{
			name:       "response without values reconciles without writing",
			data:       validData,
			configResp: tenantconfiggrpc.GetTenantConfigResponse_builder{}.Build(),
			wantStatus: string(orbital.TaskStatusProcessing),
			wantState:  operator.WorkingStateTenantConfigFetchFailed,
		},
		{
			name:        "pulled limits are persisted and the task completes",
			data:        validData,
			configResp:  configResp,
			wantStatus:  string(orbital.TaskStatusDone),
			wantWritten: true,
			want:        model.TenantLimits{Systems: new(5), Keys: new(10), KeyConfigs: new(3)},
		},
		{
			name: "absent fields are cleared, present field persisted",
			data: validData,
			configResp: tenantconfiggrpc.GetTenantConfigResponse_builder{
				Values: tenantconfiggrpc.TenantConfigurationValues_builder{
					KeyLimit: proto.Int32(10),
				}.Build(),
			}.Build(),
			wantStatus:  string(orbital.TaskStatusDone),
			wantWritten: true,
			want:        model.TenantLimits{Systems: nil, Keys: new(10), KeyConfigs: nil},
		},
		{
			name:        "write error reconciles",
			data:        validData,
			configResp:  configResp,
			writerErr:   assert.AnError,
			wantStatus:  string(orbital.TaskStatusProcessing),
			wantState:   operator.WorkingStateTenantConfigWriteFailed,
			wantWritten: true,
			want:        model.TenantLimits{Systems: new(5), Keys: new(10), KeyConfigs: new(3)},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			responder := respondertest.NewResponder()
			registryService := &registry.MockServiceStruct{
				TenantClient:       unusedRegistryClient,
				MappingClient:      mappingv1.NewServiceClient(clientCon),
				TenantConfigClient: &fakeTenantConfigClient{resp: tt.configResp, err: tt.configErr},
			}
			clientFactory := mockClient.NewMockFactory(
				registryService,
				sessionmanager.NewMockService(sessionmanager.NewFakeSessionManagerClient()),
			)
			writer := &fakeLimitWriter{err: tt.writerErr}

			op, err := operator.NewTenantOperator(
				unusedDB, cfg, orbital.TargetOperator{Client: responder}, clientFactory,
				&MockTenantManager{}, nil, writer, nil,
			)
			require.NoError(t, err)

			go func() {
				assert.NoError(t, op.RunOperator(createContext(t)))
			}()

			taskReq := orbital.TaskRequest{TaskID: stduuid.New(), Type: taskType, Data: tt.data}
			responder.NewRequest(taskReq)
			taskResp := responder.NewResponse()

			assert.Equal(t, taskReq.TaskID, taskResp.TaskID)
			assert.Equal(t, tt.wantStatus, taskResp.Status)
			if tt.wantState != "" {
				assert.Contains(t, string(taskResp.WorkingState), tt.wantState)
			}
			assert.Equal(t, tt.wantWritten, writer.called)
			if tt.wantWritten {
				assert.Equal(t, tt.want, writer.got)
			}
		})
	}
}

func TestHandleUnblockTenant(t *testing.T) {
	unusedDB := &multitenancy.DB{}
	_, clientCon := testutils.NewGRPCSuite(t)
	unusedRegistryClient := tenantgrpc.NewServiceClient(clientCon)

	taskType := tenantgrpc.ACTION_ACTION_UNBLOCK_TENANT.String()

	cfg := &config.Config{
		Database: testutils.TestDB,
	}

	svcRegistry := testutils.NewTestPlugins()

	tenantManager, groupManager, authzRepo, _ := createManagers(t, unusedDB, cfg, svcRegistry)

	t.Run("should return failed task when tenant data is invalid", func(t *testing.T) {
		sessionManagerClient, taskReq, responder := createInvalidOperatorRequest(
			t, taskType, cfg, unusedRegistryClient, unusedDB, clientCon, tenantManager, groupManager, authzRepo)
		noOfCalls := 0
		sessionManagerClient.MockUnblockTrustMapping = func(
			_ context.Context,
			_ *trustmappingv1.UnblockTrustMappingRequest,
		) (*trustmappingv1.UnblockTrustMappingResponse, error) {
			noOfCalls++
			return trustmappingv1.UnblockTrustMappingResponse_builder{}.Build(), nil
		}

		responder.NewRequest(taskReq)
		taskResp := responder.NewResponse()

		assert.Equal(t, 0, noOfCalls)
		assert.Equal(t, taskReq.TaskID, taskResp.TaskID)
		assert.Equal(t, string(orbital.TaskStatusFailed), taskResp.Status)
		assert.Contains(t, taskResp.ErrorMessage, operator.ErrInvalidData.Error())
	})

	tests := []struct {
		name               string
		sessionManagerResp *trustmappingv1.UnblockTrustMappingResponse
		sessionManagerErr  error
		expTaskResponse    orbital.TaskResponse
	}{
		{
			name:              "should return task in progress when session manager returns error",
			sessionManagerErr: assert.AnError,
			expTaskResponse: orbital.TaskResponse{
				Status:            string(orbital.TaskStatusProcessing),
				ReconcileAfterSec: 15,
			},
		},
		{
			name: "should return failed task when session manager returns unsuccessful response",
			sessionManagerResp: trustmappingv1.UnblockTrustMappingResponse_builder{
				Success: false,
			}.Build(),
			expTaskResponse: orbital.TaskResponse{
				Status:       string(orbital.TaskStatusFailed),
				ErrorMessage: operator.ErrFailedResponse.Error(),
			},
		},
		{
			name: "should return done task when session manager unblocks successfully",
			sessionManagerResp: trustmappingv1.UnblockTrustMappingResponse_builder{
				Success: true,
			}.Build(),
			expTaskResponse: orbital.TaskResponse{
				Status: string(orbital.TaskStatusDone),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sessionManagerClient := sessionmanager.NewFakeSessionManagerClient()
			responder := respondertest.NewResponder()
			target := orbital.TargetOperator{
				Client: responder,
			}
			clientFactory := mockClient.NewMockFactory(
				registry.NewMockService(nil, unusedRegistryClient, mappingv1.NewServiceClient(clientCon)),
				sessionmanager.NewMockService(sessionManagerClient),
			)

			op, err := operator.NewTenantOperator(unusedDB, cfg, target, clientFactory, tenantManager, groupManager, nil, authzRepo)
			require.NoError(t, err)

			go func() {
				err = op.RunOperator(createContext(t))
				assert.NoError(t, err)
			}()

			tenant := tenantgrpc.Tenant{
				Id: uuid.NewString(),
			}
			data, err := proto.Marshal(&tenant)
			assert.NoError(t, err)

			taskReq := orbital.TaskRequest{
				TaskID: stduuid.New(),
				Type:   taskType,
				Data:   data,
			}

			noOfCalls := 0
			sessionManagerClient.MockUnblockTrustMapping = func(
				_ context.Context,
				req *trustmappingv1.UnblockTrustMappingRequest,
			) (*trustmappingv1.UnblockTrustMappingResponse, error) {
				assert.Equal(t, tenant.GetId(), req.GetTenantId())

				noOfCalls++

				return tt.sessionManagerResp, tt.sessionManagerErr
			}

			responder.NewRequest(taskReq)
			taskResp := responder.NewResponse()

			assert.Equal(t, 1, noOfCalls)
			assert.Equal(t, taskReq.TaskID, taskResp.TaskID)
			assert.Equal(t, tt.expTaskResponse.Status, taskResp.Status)
			assert.Equal(t, tt.expTaskResponse.ReconcileAfterSec, taskResp.ReconcileAfterSec)
			assert.Contains(t, taskResp.ErrorMessage, tt.expTaskResponse.ErrorMessage)
		})
	}
}

func TestHandleTerminateTenant_RemoveAuth(t *testing.T) {
	unusedDB := &multitenancy.DB{}
	_, clientCon := testutils.NewGRPCSuite(t)
	unusedRegistryClient := tenantgrpc.NewServiceClient(clientCon)
	cfg := &config.Config{
		Database: testutils.TestDB,
		TenantManager: config.TenantManager{
			TerminationTimeout: 48 * time.Hour,
		},
	}

	svcRegistry := testutils.NewTestPlugins()

	_, groupManager, authzRepo, _ := createManagers(t, unusedDB, cfg, svcRegistry)
	mockTenantManager := &MockTenantManager{}

	taskType := tenantgrpc.ACTION_ACTION_TERMINATE_TENANT.String()

	t.Run("should return failed task when tenant data is invalid", func(t *testing.T) {
		sessionManagerClient, taskReq, responder := createInvalidOperatorRequest(
			t, taskType, cfg, unusedRegistryClient, unusedDB, clientCon, mockTenantManager, groupManager, authzRepo)
		noOfCalls := 0
		sessionManagerClient.MockRemoveTrustMapping = func(
			_ context.Context,
			_ *trustmappingv1.RemoveTrustMappingRequest,
		) (*trustmappingv1.RemoveTrustMappingResponse, error) {
			noOfCalls++
			return trustmappingv1.RemoveTrustMappingResponse_builder{}.Build(), nil
		}

		responder.NewRequest(taskReq)
		taskResp := responder.NewResponse()

		assert.Equal(t, 0, noOfCalls)
		assert.Equal(t, taskReq.TaskID, taskResp.TaskID)
		assert.Equal(t, string(orbital.TaskStatusFailed), taskResp.Status)
		assert.Contains(t, taskResp.ErrorMessage, operator.ErrInvalidData.Error())
	})

	tests := []struct {
		name               string
		sessionManagerResp *trustmappingv1.RemoveTrustMappingResponse
		sessionManagerErr  error
		expTaskResponse    orbital.TaskResponse
	}{
		{
			name: "should return task in progress when session manager returns error",
			sessionManagerResp: trustmappingv1.RemoveTrustMappingResponse_builder{
				Success: true,
			}.Build(),
			sessionManagerErr: assert.AnError,
			expTaskResponse: orbital.TaskResponse{
				Status:            string(orbital.TaskStatusProcessing),
				ReconcileAfterSec: 15,
			},
		},
		{
			name: "should return failed task when session manager returns unsuccessful response",
			sessionManagerResp: trustmappingv1.RemoveTrustMappingResponse_builder{
				Success: false,
			}.Build(),
			expTaskResponse: orbital.TaskResponse{
				Status:       string(orbital.TaskStatusFailed),
				ErrorMessage: operator.ErrFailedResponse.Error(),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sessionManagerClient := sessionmanager.NewFakeSessionManagerClient()
			responder := respondertest.NewResponder()
			target := orbital.TargetOperator{
				Client: responder,
			}
			clientFactory := mockClient.NewMockFactory(
				registry.NewMockService(nil, unusedRegistryClient, mappingv1.NewServiceClient(clientCon)),
				sessionmanager.NewMockService(sessionManagerClient),
			)

			op, err := operator.NewTenantOperator(unusedDB, cfg, target, clientFactory, mockTenantManager, groupManager, nil, authzRepo)
			require.NoError(t, err)

			go func() {
				err = op.RunOperator(createContext(t))
				assert.NoError(t, err)
			}()

			tenant := tenantgrpc.Tenant{
				Id: uuid.NewString(),
			}
			data, err := proto.Marshal(&tenant)
			assert.NoError(t, err)

			taskReq := orbital.TaskRequest{
				TaskID:        stduuid.New(),
				Type:          taskType,
				Data:          data,
				TaskCreatedAt: time.Now().UnixNano(),
			}

			noOfCalls := 0
			sessionManagerClient.MockRemoveTrustMapping = func(
				_ context.Context,
				req *trustmappingv1.RemoveTrustMappingRequest,
			) (*trustmappingv1.RemoveTrustMappingResponse, error) {
				assert.Equal(t, tenant.GetId(), req.GetTenantId())

				noOfCalls++

				return tt.sessionManagerResp, tt.sessionManagerErr
			}
			mockTenantManager.mockOffboardTenant = func(_ context.Context) (manager.OffboardingResult, error) {
				return manager.OffboardingResult{Status: manager.OffboardingSuccess}, nil
			}

			responder.NewRequest(taskReq)
			taskResp := responder.NewResponse()

			assert.Equal(t, 1, noOfCalls)
			assert.Equal(t, taskReq.TaskID, taskResp.TaskID)
			assert.Equal(t, tt.expTaskResponse.Status, taskResp.Status)
			assert.Equal(t, tt.expTaskResponse.ReconcileAfterSec, taskResp.ReconcileAfterSec)
			assert.Contains(t, taskResp.ErrorMessage, tt.expTaskResponse.ErrorMessage)
		},
		)
	}
}

func TestHandleTerminateTenant(t *testing.T) {
	unusedDB := &multitenancy.DB{}
	_, clientCon := testutils.NewGRPCSuite(t)
	unusedRegistryClient := tenantgrpc.NewServiceClient(clientCon)
	cfg := &config.Config{
		Database: testutils.TestDB,
		TenantManager: config.TenantManager{
			TerminationTimeout: 48 * time.Hour,
		},
	}

	svcRegistry := testutils.NewTestPlugins()

	sessionManagerClient := sessionmanager.NewFakeSessionManagerClient()
	sessionManagerClient.MockRemoveTrustMapping = func(
		_ context.Context,
		_ *trustmappingv1.RemoveTrustMappingRequest,
	) (*trustmappingv1.RemoveTrustMappingResponse, error) {
		return trustmappingv1.RemoveTrustMappingResponse_builder{
			Success: true,
		}.Build(), nil
	}
	clientFactory := mockClient.NewMockFactory(
		registry.NewMockService(nil, unusedRegistryClient, mappingv1.NewServiceClient(clientCon)),
		sessionmanager.NewMockService(sessionManagerClient),
	)

	_, groupManager, authzRepo, _ := createManagers(t, unusedDB, cfg, svcRegistry)
	mockTenantManager := MockTenantManager{}

	taskType := tenantgrpc.ACTION_ACTION_TERMINATE_TENANT.String()

	tests := []struct {
		name            string
		expTaskResponse orbital.TaskResponse
		expDeleteCalls  int
		status          manager.OffboardingStatus
		offboardingErr  error
		deleteErr       error
	}{
		{
			name: "should return failed task and not delete tenant when offboarding fails",
			expTaskResponse: orbital.TaskResponse{
				Status:       string(orbital.TaskStatusFailed),
				ErrorMessage: operator.ErrTenantOffboarding.Error(),
			},
			expDeleteCalls: 0,
			status:         manager.OffboardingFailed,
		},
		{
			name: "should return task in progress and not delete tenant when offboarding is processing",
			expTaskResponse: orbital.TaskResponse{
				Status:            string(orbital.TaskStatusProcessing),
				ReconcileAfterSec: 3,
			},
			expDeleteCalls: 0,
			status:         manager.OffboardingContinueAndWait,
		},
		{
			name: "should return task in progress and not delete tenant when offboarding returns error",
			expTaskResponse: orbital.TaskResponse{
				Status:            string(orbital.TaskStatusProcessing),
				ReconcileAfterSec: 15,
			},
			expDeleteCalls: 0,
			offboardingErr: assert.AnError,
		},
		{
			name: "should return task in progress when delete returns error",
			expTaskResponse: orbital.TaskResponse{
				Status:            string(orbital.TaskStatusProcessing),
				ReconcileAfterSec: 15,
			},
			expDeleteCalls: 1,
			status:         manager.OffboardingSuccess,
			deleteErr:      assert.AnError,
		},
		{
			name: "should return done task when delete is successful",
			expTaskResponse: orbital.TaskResponse{
				Status: string(orbital.TaskStatusDone),
			},
			expDeleteCalls: 1,
			status:         manager.OffboardingSuccess,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expTenantID := uuid.NewString()

			responder := respondertest.NewResponder()
			target := orbital.TargetOperator{
				Client: responder,
			}
			op, err := operator.NewTenantOperator(
				unusedDB,
				cfg,
				target,
				clientFactory,
				&mockTenantManager,
				groupManager,
				nil,
				authzRepo,
			)
			require.NoError(t, err)

			go func() {
				err = op.RunOperator(createContext(t))
				assert.NoError(t, err)
			}()

			tenant := tenantgrpc.Tenant{
				Id: expTenantID,
			}
			data, err := proto.Marshal(&tenant)
			assert.NoError(t, err)

			taskReq := orbital.TaskRequest{
				TaskID:        stduuid.New(),
				Type:          taskType,
				Data:          data,
				TaskCreatedAt: time.Now().UnixNano(),
			}

			noOfCalls := 0
			mockTenantManager.mockOffboardTenant = func(ctx context.Context) (manager.OffboardingResult, error) {
				id, err := cmkcontext.ExtractTenantID(ctx)
				assert.Equal(t, expTenantID, id)
				assert.NoError(t, err)

				noOfCalls++

				return manager.OffboardingResult{
					Status: tt.status,
				}, tt.offboardingErr
			}

			noOfDeleteCalls := 0
			mockTenantManager.mockDeleteTenant = func(ctx context.Context) error {
				id, err := cmkcontext.ExtractTenantID(ctx)
				assert.Equal(t, expTenantID, id)
				assert.NoError(t, err)

				noOfDeleteCalls++

				return tt.deleteErr
			}

			responder.NewRequest(taskReq)
			taskResp := responder.NewResponse()

			assert.Equal(t, 1, noOfCalls)
			assert.Equal(t, tt.expDeleteCalls, noOfDeleteCalls)
			assert.Equal(t, taskReq.TaskID, taskResp.TaskID)
			assert.Equal(t, tt.expTaskResponse.Status, taskResp.Status)
			assert.Equal(t, tt.expTaskResponse.ReconcileAfterSec, taskResp.ReconcileAfterSec)
			assert.Contains(t, taskResp.ErrorMessage, tt.expTaskResponse.ErrorMessage)
		})
	}
}

func TestHandleTerminateTenantTimeout(t *testing.T) {
	unusedDB := &multitenancy.DB{}
	_, clientCon := testutils.NewGRPCSuite(t)
	unusedRegistryClient := tenantgrpc.NewServiceClient(clientCon)

	sessionManagerClient := sessionmanager.NewFakeSessionManagerClient()
	clientFactory := mockClient.NewMockFactory(
		registry.NewMockService(nil, unusedRegistryClient, mappingv1.NewServiceClient(clientCon)),
		sessionmanager.NewMockService(sessionManagerClient),
	)

	svcRegistry := testutils.NewTestPlugins()
	_, groupManager, authzRepo, _ := createManagers(t, unusedDB, &config.Config{Database: testutils.TestDB}, svcRegistry)
	mockTenantManager := &MockTenantManager{}

	cfg := &config.Config{
		Database: testutils.TestDB,
		TenantManager: config.TenantManager{
			TerminationTimeout: time.Hour,
		},
	}

	responder := respondertest.NewResponder()
	op, err := operator.NewTenantOperator(
		unusedDB,
		cfg,
		orbital.TargetOperator{Client: responder},
		clientFactory,
		mockTenantManager,
		groupManager,
		nil,
		authzRepo,
	)
	require.NoError(t, err)

	go func() {
		err = op.RunOperator(createContext(t))
		assert.NoError(t, err)
	}()

	tenant := tenantgrpc.Tenant{Id: uuid.NewString()}
	data, err := proto.Marshal(&tenant)
	require.NoError(t, err)

	// Task was created 2 hours ago — exceeds the 1h timeout set in cfg.
	taskReq := orbital.TaskRequest{
		TaskID:        stduuid.New(),
		Type:          tenantgrpc.ACTION_ACTION_TERMINATE_TENANT.String(),
		Data:          data,
		TaskCreatedAt: time.Now().Add(-2 * time.Hour).UnixNano(),
	}

	responder.NewRequest(taskReq)
	taskResp := responder.NewResponse()

	assert.Equal(t, string(orbital.TaskStatusFailed), taskResp.Status)
	assert.Contains(t, taskResp.ErrorMessage, operator.ErrTerminationTimeout.Error())
}

func TestExtractOIDCConfig(t *testing.T) {
	tests := []struct {
		name           string
		properties     map[string]string
		expectedConfig operator.OIDCConfig
		expectError    bool
	}{
		{
			name: "valid properties",
			properties: map[string]string{
				"issuer":    "https://test.issuer.com",
				"jwks_uri":  "https://test.jwks1.com",
				"audiences": "audience1, audience2",
				"client_id": "clientID1",
			},
			expectedConfig: operator.OIDCConfig{
				Issuer:               "https://test.issuer.com",
				JwksURI:              "https://test.jwks1.com",
				Audiences:            []string{"audience1", "audience2"},
				ClientID:             "clientID1",
				AdditionalProperties: map[string]string{},
			},
		},
		{
			name: "valid properties and additional properties",
			properties: map[string]string{
				"issuer":        "https://test.issuer.com",
				"jwks_uri":      "https://test.jwks1.com",
				"audiences":     "audience1",
				"client_id":     "clientID1",
				"some-property": "some-property-value",
			},
			expectedConfig: operator.OIDCConfig{
				Issuer:    "https://test.issuer.com",
				JwksURI:   "https://test.jwks1.com",
				Audiences: []string{"audience1"},
				ClientID:  "clientID1",
				AdditionalProperties: map[string]string{
					"some-property": "some-property-value",
				},
			},
		},
		{
			name: "missing optional properties",
			properties: map[string]string{
				"issuer": "https://test.issuer.com",
			},
			expectedConfig: operator.OIDCConfig{
				Issuer:               "https://test.issuer.com",
				JwksURI:              "",
				Audiences:            []string{},
				ClientID:             "",
				AdditionalProperties: map[string]string{},
			},
		},
		{
			name:        "missing issuer property",
			properties:  map[string]string{},
			expectError: true,
		},
		{
			name: "empty issuer property",
			properties: map[string]string{
				"issuer": "",
			},
			expectError: true,
		},
	}

	for _, tt := range tests {
		t.Run(
			tt.name, func(t *testing.T) {
				config, err := operator.ExtractOIDCConfig(tt.properties)

				if tt.expectError {
					assert.Error(t, err)
				} else {
					assert.NoError(t, err)
					assert.Equal(t, tt.expectedConfig, config)
				}
			},
		)
	}
}

func TestParseCommaSeparatedValues(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected []string
	}{
		{
			name:     "empty string",
			input:    "",
			expected: []string{},
		},
		{
			name:     "single value",
			input:    "value1",
			expected: []string{"value1"},
		},
		{
			name:     "single value with spaces",
			input:    "  value1  ",
			expected: []string{"value1"},
		},
		{
			name:     "multiple values",
			input:    "value1,value2,value3",
			expected: []string{"value1", "value2", "value3"},
		},
		{
			name:     "multiple values with spaces",
			input:    " value1 , value2 , value3 ",
			expected: []string{"value1", "value2", "value3"},
		},
		{
			name:     "values with empty entries",
			input:    "value1,,value2,",
			expected: []string{"value1", "value2"},
		},
		{
			name:     "values with empty entries and spaces",
			input:    " value1 ,, value2 , ",
			expected: []string{"value1", "value2"},
		},
		{
			name:     "only commas",
			input:    ",,,",
			expected: []string{},
		},
		{
			name:     "only spaces and commas",
			input:    " , , , ",
			expected: []string{},
		},
		{
			name:     "URL values",
			input:    "https://test1.com,https://test2.com",
			expected: []string{"https://test1.com", "https://test2.com"},
		},
		{
			name:     "mixed content with empty values",
			input:    "audience1,,audience2,audience3,",
			expected: []string{"audience1", "audience2", "audience3"},
		},
	}

	for _, tt := range tests {
		t.Run(
			tt.name, func(t *testing.T) {
				result := operator.ParseCommaSeparatedValues(tt.input)
				assert.Equal(t, tt.expected, result)
			},
		)
	}
}

func TestTenantOperatorTracing(t *testing.T) {
	responder := respondertest.NewResponder()
	target := orbital.TargetOperator{
		Client: responder,
	}

	tenantID := uuid.NewString()
	schemaName, err := tmdb.EncodeSchemaNameBase62(tenantID)
	require.NoError(t, err)
	dbConn, tenants, dbCfg := testutils.NewTestDB(t, testutils.TestDBConfig{CreateDatabase: true},
		testutils.WithInitTenants(model.Tenant{
			ID:         tenantID,
			Name:       "test-tenant-01",
			DomainURL:  schemaName + ".example.com",
			SchemaName: schemaName,
		}))

	cfg := &config.Config{
		Database: dbCfg,
		Application: commoncfg.Application{
			Name: "tenant-operator",
		},
		Telemetry: commoncfg.Telemetry{
			Traces: commoncfg.Trace{
				Enabled: true,
			},
		},
	}

	_, clientCon := testutils.NewGRPCSuite(t)
	unusedRegistryClient := tenantgrpc.NewServiceClient(clientCon)
	sessionManagerClient := sessionmanager.NewFakeSessionManagerClient()
	clientFactory := mockClient.NewMockFactory(
		registry.NewMockService(nil, unusedRegistryClient, mappingv1.NewServiceClient(clientCon)),
		sessionmanager.NewMockService(sessionManagerClient),
	)

	svcRegistry := testutils.NewTestPlugins()

	tenantManager, groupManager, authzRepo, tcm := createManagers(t, dbConn, cfg, svcRegistry)
	op, err := operator.NewTenantOperator(dbConn, cfg, target, clientFactory,
		tenantManager, groupManager, tcm, authzRepo)
	require.NoError(t, err)

	validData, err := createValidTenantData(tenantID, RegionUSWest1, tenants[0])
	assert.NoError(t, err)

	go func() {
		err = op.RunOperator(t.Context())
		assert.NoError(t, err)
	}()

	taskReq := orbital.TaskRequest{
		TaskID: stduuid.New(),
		Type:   tenantgrpc.ACTION_ACTION_PROVISION_TENANT.String(),
		Data:   validData,
	}

	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider()
	tp.RegisterSpanProcessor(recorder)

	original := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)

	t.Cleanup(func() {
		otel.SetTracerProvider(original)
		_ = tp.Shutdown(t.Context())
	})

	responder.NewRequest(taskReq)
	taskResp := responder.NewResponse()
	assert.Equal(t, taskReq.TaskID, taskResp.TaskID)
	assert.Equal(t, string(orbital.TaskStatusProcessing), taskResp.Status)

	spans := recorder.Ended()
	assert.GreaterOrEqual(t, len(spans), 2)
	span := spans[0]
	assert.Equal(t, tenantgrpc.ACTION_ACTION_PROVISION_TENANT.String(), span.Name())
}

type TestConfig struct {
	TenantOperator           *operator.TenantOperator
	DB                       *multitenancy.DB
	FakeTenantService        *tenants.FakeTenantService
	FakeSessionManagerClient *sessionmanager.FakeSessionManagerClient
	TenantIDs                []string
}

// newTestOperator creates and returns a new instance of TenantOperator along with its dependencies
// for use in tests. It sets up a test database, AMQP client, fake tenant service, and fake session manager client.
// Returns:
//   - *operator.TenantOperator: the initialized TenantOperator
//   - *multitenancy.DB: the test multitenancy database
//   - *tenants.FakeTenantService: the fake tenant service for testing
//   - *sessionmanager.FakeSessionManagerClient: the fake session manager client for testing
func newTestOperator(t *testing.T) TestConfig {
	t.Helper()
	multitenancyDB, list, cfgDB := testutils.NewTestDB(
		t,
		testutils.TestDBConfig{CreateDatabase: true},
	)

	amqpClient, _ := testutils.NewAMQPClient(t, testutils.AMQPCfg{})

	fakeTenantService := tenants.NewFakeTenantService()
	_, grpcClient := testutils.NewGRPCSuite(
		t,
		func(s *grpc.Server) {
			tenantgrpc.RegisterServiceServer(s, fakeTenantService)
		},
	)

	cfg := &config.Config{
		Database: cfgDB,
	}

	operatorTarget := orbital.TargetOperator{
		Client: amqpClient,
	}
	tenantClient := tenantgrpc.NewServiceClient(grpcClient)
	sessionManagerClient := sessionmanager.NewFakeSessionManagerClient()

	clientFactory := mockClient.NewMockFactory(
		registry.NewMockService(nil, tenantClient, mappingv1.NewServiceClient(grpcClient)),
		sessionmanager.NewMockService(sessionManagerClient),
	)

	svcRegistry := testutils.NewTestPlugins()

	tenantManager, groupManager, authzRepo, tcm := createManagers(t, multitenancyDB, cfg, svcRegistry)
	tenantOperator, err := operator.NewTenantOperator(
		multitenancyDB,
		cfg,
		operatorTarget,
		clientFactory,
		tenantManager,
		groupManager,
		tcm,
		authzRepo,
	)
	require.NoError(t, err, "Failed to create TenantOperator")
	require.NotNil(t, tenantOperator, "TenantOperator should not be nil")

	return TestConfig{
		tenantOperator, multitenancyDB, fakeTenantService,
		sessionManagerClient, list,
	}
}

// buildRequest creates a properly structured task request with TaskID
func buildRequest(taskID stduuid.UUID, actionType string, data []byte) orbital.TaskRequest {
	return orbital.TaskRequest{
		TaskID:        taskID,
		Type:          actionType,
		Data:          data,
		TaskCreatedAt: time.Now().UnixNano(),
	}
}

// createValidTenantData is a helper to create valid tenant protobuf data
func createValidTenantData(tenantID, region, name string) ([]byte, error) {
	tenant := &tenantgrpc.Tenant{
		Id:     tenantID,
		Region: region,
		Name:   name,
	}

	return proto.Marshal(tenant)
}
