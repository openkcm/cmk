package manager

import (
	"context"

	"github.com/google/uuid"

	"github.com/openkcm/cmk/internal/errs"
	"github.com/openkcm/cmk/internal/model"
	"github.com/openkcm/cmk/internal/repo"
)

// Label is the backward-compatible interface for managing labels on keys.
// Consumers call GetKeyLabels/CreateOrUpdateLabel/DeleteLabel with KeyLabel models;
// this adapter converts between KeyLabel and ResourceLabel transparently.
type Label interface {
	GetKeyLabels(
		ctx context.Context,
		keyID uuid.UUID,
		pagination repo.Pagination,
	) ([]*model.KeyLabel, int, error)
	CreateOrUpdateLabel(
		ctx context.Context,
		keyID uuid.UUID,
		labels []*model.KeyLabel,
	) error
	DeleteLabel(
		ctx context.Context,
		keyID uuid.UUID,
		labelName string,
	) (bool, error)
}

// LabelManager implements Label by delegating to ResourceLabelManager while
// maintaining backward compatibility with the []*model.KeyLabel API surface.
// It retains a direct repo.Repo reference only to validate key existence — all
// actual label persistence is handled by resourceLabels.
type LabelManager struct {
	repository     repo.Repo
	resourceLabels ResourceLabels
}

// NewLabelManager returns a LabelManager backed by the given ResourceLabels implementation.
func NewLabelManager(repository repo.Repo, resourceLabels ResourceLabels) *LabelManager {
	return &LabelManager{
		repository:     repository,
		resourceLabels: resourceLabels,
	}
}

// GetKeyLabels returns all labels for a key (excluding system tags), with pagination.
func (m *LabelManager) GetKeyLabels(
	ctx context.Context,
	keyID uuid.UUID,
	pagination repo.Pagination,
) ([]*model.KeyLabel, int, error) {
	// Validate the key exists before returning an empty slice.
	if _, err := m.repository.First(ctx, &model.Key{ID: keyID}, *repo.NewQuery()); err != nil {
		return nil, 0, errs.Wrap(ErrGettingKeyByID, err)
	}

	resourceLabels, count, err := m.resourceLabels.GetLabels(
		ctx,
		model.ResourceTypeKey,
		keyID,
		pagination,
	)
	if err != nil {
		return nil, 0, err
	}

	keyLabels := make([]*model.KeyLabel, 0, len(resourceLabels))
	for _, rl := range resourceLabels {
		keyLabels = append(keyLabels, resourceLabelToKeyLabel(rl))
	}

	return keyLabels, count, nil
}

// CreateOrUpdateLabel creates or updates a batch of labels for a key.
func (m *LabelManager) CreateOrUpdateLabel(
	ctx context.Context,
	keyID uuid.UUID,
	labels []*model.KeyLabel,
) error {
	ck := repo.NewCompositeKey().Where(repo.IDField, keyID)
	q := repo.NewQuery().Where(repo.NewCompositeKeyGroup(ck))
	if _, err := m.repository.First(ctx, &model.Key{ID: keyID}, *q); err != nil {
		return errs.Wrap(ErrGettingKeyByID, err)
	}

	resourceLabels := make([]*model.ResourceLabel, 0, len(labels))
	for _, kl := range labels {
		resourceLabels = append(resourceLabels, keyLabelToResourceLabel(keyID, kl))
	}

	return m.resourceLabels.CreateOrUpdateLabels(ctx, model.ResourceTypeKey, keyID, resourceLabels)
}

// DeleteLabel removes the label identified by labelName (the label key) from a key.
func (m *LabelManager) DeleteLabel(
	ctx context.Context,
	keyID uuid.UUID,
	labelName string,
) (bool, error) {
	if labelName == "" {
		return false, ErrEmptyInputLabelDB
	}

	if _, err := m.repository.First(ctx, &model.Key{ID: keyID}, *repo.NewQuery()); err != nil {
		return false, errs.Wrap(ErrGettingKeyByID, err)
	}

	return m.resourceLabels.DeleteLabel(ctx, model.ResourceTypeKey, keyID, labelName)
}

func keyLabelToResourceLabel(keyID uuid.UUID, kl *model.KeyLabel) *model.ResourceLabel {
	return &model.ResourceLabel{
		ID:           kl.ID,
		ResourceType: model.ResourceTypeKey,
		ResourceID:   keyID,
		Key:          kl.Key,
		Value:        kl.Value,
	}
}

func resourceLabelToKeyLabel(rl *model.ResourceLabel) *model.KeyLabel {
	return &model.KeyLabel{
		ID:         rl.ID,
		Key:        rl.Key,
		Value:      rl.Value,
		ResourceID: rl.ResourceID,
		CreatedAt:  rl.CreatedAt,
		UpdatedAt:  rl.UpdatedAt,
	}
}
