package tasks_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/hibiken/asynq"
	"github.com/stretchr/testify/assert"

	"github.com/openkcm/cmk/internal/async"
	tasks "github.com/openkcm/cmk/internal/async/tasks/tenant"
	"github.com/openkcm/cmk/internal/config"
	"github.com/openkcm/cmk/internal/constants"
	"github.com/openkcm/cmk/internal/repo"
	"github.com/openkcm/cmk/internal/testutils"
)

var errMockRenewKeystore = errors.New("renew boom")

type keystoreRenewerMock struct {
	err error
}

func (m *keystoreRenewerMock) RenewKeystoreLease(context.Context) error {
	return m.err
}

func TestKeystoreRenew(t *testing.T) {
	task := asynq.NewTask(config.TypeKeystoreRenew, nil)

	t.Run("exposes the task type, role, fan-out and tenant query", func(t *testing.T) {
		applied := false
		renew := tasks.NewKeystoreRenew(&keystoreRenewerMock{}, nil,
			func(async.TenantTaskHandler) { applied = true })
		assert.True(t, applied, "task options must be applied")
		assert.Equal(t, config.TypeKeystoreRenew, renew.TaskType())
		assert.Equal(t, constants.InternalTaskKeystoreRenewRole, renew.Role())
		assert.NotNil(t, renew.FanOutFunc())
		assert.Equal(t, repo.NewQuery(), renew.TenantQuery())
	})

	t.Run("processes without error", func(t *testing.T) {
		logger, buf := testutils.NewLogBuffer()
		slog.SetDefault(logger)

		renew := tasks.NewKeystoreRenew(&keystoreRenewerMock{}, nil)
		assert.NoError(t, renew.ProcessTask(t.Context(), task))
		assert.NotContains(t, strings.ToLower(buf.String()), "error")
	})

	t.Run("logs and swallows a per-tenant renewal error", func(t *testing.T) {
		logger, buf := testutils.NewLogBuffer()
		slog.SetDefault(logger)

		renew := tasks.NewKeystoreRenew(&keystoreRenewerMock{err: errMockRenewKeystore}, nil)
		assert.NoError(t, renew.ProcessTask(t.Context(), task))
		assert.Contains(t, buf.String(), "Error during keystore renewal batch processing")
		assert.Contains(t, buf.String(), "renew boom")
	})
}
