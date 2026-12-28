package tasks

import (
	"context"
	"time"

	"github.com/hibiken/asynq"

	"github.com/openkcm/cmk/internal/async"
	"github.com/openkcm/cmk/internal/config"
	"github.com/openkcm/cmk/internal/constants"
	"github.com/openkcm/cmk/internal/log"
	"github.com/openkcm/cmk/internal/repo"
)

type KeystorePoolFiller interface {
	FillKeystorePool(ctx context.Context, size int) error
	FinalizeKeystorePool(ctx context.Context, timeout time.Duration) error
}

type keystorePoolFiller struct {
	updater         KeystorePoolFiller
	size            int
	finalizeTimeout time.Duration
	repo            repo.Repo
}

func NewKeystorePoolFiller(
	updater KeystorePoolFiller,
	repo repo.Repo,
	poolConfig config.KeystorePool,
) async.TaskHandler {
	return &keystorePoolFiller{
		updater:         updater,
		repo:            repo,
		size:            poolConfig.Size,
		finalizeTimeout: poolConfig.FinalizeTimeout,
	}
}

func (k *keystorePoolFiller) ProcessTask(ctx context.Context, _ *asynq.Task) error {
	log.Info(ctx, "Starting Keystore Pool Filler Task")

	// Promote ready pending keystores before filling so the fill count reflects them.
	if err := k.updater.FinalizeKeystorePool(ctx, k.finalizeTimeout); err != nil {
		log.Error(ctx, "failed to finalize pending keystores", err)
	}

	if err := k.updater.FillKeystorePool(ctx, k.size); err != nil {
		log.Error(ctx, "failed to fill keystore pool", err)
		return err
	}

	log.Info(ctx, "Keystore Pool successfully filled")

	return nil
}

func (k *keystorePoolFiller) TaskType() string {
	return config.TypeKeystorePool
}

func (k *keystorePoolFiller) Role() constants.InternalRole {
	return constants.InternalTaskKeystorePoolRole
}
