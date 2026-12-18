package tasks

import (
	"context"

	"github.com/hibiken/asynq"

	"github.com/openkcm/cmk/internal/async"
	"github.com/openkcm/cmk/internal/config"
	"github.com/openkcm/cmk/internal/constants"
	"github.com/openkcm/cmk/internal/log"
	"github.com/openkcm/cmk/internal/repo"
)

type KeystoreRenewer interface {
	RenewKeystoreLease(ctx context.Context) error
}

type KeystoreRenew struct {
	renewer KeystoreRenewer
	repo    repo.Repo
}

func NewKeystoreRenew(
	renewer KeystoreRenewer,
	repo repo.Repo,
	opts ...async.TaskOption,
) async.TenantTaskHandler {
	h := &KeystoreRenew{
		renewer: renewer,
		repo:    repo,
	}

	for _, o := range opts {
		o(h)
	}

	return h
}

func (h *KeystoreRenew) ProcessTask(ctx context.Context, _ *asynq.Task) error {
	err := h.renewer.RenewKeystoreLease(ctx)
	if err != nil {
		// Log and return nil: a returned error is retried by the batch processor,
		// but one tenant's failure must not abort the whole run.
		log.Error(ctx, "Error during keystore renewal batch processing", err)
	}
	return nil
}

func (h *KeystoreRenew) TaskType() string {
	return config.TypeKeystoreRenew
}

func (h *KeystoreRenew) Role() constants.InternalRole {
	return constants.InternalTaskKeystoreRenewRole
}

func (h *KeystoreRenew) FanOutFunc() async.FanOutFunc {
	return async.TenantFanOut
}

func (h *KeystoreRenew) TenantQuery() *repo.Query {
	return repo.NewQuery()
}
