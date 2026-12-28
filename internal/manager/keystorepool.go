package manager

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/google/uuid"

	"github.com/openkcm/cmk/internal/errs"
	"github.com/openkcm/cmk/internal/model"
	"github.com/openkcm/cmk/internal/repo"
)

// Pool stores available configurations.
type Pool struct {
	repo repo.Repo
}

// NewPool creates a new instance of Pool.
func NewPool(repo repo.Repo) *Pool {
	return &Pool{
		repo: repo,
	}
}

func (c *Pool) Count(ctx context.Context) (int, error) {
	ck := repo.NewCompositeKey().Where(repo.StatusField, model.KeystoreStatusFailed, repo.NotEq)
	count, err := c.repo.Count(ctx, &model.Keystore{}, *repo.NewQuery().Where(repo.NewCompositeKeyGroup(ck)))
	if err != nil {
		return 0, err
	}

	return count, nil
}

// Add `KeystoreConfiguration` to the pool.
func (c *Pool) Add(ctx context.Context, ks *model.Keystore) (*model.Keystore, error) {
	err := c.repo.Create(ctx, ks)
	if err != nil {
		return nil, errs.Wrap(ErrCouldNotSaveConfiguration, err)
	}

	return ks, nil
}

// ListPending returns all keystores still awaiting activation.
func (c *Pool) ListPending(ctx context.Context) ([]model.Keystore, error) {
	var rows []model.Keystore
	ck := repo.NewCompositeKey().Where(repo.StatusField, model.KeystoreStatusPending)
	err := c.repo.List(ctx, &model.Keystore{}, &rows, *repo.NewQuery().Where(repo.NewCompositeKeyGroup(ck)))
	if err != nil {
		return nil, err
	}

	return rows, nil
}

// MarkReady finalizes a pending keystore with its config so it can be popped.
func (c *Pool) MarkReady(ctx context.Context, id uuid.UUID, config json.RawMessage) error {
	_, err := c.repo.Patch(ctx, &model.Keystore{
		ID:     id,
		Status: model.KeystoreStatusReady,
		Config: config,
	}, *repo.NewQuery())

	return err
}

// MarkFailed flags a pending keystore that could not be activated.
func (c *Pool) MarkFailed(ctx context.Context, id uuid.UUID) error {
	_, err := c.repo.Patch(ctx, &model.Keystore{
		ID:     id,
		Status: model.KeystoreStatusFailed,
	}, *repo.NewQuery())

	return err
}

// Pop removes one ready `KeystoreConfiguration` from the pool and returns it.
// It locks the row with DB lock, validates it, then deletes it in a Tx.
func (c *Pool) Pop(ctx context.Context) (*model.Keystore, error) {
	ks := &model.Keystore{}

	err := c.repo.Transaction(ctx, func(ctx context.Context) error {
		ck := repo.NewCompositeKey().Where(repo.StatusField, model.KeystoreStatusReady)
		found, err := c.repo.First(ctx, ks, *repo.NewQuery().
			Where(repo.NewCompositeKeyGroup(ck)).
			Order(repo.OrderField{Field: repo.CreatedField, Direction: repo.Desc}).
			WithLock(repo.LockForUpdateSkipLocked),
		)
		if err != nil {
			if errors.Is(err, repo.ErrNotFound) {
				return ErrPoolIsDrained
			}
			return err
		}
		if !found {
			return ErrPoolIsDrained
		}

		if err := validateKeystore(ks); err != nil {
			return err
		}

		deleted, err := c.repo.Delete(ctx, ks, *repo.NewQuery())
		if err != nil {
			return err
		}
		if !deleted {
			return ErrPoolIsDrained
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return ks, nil
}

// validateKeystore checks whether a keystore entry is suitable for use.
func validateKeystore(_ *model.Keystore) error {
	// No checks needed for now.
	// Extend this function to add validation logic as the keystore schema evolves.
	return nil
}
