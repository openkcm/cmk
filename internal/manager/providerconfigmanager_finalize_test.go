package manager_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/openkcm/plugin-sdk/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/openkcm/cmk/internal/config"
	"github.com/openkcm/cmk/internal/manager"
	"github.com/openkcm/cmk/internal/model"
	"github.com/openkcm/cmk/internal/pluginregistry/service/api/common"
	"github.com/openkcm/cmk/internal/pluginregistry/service/api/keystoremanagement"
	"github.com/openkcm/cmk/internal/repo"
	"github.com/openkcm/cmk/internal/repo/sql"
	"github.com/openkcm/cmk/internal/testutils"
	"github.com/openkcm/cmk/internal/testutils/testplugins"
)

var (
	errStatusRPC   = errors.New("status rpc down")
	errFinalizeRPC = errors.New("finalize rpc down")
	errCreateRPC   = errors.New("create rpc down")
)

type fakeKeystoreManagement struct {
	createStatus    keystoremanagement.KeystoreStatus
	createAccountID string
	createErr       error
	status          keystoremanagement.KeystoreStatus
	statusErr       error
	finalizeStatus  keystoremanagement.KeystoreStatus
	finalizeErr     error
}

func (f *fakeKeystoreManagement) ServiceInfo() api.Info { return nil }

func (f *fakeKeystoreManagement) CreateKeystore(
	context.Context, *keystoremanagement.CreateKeystoreRequest,
) (*keystoremanagement.CreateKeystoreResponse, error) {
	if f.createErr != nil {
		return nil, f.createErr
	}
	return &keystoremanagement.CreateKeystoreResponse{
		Status:    f.createStatus,
		AccountID: f.createAccountID,
	}, nil
}

func (f *fakeKeystoreManagement) DeleteKeystore(
	context.Context, *keystoremanagement.DeleteKeystoreRequest,
) (*keystoremanagement.DeleteKeystoreResponse, error) {
	return &keystoremanagement.DeleteKeystoreResponse{}, nil
}

func (f *fakeKeystoreManagement) GrantTrust(
	context.Context, *keystoremanagement.GrantTrustRequest,
) (*keystoremanagement.GrantTrustResponse, error) {
	return &keystoremanagement.GrantTrustResponse{}, nil
}

func (f *fakeKeystoreManagement) RemoveTrust(
	context.Context, *keystoremanagement.RemoveTrustRequest,
) (*keystoremanagement.RemoveTrustResponse, error) {
	return &keystoremanagement.RemoveTrustResponse{}, nil
}

func (f *fakeKeystoreManagement) RenewKeystore(
	context.Context, *keystoremanagement.RenewKeystoreRequest,
) (*keystoremanagement.RenewKeystoreResponse, error) {
	return &keystoremanagement.RenewKeystoreResponse{}, nil
}

func (f *fakeKeystoreManagement) GetKeystoreStatus(
	context.Context, *keystoremanagement.GetKeystoreStatusRequest,
) (*keystoremanagement.GetKeystoreStatusResponse, error) {
	if f.statusErr != nil {
		return nil, f.statusErr
	}
	return &keystoremanagement.GetKeystoreStatusResponse{Status: f.status}, nil
}

func (f *fakeKeystoreManagement) FinalizeKeystoreSetup(
	context.Context, *keystoremanagement.FinalizeKeystoreSetupRequest,
) (*keystoremanagement.FinalizeKeystoreSetupResponse, error) {
	if f.finalizeErr != nil {
		return nil, f.finalizeErr
	}
	return &keystoremanagement.FinalizeKeystoreSetupResponse{
		Status: f.finalizeStatus,
		RoleManagementConfig: keystoremanagement.ManagementConfig{
			CommonName: "finalized.kms.test",
			AccessData: common.KeystoreConfig{Values: map[string]any{"roleArn": "arn:test"}},
		},
	}, nil
}

func setupFinalizeManager(t *testing.T, fake *fakeKeystoreManagement) (*manager.ProviderConfigManager, repo.Repo, context.Context) {
	t.Helper()

	svcRegistry := testutils.NewTestPlugins(
		testplugins.WithKeystoreManagement(testplugins.Name, fake),
	)
	cfg := &config.Config{}
	db, _, _ := testutils.NewTestDB(t, testutils.TestDBConfig{CreateDatabase: true})
	r := sql.NewRepository(db)
	m := manager.NewProviderConfigManager(
		svcRegistry,
		make(map[manager.ProviderCachedKey]*manager.ProviderConfig),
		manager.NewTenantConfigManager(r, svcRegistry, cfg, manager.NewCertificateManager(t.Context(), r, svcRegistry, cfg), nil, nil),
		manager.NewCertificateManager(t.Context(), r, svcRegistry, cfg),
		manager.NewPool(r),
		r,
	)
	return m, r, t.Context()
}

func seedPending(t *testing.T, pool *manager.Pool, ctx context.Context) *model.Keystore {
	t.Helper()
	ks := testutils.NewKeystore(func(kc *model.Keystore) {
		kc.Status = model.KeystoreStatusPending
		kc.Provider = testplugins.Name
		kc.AccountID = "acc-1"
		kc.Values = json.RawMessage(`{"region":"eu-1"}`)
		kc.Config = nil
	})
	_, err := pool.Add(ctx, ks)
	require.NoError(t, err)
	return ks
}

func TestFinalizeKeystorePool_ActivePromotesToReady(t *testing.T) {
	fake := &fakeKeystoreManagement{
		status:         keystoremanagement.KeystoreStatusActive,
		finalizeStatus: keystoremanagement.KeystoreStatusActive,
	}
	m, r, ctx := setupFinalizeManager(t, fake)
	pool := manager.NewPool(r)
	ks := seedPending(t, pool, ctx)

	err := m.FinalizeKeystorePool(ctx, time.Hour)
	assert.NoError(t, err)

	popped, err := pool.Pop(ctx)
	assert.NoError(t, err)
	assert.Equal(t, ks.ID, popped.ID)
	assert.Contains(t, string(popped.Config), "finalized.kms.test")
}

func TestFinalizeKeystorePool_FailedMarksFailed(t *testing.T) {
	fake := &fakeKeystoreManagement{status: keystoremanagement.KeystoreStatusFailed}
	m, r, ctx := setupFinalizeManager(t, fake)
	pool := manager.NewPool(r)
	seedPending(t, pool, ctx)

	err := m.FinalizeKeystorePool(ctx, time.Hour)
	assert.NoError(t, err)

	_, err = pool.Pop(ctx)
	assert.ErrorIs(t, err, manager.ErrPoolIsDrained)
}

func TestFinalizeKeystorePool_TimeoutMarksFailed(t *testing.T) {
	fake := &fakeKeystoreManagement{status: keystoremanagement.KeystoreStatusPending}
	m, r, ctx := setupFinalizeManager(t, fake)
	pool := manager.NewPool(r)
	seedPending(t, pool, ctx)

	// A tiny positive timeout the just-inserted row is already past.
	time.Sleep(2 * time.Millisecond)
	err := m.FinalizeKeystorePool(ctx, time.Millisecond)
	assert.NoError(t, err)

	_, err = pool.Pop(ctx)
	assert.ErrorIs(t, err, manager.ErrPoolIsDrained)
}

func TestFinalizeKeystorePool_StillPendingKeepsPending(t *testing.T) {
	fake := &fakeKeystoreManagement{status: keystoremanagement.KeystoreStatusPending}
	m, r, ctx := setupFinalizeManager(t, fake)
	pool := manager.NewPool(r)
	seedPending(t, pool, ctx)

	err := m.FinalizeKeystorePool(ctx, time.Hour)
	assert.NoError(t, err)

	// Still pending: not poppable, but not failed either.
	_, err = pool.Pop(ctx)
	assert.ErrorIs(t, err, manager.ErrPoolIsDrained)
	pending, err := pool.ListPending(ctx)
	assert.NoError(t, err)
	assert.Len(t, pending, 1)
}

func TestFinalizeKeystorePool_FinalizeReturnsFailed(t *testing.T) {
	fake := &fakeKeystoreManagement{
		status:         keystoremanagement.KeystoreStatusActive,
		finalizeStatus: keystoremanagement.KeystoreStatusFailed,
	}
	m, r, ctx := setupFinalizeManager(t, fake)
	pool := manager.NewPool(r)
	seedPending(t, pool, ctx)

	err := m.FinalizeKeystorePool(ctx, time.Hour)
	assert.NoError(t, err)

	_, err = pool.Pop(ctx)
	assert.ErrorIs(t, err, manager.ErrPoolIsDrained)
	pending, err := pool.ListPending(ctx)
	assert.NoError(t, err)
	assert.Empty(t, pending, "a finalize-failed keystore is marked FAILED, not left pending")
}

func TestFinalizeKeystorePool_StatusErrorKeepsPending(t *testing.T) {
	fake := &fakeKeystoreManagement{statusErr: errStatusRPC}
	m, r, ctx := setupFinalizeManager(t, fake)
	pool := manager.NewPool(r)
	seedPending(t, pool, ctx)

	// A per-entry RPC error is logged and swallowed; the row stays pending for retry.
	err := m.FinalizeKeystorePool(ctx, time.Hour)
	assert.NoError(t, err)
	pending, err := pool.ListPending(ctx)
	assert.NoError(t, err)
	assert.Len(t, pending, 1)
}

func TestFinalizeKeystorePool_FinalizeErrorKeepsPending(t *testing.T) {
	fake := &fakeKeystoreManagement{
		status:      keystoremanagement.KeystoreStatusActive,
		finalizeErr: errFinalizeRPC,
	}
	m, r, ctx := setupFinalizeManager(t, fake)
	pool := manager.NewPool(r)
	seedPending(t, pool, ctx)

	err := m.FinalizeKeystorePool(ctx, time.Hour)
	assert.NoError(t, err)
	pending, err := pool.ListPending(ctx)
	assert.NoError(t, err)
	assert.Len(t, pending, 1)
}

func TestFinalizeKeystorePool_UnknownProviderKeepsPending(t *testing.T) {
	fake := &fakeKeystoreManagement{status: keystoremanagement.KeystoreStatusActive}
	m, r, ctx := setupFinalizeManager(t, fake)
	pool := manager.NewPool(r)

	// A pending row whose provider has no registered plugin: client resolution fails,
	// the error is logged and swallowed, and the row stays pending.
	ks := testutils.NewKeystore(func(kc *model.Keystore) {
		kc.Status = model.KeystoreStatusPending
		kc.Provider = "UNKNOWN"
		kc.AccountID = "acc-x"
		kc.Config = nil
	})
	_, err := pool.Add(ctx, ks)
	require.NoError(t, err)

	err = m.FinalizeKeystorePool(ctx, time.Hour)
	assert.NoError(t, err)
	pending, err := pool.ListPending(ctx)
	assert.NoError(t, err)
	assert.Len(t, pending, 1)
}

func TestFillKeystorePool_CreateErrorNotPooled(t *testing.T) {
	fake := &fakeKeystoreManagement{createErr: errCreateRPC}
	m, r, ctx := setupFinalizeManager(t, fake)
	pool := manager.NewPool(r)

	err := m.FillKeystorePool(ctx, 1)
	assert.Error(t, err)

	count, err := pool.Count(ctx)
	assert.NoError(t, err)
	assert.Equal(t, 0, count)
}

func TestFillKeystorePool_PendingInsertsPendingRow(t *testing.T) {
	fake := &fakeKeystoreManagement{
		createStatus:    keystoremanagement.KeystoreStatusPending,
		createAccountID: "acc-new",
	}
	m, r, ctx := setupFinalizeManager(t, fake)
	pool := manager.NewPool(r)

	err := m.FillKeystorePool(ctx, 1)
	assert.NoError(t, err)

	// A pending row occupies a slot but is not poppable.
	pending, err := pool.ListPending(ctx)
	assert.NoError(t, err)
	require.Len(t, pending, 1)
	assert.Equal(t, "acc-new", pending[0].AccountID)
	_, err = pool.Pop(ctx)
	assert.ErrorIs(t, err, manager.ErrPoolIsDrained)
}

func TestFillKeystorePool_FailedCreateNotPooled(t *testing.T) {
	fake := &fakeKeystoreManagement{createStatus: keystoremanagement.KeystoreStatusFailed}
	m, r, ctx := setupFinalizeManager(t, fake)
	pool := manager.NewPool(r)

	err := m.FillKeystorePool(ctx, 1)
	assert.Error(t, err)

	count, err := pool.Count(ctx)
	assert.NoError(t, err)
	assert.Equal(t, 0, count)
}
