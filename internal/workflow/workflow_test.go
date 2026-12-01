package workflow_test

import (
	"database/sql"
	"testing"

	"github.com/google/uuid"
	"github.com/openkcm/common-sdk/pkg/commoncfg"
	"github.com/stretchr/testify/assert"
	"google.golang.org/grpc"

	systemgrpc "github.com/openkcm/api-sdk/proto/kms/api/cmk/registry/system/v1"

	cmkapi "github.com/openkcm/cmk/internal/api/cmk/generated"
	"github.com/openkcm/cmk/internal/clients"
	"github.com/openkcm/cmk/internal/clients/registry/systems"
	"github.com/openkcm/cmk/internal/config"
	"github.com/openkcm/cmk/internal/db"
	eventprocessor "github.com/openkcm/cmk/internal/event-processor"
	"github.com/openkcm/cmk/internal/manager"
	"github.com/openkcm/cmk/internal/model"
	"github.com/openkcm/cmk/internal/multitenancy"
	"github.com/openkcm/cmk/internal/pluginregistry/service/api/keymanagement"
	"github.com/openkcm/cmk/internal/repo"
	sqlRepo "github.com/openkcm/cmk/internal/repo/sql"
	"github.com/openkcm/cmk/internal/testutils"
	"github.com/openkcm/cmk/internal/testutils/testplugins"
	"github.com/openkcm/cmk/internal/workflow"
)

var (
	userID01     = "00000000-0000-0000-0000-000000000001"
	userID02     = "00000000-0000-0000-0000-000000000002"
	userID03     = "00000000-0000-0000-0000-000000000003"
	userID04     = "00000000-0000-0000-0000-000000000004"
	artifactID01 = uuid.MustParse("00000000-0000-0000-1111-000000000001")

	sqlNullBoolNull  = sql.NullBool{Bool: true, Valid: false}
	sqlNullBoolTrue  = sql.NullBool{Bool: true, Valid: true}
	sqlNullBoolFalse = sql.NullBool{Bool: false, Valid: true}
)

func SetupWorkflowManager(t *testing.T) (*manager.Manager, *multitenancy.DB, string, *testplugins.TestKeyManagement) {
	t.Helper()

	dbCon, tenants, dbConf := testutils.NewTestDB(t, testutils.TestDBConfig{CreateDatabase: true})
	cfg := config.Config{
		Database: dbConf,
	}
	tenant := tenants[0]
	ctx := testutils.CreateCtxWithTenant(tenant)

	pluginOp := testplugins.NewTestKeyManagement(true, true)
	svcRegistry := testutils.NewTestPlugins(testplugins.WithKeyManagement(testplugins.Name, pluginOp))

	logger := testutils.SetupLoggerWithBuffer()
	systemService := systems.NewFakeService(logger)
	_, grpcClient := testutils.NewGRPCSuite(t,
		func(s *grpc.Server) {
			systemgrpc.RegisterServiceServer(s, systemService)
		},
	)

	clientsFactory, err := clients.NewFactory(&config.Config{
		Services: config.Services{
			Registry: &commoncfg.GRPCClient{
				Enabled: true,
				Address: grpcClient.Target(),
				SecretRef: &commoncfg.SecretRef{
					Type: commoncfg.InsecureSecretType,
				},
			},
		},
	})

	assert.NoError(t, err)
	t.Cleanup(
		func() {
			assert.NoError(t, clientsFactory.Close())
		},
	)

	r := sqlRepo.NewRepository(dbCon)
	eventFactory, err := eventprocessor.NewEventFactory(ctx, &cfg, r)
	assert.NoError(t, err)

	ksConfig := testutils.NewKeystore(func(_ *model.Keystore) {})
	keystoreDefaultCert := testutils.NewCertificate(func(c *model.Certificate) {
		c.Purpose = model.CertificatePurposeRoleManagement
		c.CommonName = testutils.TestDefaultKeystoreCommonName
	})
	keystoreKeyMgmtCert := testutils.NewCertificate(func(c *model.Certificate) {
		c.Purpose = model.CertificatePurposeKeyManagement
		c.CommonName = testutils.TestDefaultKeystoreCommonName + "-key-mgmt"
	})
	testutils.CreateTestEntities(ctx, t, r, ksConfig, keystoreDefaultCert, keystoreKeyMgmtCert)

	migrator, err := db.NewMigrator(r, &cfg)
	assert.NoError(t, err)

	return manager.New(ctx, r, nil, &cfg, clientsFactory, svcRegistry, eventFactory, nil, migrator, nil, nil), dbCon, tenants[0], pluginOp
}

func TestWorkflowLifecycleTransitions(t *testing.T) {
	wfMutator := testutils.NewMutator(func() model.Workflow {
		return model.Workflow{
			ID:          uuid.New(),
			State:       model.WorkflowStateInitial,
			InitiatorID: userID01,
			Tasks: []model.WorkflowTask{
				{ID: uuid.New(), AssigneeRole: model.AssigneeRoleApprover, UserID: userID02, Approved: sqlNullBoolNull},
				{ID: uuid.New(), AssigneeRole: model.AssigneeRoleApprover, UserID: userID03, Approved: sqlNullBoolNull},
			},
			ArtifactType: model.WorkflowArtifactTypeKey,
			ArtifactID:   artifactID01,
			ActionType:   model.WorkflowActionTypeUpdateState,
			Parameters:   "DISABLED",
		}
	})

	tests := []struct {
		name                   string
		workflow               model.Workflow
		actorID                string
		transition             workflow.Transition
		expectErr              bool
		errMessage             string                // If expectErr is true, this is the expected error message
		expectedState          model.WorkflowState   // If expectErr is false, this is the expected state after the transition
		mutateBeforeTransition func(*model.Workflow) // Optional: inject an invalid enum value before the transition runs.
	}{
		{
			name: "create from initial",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateInitial
			}),
			actorID:       userID01,
			transition:    workflow.TransitionCreate,
			expectErr:     false,
			expectedState: model.WorkflowStateWaitApproval,
		},
		{
			name: "create from initial not enough approvers",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateInitial
				wf.Tasks = []model.WorkflowTask{
					{ID: uuid.New(), AssigneeRole: model.AssigneeRoleApprover, UserID: userID02, Approved: sqlNullBoolNull},
				}
			}),
			actorID:    userID01,
			transition: workflow.TransitionCreate,
			expectErr:  true,
			errMessage: "insufficient approvers to transition to next state: 1, required: 2",
		},
		{
			name: "revoke from initial",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateInitial
			}),
			actorID:    userID01,
			transition: workflow.TransitionRevoke,
			expectErr:  true,
			errMessage: "failed to execute transition REVOKE: event REVOKE inappropriate in current state INITIAL",
		},
		{
			name: "reject from initial",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateInitial
			}),
			actorID:    userID02,
			transition: workflow.TransitionReject,
			expectErr:  true,
			errMessage: "failed to execute transition REJECT: event REJECT inappropriate in current state INITIAL",
		},
		{
			name: "approve from initial",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateInitial
			}),
			actorID:    userID02,
			transition: workflow.TransitionApprove,
			expectErr:  true,
			errMessage: "failed to execute transition APPROVE: event APPROVE inappropriate in current state INITIAL",
		},
		{
			name: "confirm from initial",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateInitial
			}),
			actorID:    userID01,
			transition: workflow.TransitionConfirm,
			expectErr:  true,
			errMessage: "failed to execute transition CONFIRM: event CONFIRM inappropriate in current state INITIAL",
		},
		{
			name: "expire from initial",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateInitial
			}),
			actorID:    userID01,
			transition: workflow.TransitionExpire,
			expectErr:  true,
			errMessage: "automated transition cannot be triggered by user input",
		},
		{
			name: "execute from initial",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateInitial
			}),
			actorID:    userID01,
			transition: workflow.TransitionExecute,
			expectErr:  true,
			errMessage: "automated transition cannot be triggered by user input",
		},
		{
			name: "fail from initial",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateInitial
			}),
			actorID:    userID01,
			transition: workflow.TransitionFail,
			expectErr:  true,
			errMessage: "automated transition cannot be triggered by user input",
		},
		{
			name: "create from revoked",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateRevoked
			}),
			actorID:    userID01,
			transition: workflow.TransitionCreate,
			expectErr:  true,
			errMessage: "failed to execute transition CREATE: " +
				"event CREATE inappropriate in current state REVOKED",
		},
		{
			name: "approve from revoked",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateRevoked
			}),
			actorID:    userID02,
			transition: workflow.TransitionApprove,
			expectErr:  true,
			errMessage: "failed to execute transition APPROVE: " +
				"event APPROVE inappropriate in current state REVOKED",
		},
		{
			name: "reject from revoked",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateRevoked
			}),
			actorID:    userID02,
			transition: workflow.TransitionReject,
			expectErr:  true,
			errMessage: "failed to execute transition REJECT: " +
				"event REJECT inappropriate in current state REVOKED",
		},
		{
			name: "revoke from revoked",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateRevoked
			}),
			actorID:    userID01,
			transition: workflow.TransitionRevoke,
			expectErr:  true,
			errMessage: "failed to execute transition REVOKE: " +
				"event REVOKE inappropriate in current state REVOKED",
		},
		{
			name: "expire from revoked",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateRevoked
			}),
			actorID:    userID01,
			transition: workflow.TransitionExpire,
			expectErr:  true,
			errMessage: "automated transition cannot be triggered by user input",
		},
		{
			name: "confirm from revoked",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateRevoked
			}),
			actorID:    userID01,
			transition: workflow.TransitionConfirm,
			expectErr:  true,
			errMessage: "failed to execute transition CONFIRM: " +
				"event CONFIRM inappropriate in current state REVOKED",
		},
		{
			name: "execute from revoked",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateRevoked
			}),
			actorID:    userID01,
			transition: workflow.TransitionExecute,
			expectErr:  true,
			errMessage: "automated transition cannot be triggered by user input",
		},
		{
			name: "fail from revoked",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateRevoked
			}),
			actorID:    userID01,
			transition: workflow.TransitionFail,
			expectErr:  true,
			errMessage: "automated transition cannot be triggered by user input",
		},
		{
			name: "create from rejected",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateRejected
			}),
			actorID:    userID01,
			transition: workflow.TransitionCreate,
			expectErr:  true,
			errMessage: "failed to execute transition CREATE: event CREATE inappropriate in current state REJECTED",
		},
		{
			name: "approve from rejected",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateRejected
			}),
			actorID:    userID02,
			transition: workflow.TransitionApprove,
			expectErr:  true,
			errMessage: "failed to execute transition APPROVE: event APPROVE inappropriate in current state REJECTED",
		},
		{
			name: "reject from rejected",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateRejected
			}),
			actorID:    userID02,
			transition: workflow.TransitionReject,
			expectErr:  true,
			errMessage: "failed to execute transition REJECT: event REJECT inappropriate in current state REJECTED",
		},
		{
			name: "revoke from rejected",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateRejected
			}),
			actorID:    userID01,
			transition: workflow.TransitionRevoke,
			expectErr:  true,
			errMessage: "failed to execute transition REVOKE: event REVOKE inappropriate in current state REJECTED",
		},
		{
			name: "expire from rejected",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateRejected
			}),
			actorID:    userID01,
			transition: workflow.TransitionExpire,
			expectErr:  true,
			errMessage: "automated transition cannot be triggered by user input",
		},
		{
			name: "confirm from rejected",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateRejected
			}),
			actorID:    userID01,
			transition: workflow.TransitionConfirm,
			expectErr:  true,
			errMessage: "failed to execute transition CONFIRM: event CONFIRM inappropriate in current state REJECTED",
		},
		{
			name: "execute from rejected",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateRejected
			}),
			actorID:    userID01,
			transition: workflow.TransitionExecute,
			expectErr:  true,
			errMessage: "automated transition cannot be triggered by user input",
		},
		{
			name: "fail from rejected",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateRejected
			}),
			actorID:    userID01,
			transition: workflow.TransitionFail,
			expectErr:  true,
			errMessage: "automated transition cannot be triggered by user input",
		},
		{
			name: "create from expired",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateExpired
			}),
			actorID:    userID01,
			transition: workflow.TransitionCreate,
			expectErr:  true,
			errMessage: "failed to execute transition CREATE: event CREATE inappropriate in current state EXPIRED",
		},
		{
			name: "approve from expired",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateExpired
			}),
			actorID:    userID02,
			transition: workflow.TransitionApprove,
			expectErr:  true,
			errMessage: "failed to execute transition APPROVE: event APPROVE inappropriate in current state EXPIRED",
		},
		{
			name: "reject from expired",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateExpired
			}),
			actorID:    userID02,
			transition: workflow.TransitionReject,
			expectErr:  true,
			errMessage: "failed to execute transition REJECT: event REJECT inappropriate in current state EXPIRED",
		},
		{
			name: "revoke from expired",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateExpired
			}),
			actorID:    userID01,
			transition: workflow.TransitionRevoke,
			expectErr:  true,
			errMessage: "failed to execute transition REVOKE: event REVOKE inappropriate in current state EXPIRED",
		},
		{
			name: "expire from expired",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateExpired
			}),
			actorID:    userID01,
			transition: workflow.TransitionExpire,
			expectErr:  true,
			errMessage: "automated transition cannot be triggered by user input",
		},
		{
			name: "confirm from expired",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateExpired
			}),
			actorID:    userID01,
			transition: workflow.TransitionConfirm,
			expectErr:  true,
			errMessage: "failed to execute transition CONFIRM: event CONFIRM inappropriate in current state EXPIRED",
		},
		{
			name: "execute from expired",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateExpired
			}),
			actorID:    userID01,
			transition: workflow.TransitionExecute,
			expectErr:  true,
			errMessage: "automated transition cannot be triggered by user input",
		},
		{
			name: "fail from expired",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateExpired
			}),
			actorID:    userID01,
			transition: workflow.TransitionFail,
			expectErr:  true,
			errMessage: "automated transition cannot be triggered by user input",
		},
		{
			name: "create from wait approval",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateWaitApproval
			}),
			actorID:    userID01,
			transition: workflow.TransitionCreate,
			expectErr:  true,
			errMessage: "failed to execute transition CREATE: " +
				"event CREATE inappropriate in current state WAIT_APPROVAL",
		},
		{
			name: "revoke from wait approval",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateWaitApproval
			}),
			actorID:       userID01,
			transition:    workflow.TransitionRevoke,
			expectErr:     false,
			expectedState: model.WorkflowStateRevoked,
		},
		{
			name: "approve from wait approval not final",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateWaitApproval
			}),
			actorID:       userID02,
			transition:    workflow.TransitionApprove,
			expectErr:     false,
			expectedState: model.WorkflowStateWaitApproval,
		},
		{
			name: "approve from wait approval final",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateWaitApproval
				// Set all approvers
				wf.Tasks = []model.WorkflowTask{
					{ID: uuid.New(), AssigneeRole: model.AssigneeRoleApprover, UserID: userID02, Approved: sqlNullBoolNull},
					{ID: uuid.New(), AssigneeRole: model.AssigneeRoleApprover, UserID: userID03, Approved: sqlNullBoolTrue},
				}
			}),
			actorID:       userID02,
			transition:    workflow.TransitionApprove,
			expectErr:     false,
			expectedState: model.WorkflowStateWaitConfirmation,
		},
		{
			name: "approve from wait approval reach threshold",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateWaitApproval
				// Set all approvers
				wf.Tasks = []model.WorkflowTask{
					{ID: uuid.New(), AssigneeRole: model.AssigneeRoleApprover, UserID: userID01, Approved: sqlNullBoolNull},
					{ID: uuid.New(), AssigneeRole: model.AssigneeRoleApprover, UserID: userID02, Approved: sqlNullBoolNull},
					{ID: uuid.New(), AssigneeRole: model.AssigneeRoleApprover, UserID: userID03, Approved: sqlNullBoolTrue},
				}
			}),
			actorID:       userID02,
			transition:    workflow.TransitionApprove,
			expectErr:     false,
			expectedState: model.WorkflowStateWaitConfirmation,
		},
		{
			name: "reject from wait approval first rejected",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateWaitApproval
				// Set all approvers
				wf.Tasks = []model.WorkflowTask{
					{ID: uuid.New(), AssigneeRole: model.AssigneeRoleApprover, UserID: userID01, Approved: sqlNullBoolNull},
					{ID: uuid.New(), AssigneeRole: model.AssigneeRoleApprover, UserID: userID02, Approved: sqlNullBoolNull},
					{ID: uuid.New(), AssigneeRole: model.AssigneeRoleApprover, UserID: userID03, Approved: sqlNullBoolNull},
					{ID: uuid.New(), AssigneeRole: model.AssigneeRoleApprover, UserID: userID04, Approved: sqlNullBoolNull},
				}
			}),
			actorID:    userID02,
			transition: workflow.TransitionReject,
			expectErr:  false,
			// Still in wait approval as other 3 approvers can still approve to meet threshold (2)
			expectedState: model.WorkflowStateWaitApproval,
		},
		{
			name: "reject from wait approval early rejected, impossible to approve",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateWaitApproval
				// Set all approvers
				wf.Tasks = []model.WorkflowTask{
					{ID: uuid.New(), AssigneeRole: model.AssigneeRoleApprover, UserID: userID01, Approved: sqlNullBoolNull},
					{ID: uuid.New(), AssigneeRole: model.AssigneeRoleApprover, UserID: userID02, Approved: sqlNullBoolNull},
					{ID: uuid.New(), AssigneeRole: model.AssigneeRoleApprover, UserID: userID03, Approved: sqlNullBoolNull},
				}
			}),
			actorID:    userID02,
			transition: workflow.TransitionReject,
			expectErr:  false,
			// Now rejected as even if all others approve, threshold (2) cannot be met
			expectedState: model.WorkflowStateRejected,
		},
		{
			name: "approve from wait approval not approver",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateWaitApproval
				wf.Tasks = []model.WorkflowTask{
					{ID: uuid.New(), AssigneeRole: model.AssigneeRoleApprover, UserID: userID02, Approved: sqlNullBoolTrue},
				}
			}),
			actorID:    userID01,
			transition: workflow.TransitionApprove,
			expectErr:  true,
			errMessage: "invalid event actor: " +
				"user 00000000-0000-0000-0000-000000000001 is not the approver of the workflow",
		},
		{
			name: "confirm from wait approval",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateWaitApproval
			}),
			actorID:    userID01,
			transition: workflow.TransitionConfirm,
			expectErr:  true,
			errMessage: "failed to execute transition CONFIRM: " +
				"event CONFIRM inappropriate in current state WAIT_APPROVAL",
		},
		{
			name: "reject from wait approval",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateWaitApproval
				// Set all approvers
				wf.Tasks = []model.WorkflowTask{
					{ID: uuid.New(), AssigneeRole: model.AssigneeRoleApprover, UserID: userID02, Approved: sqlNullBoolFalse},
					{ID: uuid.New(), AssigneeRole: model.AssigneeRoleApprover, UserID: userID03, Approved: sqlNullBoolTrue},
				}
			}),
			actorID:       userID02,
			transition:    workflow.TransitionReject,
			expectErr:     false,
			expectedState: model.WorkflowStateRejected,
		},
		{
			name: "reject from wait approval not approver",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateWaitApproval
				// Set all approvers
				wf.Tasks = []model.WorkflowTask{
					{ID: uuid.New(), AssigneeRole: model.AssigneeRoleApprover, UserID: userID02, Approved: sqlNullBoolFalse},
				}
			}),
			actorID:    userID01,
			transition: workflow.TransitionReject,
			expectErr:  true,
			errMessage: "invalid event actor: " +
				"user 00000000-0000-0000-0000-000000000001 is not the approver of the workflow",
		},
		{
			name: "expire from wait approval",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateWaitApproval
			}),
			actorID:    userID01,
			transition: workflow.TransitionExpire,
			expectErr:  true,
			errMessage: "automated transition cannot be triggered by user input",
		},
		{
			name: "execute from wait approval",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateWaitApproval
			}),
			actorID:    userID01,
			transition: workflow.TransitionExecute,
			expectErr:  true,
			errMessage: "automated transition cannot be triggered by user input",
		},
		{
			name: "fail from wait approval",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateWaitApproval
			}),
			actorID:    userID01,
			transition: workflow.TransitionFail,
			expectErr:  true,
			errMessage: "automated transition cannot be triggered by user input",
		},
		{
			name: "create from wait confirmation",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateWaitConfirmation
			}),
			actorID:    userID01,
			transition: workflow.TransitionCreate,
			expectErr:  true,
			errMessage: "failed to execute transition CREATE: " +
				"event CREATE inappropriate in current state WAIT_CONFIRMATION",
		},
		{
			name: "revoke from wait confirmation",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateWaitConfirmation
			}),
			actorID:       userID01,
			transition:    workflow.TransitionRevoke,
			expectErr:     false,
			expectedState: model.WorkflowStateRevoked,
		},
		{
			name: "approve from wait confirmation",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateWaitConfirmation
			}),
			actorID:    userID02,
			transition: workflow.TransitionApprove,
			expectErr:  true,
			errMessage: "failed to execute transition APPROVE: " +
				"event APPROVE inappropriate in current state WAIT_CONFIRMATION",
		},
		{
			name: "reject from wait confirmation",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateWaitConfirmation
			}),
			actorID:    userID02,
			transition: workflow.TransitionReject,
			expectErr:  true,
			errMessage: "failed to execute transition REJECT: " +
				"event REJECT inappropriate in current state WAIT_CONFIRMATION",
		},
		{
			name: "expire from wait confirmation",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateWaitConfirmation
			}),
			actorID:    userID01,
			transition: workflow.TransitionExpire,
			expectErr:  true,
			errMessage: "automated transition cannot be triggered by user input",
		},
		{
			name: "confirm from wait confirmation",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateWaitConfirmation
			}),
			actorID:       userID01,
			transition:    workflow.TransitionConfirm,
			expectErr:     false,
			expectedState: model.WorkflowStateSuccessful,
		},
		{
			name: "confirm from wait confirmation wrong artifact type",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateWaitConfirmation
			}),
			mutateBeforeTransition: func(wf *model.Workflow) {
				wf.ArtifactType = "SOMETHING"
			},
			actorID:       userID01,
			transition:    workflow.TransitionConfirm,
			expectErr:     false,
			expectedState: model.WorkflowStateFailed,
		},
		{
			name: "confirm from wait confirmation wrong action type",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateWaitConfirmation
			}),
			mutateBeforeTransition: func(wf *model.Workflow) {
				wf.ActionType = "DOSTUFF"
			},
			actorID:       userID01,
			transition:    workflow.TransitionConfirm,
			expectErr:     false,
			expectedState: model.WorkflowStateFailed,
		},
		{
			name: "confirm from wait confirmation wrong parameters",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateWaitConfirmation
				wf.Parameters = "WRONG"
			}),
			actorID:       userID01,
			transition:    workflow.TransitionConfirm,
			expectErr:     false,
			expectedState: model.WorkflowStateFailed,
		},
		{
			name: "confirm from wait confirmation wrong as approver",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateWaitConfirmation
			}),
			actorID:    userID02,
			transition: workflow.TransitionConfirm,
			expectErr:  true,
			errMessage: "invalid event actor: " +
				"user 00000000-0000-0000-0000-000000000002 is not the initiator of the workflow",
		},
		{
			name: "execute from wait confirmation",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateWaitConfirmation
			}),
			actorID:    userID01,
			transition: workflow.TransitionExecute,
			expectErr:  true,
			errMessage: "automated transition cannot be triggered by user input",
		},
		{
			name: "fail from wait confirmation",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateWaitConfirmation
			}),
			actorID:    userID01,
			transition: workflow.TransitionFail,
			expectErr:  true,
			errMessage: "automated transition cannot be triggered by user input",
		},
		{
			name: "create from executing",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateExecuting
			}),
			actorID:    userID01,
			transition: workflow.TransitionCreate,
			expectErr:  true,
			errMessage: "failed to execute transition CREATE: event CREATE inappropriate in current state EXECUTING",
		},
		{
			name: "approve from executing",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateExecuting
			}),
			actorID:    userID02,
			transition: workflow.TransitionApprove,
			expectErr:  true,
			errMessage: "failed to execute transition APPROVE: event APPROVE inappropriate in current state EXECUTING",
		},
		{
			name: "reject from executing",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateExecuting
			}),
			actorID:    userID02,
			transition: workflow.TransitionReject,
			expectErr:  true,
			errMessage: "failed to execute transition REJECT: event REJECT inappropriate in current state EXECUTING",
		},
		{
			name: "revoke from executing",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateExecuting
			}),
			actorID:    userID01,
			transition: workflow.TransitionRevoke,
			expectErr:  true,
			errMessage: "failed to execute transition REVOKE: event REVOKE inappropriate in current state EXECUTING",
		},
		{
			name: "expire from executing",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateExecuting
			}),
			actorID:    userID01,
			transition: workflow.TransitionExpire,
			expectErr:  true,
			errMessage: "automated transition cannot be triggered by user input",
		},
		{
			name: "confirm from executing",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateExecuting
			}),
			actorID:    userID01,
			transition: workflow.TransitionConfirm,
			expectErr:  true,
			errMessage: "failed to execute transition CONFIRM: event CONFIRM inappropriate in current state EXECUTING",
		},
		{
			name: "execute from executing",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateExecuting
			}),
			actorID:    userID01,
			transition: workflow.TransitionExecute,
			expectErr:  true,
			errMessage: "automated transition cannot be triggered by user input",
		},
		{
			name: "fail from executing",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateExecuting
			}),
			actorID:    userID01,
			transition: workflow.TransitionFail,
			expectErr:  true,
			errMessage: "automated transition cannot be triggered by user input",
		},
		{
			name: "create from successful",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateSuccessful
			}),
			actorID:    userID01,
			transition: workflow.TransitionCreate,
			expectErr:  true,
			errMessage: "failed to execute transition CREATE: event CREATE inappropriate in current state SUCCESSFUL",
		},
		{
			name: "approve from successful",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateSuccessful
			}),
			actorID:    userID02,
			transition: workflow.TransitionApprove,
			expectErr:  true,
			errMessage: "failed to execute transition APPROVE: event APPROVE inappropriate in current state SUCCESSFUL",
		},
		{
			name: "reject from successful",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateSuccessful
			}),
			actorID:    userID02,
			transition: workflow.TransitionReject,
			expectErr:  true,
			errMessage: "failed to execute transition REJECT: event REJECT inappropriate in current state SUCCESSFUL",
		},
		{
			name: "revoke from successful",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateSuccessful
			}),
			actorID:    userID01,
			transition: workflow.TransitionRevoke,
			expectErr:  true,
			errMessage: "failed to execute transition REVOKE: event REVOKE inappropriate in current state SUCCESSFUL",
		},
		{
			name: "expire from successful",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateSuccessful
			}),
			actorID:    userID01,
			transition: workflow.TransitionExpire,
			expectErr:  true,
			errMessage: "automated transition cannot be triggered by user input",
		},
		{
			name: "confirm from successful",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateSuccessful
			}),
			actorID:    userID01,
			transition: workflow.TransitionConfirm,
			expectErr:  true,
			errMessage: "failed to execute transition CONFIRM: event CONFIRM inappropriate in current state SUCCESSFUL",
		},
		{
			name: "execute from successful",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateSuccessful
			}),
			actorID:    userID01,
			transition: workflow.TransitionExecute,
			expectErr:  true,
			errMessage: "automated transition cannot be triggered by user input",
		},
		{
			name: "fail from successful",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateSuccessful
			}),
			actorID:    userID01,
			transition: workflow.TransitionFail,
			expectErr:  true,
			errMessage: "automated transition cannot be triggered by user input",
		},
		{
			name: "create from failed",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateFailed
			}),
			actorID:    userID01,
			transition: workflow.TransitionCreate,
			expectErr:  true,
			errMessage: "failed to execute transition CREATE: event CREATE inappropriate in current state FAILED",
		},
		{
			name: "approve from failed",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateFailed
			}),
			actorID:    userID02,
			transition: workflow.TransitionApprove,
			expectErr:  true,
			errMessage: "failed to execute transition APPROVE: event APPROVE inappropriate in current state FAILED",
		},
		{
			name: "reject from failed",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateFailed
			}),
			actorID:    userID02,
			transition: workflow.TransitionReject,
			expectErr:  true,
			errMessage: "failed to execute transition REJECT: event REJECT inappropriate in current state FAILED",
		},
		{
			name: "revoked from failed",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateFailed
			}),
			actorID:    userID01,
			transition: workflow.TransitionRevoke,
			expectErr:  true,
			errMessage: "failed to execute transition REVOKE: event REVOKE inappropriate in current state FAILED",
		},
		{
			name: "expire from failed",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateFailed
			}),
			actorID:    userID01,
			transition: workflow.TransitionExpire,
			expectErr:  true,
			errMessage: "automated transition cannot be triggered by user input",
		},
		{
			name: "confirm from failed",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateFailed
			}),
			actorID:    userID01,
			transition: workflow.TransitionConfirm,
			expectErr:  true,
			errMessage: "failed to execute transition CONFIRM: event CONFIRM inappropriate in current state FAILED",
		},
		{
			name: "execute from failed",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateFailed
			}),
			actorID:    userID01,
			transition: workflow.TransitionExecute,
			expectErr:  true,
			errMessage: "automated transition cannot be triggered by user input",
		},
		{
			name: "fail from failed",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateFailed
			}),
			actorID:    userID01,
			transition: workflow.TransitionFail,
			expectErr:  true,
			errMessage: "automated transition cannot be triggered by user input",
		},
	}

	mgr, db, tenant, provider := SetupWorkflowManager(t)
	r := sqlRepo.NewRepository(db)

	ctx := testutils.CreateCtxWithTenant(tenant)
	keyConf := &model.KeyConfiguration{
		ID: uuid.New(), AdminGroup: *testutils.NewGroup(func(_ *model.Group) {}),
		CreatorID: uuid.NewString(),
	}
	err := r.Create(ctx, keyConf)
	assert.NoError(t, err)
	ctx = testutils.InjectBusinessUserDataIntoContext(ctx, uuid.NewString(), []string{keyConf.AdminGroup.IAMIdentifier})

	providerKey, err := provider.CreateKey(t.Context(), &keymanagement.CreateKeyRequest{KeyType: keymanagement.BYOK})
	assert.NoError(t, err)

	testutils.CreateTestEntities(
		ctx,
		t,
		r,
		testutils.NewKey(func(k *model.Key) {
			k.ID = artifactID01
			k.KeyConfigurationID = keyConf.ID
			k.NativeID = &providerKey.KeyID
		}),
	)

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Prepare
			err := r.Create(ctx, &tt.workflow)
			assert.NoError(t, err)

			// Act
			lifecycle := workflow.NewLifecycle(&tt.workflow, mgr.Keys, mgr.KeyConfig, mgr.System, r, tt.actorID, 2)

			if tt.mutateBeforeTransition != nil {
				// Inject an invalid enum value to verify the FSM falls through
				// to FAILED and the Valuer rejects the value on persistence.
				tt.mutateBeforeTransition(&tt.workflow)
				transitionErr := lifecycle.ValidateAndApplyTransition(ctx, tt.transition)
				assert.ErrorIs(t, transitionErr, workflow.ErrUpdateWorkflowState)
				assert.Equal(t, tt.expectedState, tt.workflow.State)
				return
			}

			transitionErr := lifecycle.ValidateAndApplyTransition(ctx, tt.transition)

			// Verify
			// Retrieve workflow from database again to get most up-to-date representation
			wf := &model.Workflow{ID: tt.workflow.ID}
			ok, retrievalErr := r.First(ctx, wf, *repo.NewQuery())
			assert.NoError(t, retrievalErr)

			if tt.expectErr {
				assert.Error(t, transitionErr)
				assert.EqualError(t, transitionErr, tt.errMessage)
			} else {
				assert.NoError(t, transitionErr)
				assert.True(t, ok)
				assert.Equal(t, tt.expectedState, wf.State)
			}
		})
	}
}

func TestWorkflowLifecycleExpiration(t *testing.T) {
	wfMutator := testutils.NewMutator(func() model.Workflow {
		return model.Workflow{
			ID:          uuid.New(),
			State:       model.WorkflowStateInitial,
			InitiatorID: userID01,
			Tasks: []model.WorkflowTask{
				{ID: uuid.New(), AssigneeRole: model.AssigneeRoleApprover, UserID: userID02, Approved: sqlNullBoolNull},
				{ID: uuid.New(), AssigneeRole: model.AssigneeRoleApprover, UserID: userID03, Approved: sqlNullBoolNull},
			},
			ArtifactType: model.WorkflowArtifactTypeKey,
			ArtifactID:   artifactID01,
			ActionType:   model.WorkflowActionTypeUpdateState,
			Parameters:   "DISABLED",
		}
	})
	tests := []struct {
		name       string
		workflow   model.Workflow
		expectErr  bool
		errMessage string // If expectErr is true, this is the expected error message
	}{
		{
			name: "TestWorkflowLifecycleExpiration_FromInitial",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateInitial
			}),
			expectErr:  true,
			errMessage: "failed to execute transition EXPIRE: event EXPIRE inappropriate in current state INITIAL",
		},
		{
			name: "TestWorkflowLifecycleExpiration_FromRevoked",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateRevoked
			}),
			expectErr:  true,
			errMessage: "failed to execute transition EXPIRE: event EXPIRE inappropriate in current state REVOKED",
		},
		{
			name: "TestWorkflowLifecycleExpiration_FromRejected",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateRejected
			}),
			expectErr:  true,
			errMessage: "failed to execute transition EXPIRE: event EXPIRE inappropriate in current state REJECTED",
		},
		{
			name: "TestWorkflowLifecycleExpiration_FromExpired",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateExpired
			}),
			expectErr:  true,
			errMessage: "failed to execute transition EXPIRE: event EXPIRE inappropriate in current state EXPIRED",
		},
		{
			name: "TestWorkflowLifecycleExpiration_FromWaitApproval",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateWaitApproval
			}),
			expectErr: false,
		},
		{
			name: "TestWorkflowLifecycleExpiration_FromWaitConfirmation",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateWaitConfirmation
			}),
			expectErr: false,
		},
		{
			name: "TestWorkflowLifecycleExpiration_FromExecuting",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateExecuting
			}),
			expectErr: false,
		},
		{
			name: "TestWorkflowLifecycleExpiration_FromSuccessful",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateSuccessful
			}),
			expectErr:  true,
			errMessage: "failed to execute transition EXPIRE: event EXPIRE inappropriate in current state SUCCESSFUL",
		},
		{
			name: "TestWorkflowLifecycleExpiration_FromFailed",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateFailed
			}),
			expectErr:  true,
			errMessage: "failed to execute transition EXPIRE: event EXPIRE inappropriate in current state FAILED",
		},
	}

	mgr, db, tenant, _ := SetupWorkflowManager(t)
	r := sqlRepo.NewRepository(db)

	ctx := testutils.CreateCtxWithTenant(tenant)

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Prepare
			err := r.Create(ctx, &tt.workflow)
			assert.NoError(t, err)

			// Act
			lifecycle := workflow.NewLifecycle(&tt.workflow, mgr.Keys, mgr.KeyConfig, mgr.System, r, userID01, 2)
			transitionErr := lifecycle.Expire(ctx)

			// Verify
			// Retrieve workflow from database again to get most up-to-date representation
			wf := &model.Workflow{ID: tt.workflow.ID}
			ok, retrievalErr := r.First(ctx, wf, *repo.NewQuery())
			assert.NoError(t, retrievalErr)

			if tt.expectErr {
				assert.Error(t, transitionErr)
				assert.EqualError(t, transitionErr, tt.errMessage)
			} else {
				assert.NoError(t, transitionErr)
				assert.True(t, ok)
				assert.Equal(t, model.WorkflowStateExpired, wf.State)
			}
		})
	}
}

func TestAvailableBusinessUserTransitions(t *testing.T) {
	wfMutator := testutils.NewMutator(func() model.Workflow {
		return model.Workflow{
			ID:          uuid.New(),
			State:       model.WorkflowStateWaitApproval,
			InitiatorID: userID01,
			Tasks: []model.WorkflowTask{
				{ID: uuid.New(), AssigneeRole: model.AssigneeRoleApprover, UserID: userID02, Approved: sqlNullBoolNull},
				{ID: uuid.New(), AssigneeRole: model.AssigneeRoleApprover, UserID: userID03, Approved: sqlNullBoolNull},
			},
			ArtifactType: model.WorkflowArtifactTypeKey,
			ArtifactID:   artifactID01,
			ActionType:   model.WorkflowActionTypeUpdateState,
			Parameters:   "DISABLED",
		}
	})

	tests := []struct {
		name     string
		workflow model.Workflow
		actorID  string
		expected []workflow.Transition
	}{
		{
			name:     "initiator in wait approval gets revoke",
			workflow: wfMutator(func(wf *model.Workflow) {}),
			actorID:  userID01,
			expected: []workflow.Transition{workflow.TransitionRevoke},
		},
		{
			name: "initiator in wait confirmation gets revoke and confirm",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateWaitConfirmation
			}),
			actorID:  userID01,
			expected: []workflow.Transition{workflow.TransitionRevoke, workflow.TransitionConfirm},
		},
		{
			name: "approver in wait approval gets approve and reject",
			workflow: wfMutator(func(wf *model.Workflow) {
				// ensure actor is an approver and has not voted yet
				wf.Tasks = []model.WorkflowTask{
					{ID: uuid.New(), AssigneeRole: model.AssigneeRoleApprover, UserID: userID02, Approved: sqlNullBoolNull},
				}
			}),
			actorID:  userID02,
			expected: []workflow.Transition{workflow.TransitionApprove, workflow.TransitionReject},
		},
		{
			name:     "non-approver gets empty",
			workflow: wfMutator(func(wf *model.Workflow) {}),
			actorID:  userID04,
			expected: []workflow.Transition{},
		},
		{
			name: "revoked state returns empty",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.State = model.WorkflowStateRevoked
			}),
			actorID:  userID01,
			expected: []workflow.Transition{},
		},
	}

	mgr, db, tenant, _ := SetupWorkflowManager(t)
	r := sqlRepo.NewRepository(db)
	ctx := testutils.CreateCtxWithTenant(tenant)

	// create required key/config entities once
	keyConf := &model.KeyConfiguration{
		ID:         uuid.New(),
		AdminGroup: *testutils.NewGroup(func(_ *model.Group) {}),
		CreatorID:  uuid.NewString(),
	}
	assert.NoError(t, r.Create(ctx, keyConf))
	assert.NoError(t, r.Create(ctx,
		testutils.NewKey(func(k *model.Key) {
			k.ID = artifactID01
			k.KeyConfigurationID = keyConf.ID
		}),
	))

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// prepare
			assert.NoError(t, r.Create(ctx, &tt.workflow))

			// act
			l := workflow.NewLifecycle(&tt.workflow, mgr.Keys, mgr.KeyConfig, mgr.System, r, tt.actorID, 2)
			got := l.AvailableBusinessUserTransitions(ctx)

			// verify
			assert.ElementsMatch(t, tt.expected, got)
		})
	}
}

func TestGetApprovalSummary(t *testing.T) {
	wfMutator := testutils.NewMutator(func() model.Workflow {
		return model.Workflow{
			ID:          uuid.New(),
			State:       model.WorkflowStateWaitApproval,
			InitiatorID: userID01,
			Tasks: []model.WorkflowTask{
				{ID: uuid.New(), AssigneeRole: model.AssigneeRoleApprover, UserID: userID02, Approved: sqlNullBoolNull},
				{ID: uuid.New(), AssigneeRole: model.AssigneeRoleApprover, UserID: userID03, Approved: sqlNullBoolNull},
			},
			ArtifactType: model.WorkflowArtifactTypeKey,
			ArtifactID:   artifactID01,
			ActionType:   model.WorkflowActionTypeUpdateState,
			Parameters:   "DISABLED",
		}
	})

	tests := []struct {
		name                 string
		workflow             model.Workflow
		minimumApproverCount int
		expectedApprovals    int
		expectedRejections   int
		expectedPending      int
		expectedTargetScore  int
	}{
		{
			name:                 "all pending",
			workflow:             wfMutator(func(wf *model.Workflow) {}),
			minimumApproverCount: 2,
			expectedApprovals:    0,
			expectedRejections:   0,
			expectedPending:      2,
			expectedTargetScore:  2,
		},
		{
			name: "one approved one pending",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.Tasks = []model.WorkflowTask{
					{ID: uuid.New(), AssigneeRole: model.AssigneeRoleApprover, UserID: userID02, Approved: sqlNullBoolTrue},
					{ID: uuid.New(), AssigneeRole: model.AssigneeRoleApprover, UserID: userID03, Approved: sqlNullBoolNull},
				}
			}),
			minimumApproverCount: 2,
			expectedApprovals:    1,
			expectedRejections:   0,
			expectedPending:      1,
			expectedTargetScore:  2,
		},
		{
			name: "one approved one rejected",
			workflow: wfMutator(func(wf *model.Workflow) {
				wf.Tasks = []model.WorkflowTask{
					{ID: uuid.New(), AssigneeRole: model.AssigneeRoleApprover, UserID: userID02, Approved: sqlNullBoolTrue},
					{ID: uuid.New(), AssigneeRole: model.AssigneeRoleApprover, UserID: userID03, Approved: sqlNullBoolFalse},
				}
			}),
			minimumApproverCount: 2,
			expectedApprovals:    1,
			expectedRejections:   1,
			expectedPending:      0,
			expectedTargetScore:  2,
		},
		{
			name: "no approvers and custom target",
			workflow: func() model.Workflow {
				wf := wfMutator(func(w *model.Workflow) {
					w.Tasks = []model.WorkflowTask{}
				})
				return wf
			}(),
			minimumApproverCount: 3,
			expectedApprovals:    0,
			expectedRejections:   0,
			expectedPending:      0,
			expectedTargetScore:  3,
		},
	}

	mgr, db, tenant, _ := SetupWorkflowManager(t)
	r := sqlRepo.NewRepository(db)
	ctx := testutils.CreateCtxWithTenant(tenant)

	// create required key/config entities once
	keyConf := &model.KeyConfiguration{
		ID:         uuid.New(),
		AdminGroup: *testutils.NewGroup(func(_ *model.Group) {}),
		CreatorID:  uuid.NewString(),
	}
	assert.NoError(t, r.Create(ctx, keyConf))
	assert.NoError(t, r.Create(ctx,
		testutils.NewKey(func(k *model.Key) {
			k.ID = artifactID01
			k.KeyConfigurationID = keyConf.ID
		}),
	))

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// prepare
			assert.NoError(t, r.Create(ctx, &tt.workflow))

			// act
			l := workflow.NewLifecycle(
				&tt.workflow, mgr.Keys, mgr.KeyConfig, mgr.System, r, userID01, tt.minimumApproverCount)
			got, err := l.GetApprovalSummary(ctx)
			assert.NoError(t, err)

			// verify
			assert.Equal(t, workflow.ApprovalMechanismTargetScore, got.Mechanism)
			assert.Equal(t, tt.expectedApprovals, got.Approvals)
			assert.Equal(t, tt.expectedRejections, got.Rejections)
			assert.Equal(t, tt.expectedPending, got.Pending)
			assert.Equal(t, tt.expectedTargetScore, got.TargetScore)
		})
	}
}

// TestWorkflowEnumValuerRejectsUnknown verifies the workflow enum Valuer
// rejects unknown values at repo write time.
func TestWorkflowEnumValuerRejectsUnknown(t *testing.T) {
	_, db, tenant, _ := SetupWorkflowManager(t)
	r := sqlRepo.NewRepository(db)
	ctx := testutils.CreateCtxWithTenant(tenant)

	tests := []struct {
		name    string
		mutate  func(*model.Workflow)
		wantErr error
	}{
		{
			name:    "unknown state",
			mutate:  func(w *model.Workflow) { w.State = model.WorkflowState("BOGUS") },
			wantErr: model.ErrInvalidWorkflowState,
		},
		{
			name:    "unknown artifact type",
			mutate:  func(w *model.Workflow) { w.ArtifactType = model.WorkflowArtifactType("SOMETHING") },
			wantErr: model.ErrInvalidWorkflowArtifactType,
		},
		{
			name:    "unknown action type",
			mutate:  func(w *model.Workflow) { w.ActionType = model.WorkflowActionType("DOSTUFF") },
			wantErr: model.ErrInvalidWorkflowActionType,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wf := testutils.NewWorkflow(tt.mutate)
			err := r.Create(ctx, wf)
			assert.ErrorIs(t, err, tt.wantErr)
		})
	}
}

// TestKeyEnumValuerRejectsUnknown verifies the KeyState Valuer rejects
// unknown values at repo write time.
func TestKeyEnumValuerRejectsUnknown(t *testing.T) {
	_, db, tenant, _ := SetupWorkflowManager(t)
	r := sqlRepo.NewRepository(db)
	ctx := testutils.CreateCtxWithTenant(tenant)

	keyConf := &model.KeyConfiguration{
		ID:         uuid.New(),
		AdminGroup: *testutils.NewGroup(func(_ *model.Group) {}),
		CreatorID:  uuid.NewString(),
	}
	assert.NoError(t, r.Create(ctx, keyConf))

	key := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConf.ID
		k.State = cmkapi.KeyState("BOGUS")
	})
	err := r.Create(ctx, key)
	assert.ErrorIs(t, err, cmkapi.ErrInvalidKeyState)
}
