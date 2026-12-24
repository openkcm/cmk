package manager

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/openkcm/cmk/internal/errs"
	"github.com/openkcm/cmk/internal/model"
	"github.com/openkcm/cmk/internal/repo"
)

// ResourceLabels manages user-defined labels and system tags for any resource type.
type ResourceLabels interface {
	GetLabels(
		ctx context.Context,
		resourceType model.ResourceType,
		resourceID uuid.UUID,
		pagination repo.Pagination,
	) ([]*model.ResourceLabel, int, error)
	CreateOrUpdateLabels(
		ctx context.Context,
		resourceType model.ResourceType,
		resourceID uuid.UUID,
		labels []*model.ResourceLabel,
	) error
	DeleteLabel(ctx context.Context, resourceType model.ResourceType, resourceID uuid.UUID, labelKey string) (bool, error)

	GetTags(ctx context.Context, resourceType model.ResourceType, resourceID uuid.UUID) ([]string, error)
	SetTags(ctx context.Context, resourceType model.ResourceType, resourceID uuid.UUID, tags []string) error
	DeleteTags(ctx context.Context, resourceType model.ResourceType, resourceID uuid.UUID) error

	DeleteAllLabels(ctx context.Context, resourceType model.ResourceType, resourceID uuid.UUID) error
}

// ResourceLabelManager is the concrete implementation of ResourceLabels.
type ResourceLabelManager struct {
	r repo.Repo
}

// NewResourceLabelManager returns a ResourceLabelManager backed by the given Repo.
func NewResourceLabelManager(r repo.Repo) *ResourceLabelManager {
	return &ResourceLabelManager{r: r}
}

// GetLabels retrieves all user-defined labels (key ≠ "system.tag") for a resource.
func (m *ResourceLabelManager) GetLabels(
	ctx context.Context,
	resourceType model.ResourceType,
	resourceID uuid.UUID,
	pagination repo.Pagination,
) ([]*model.ResourceLabel, int, error) {
	ck := repo.NewCompositeKey().
		Where(repo.ResourceTypeField, resourceType).
		Where(repo.ResourceIDField, resourceID).
		Where(repo.KeyField, model.SystemTagKey, repo.NotEq)

	query := repo.NewQuery().Where(repo.NewCompositeKeyGroup(ck))

	labels, count, err := repo.ListAndCount(ctx, m.r, pagination, model.ResourceLabel{}, query)
	if err != nil {
		return nil, 0, errs.Wrap(ErrQueryLabelList, err)
	}

	return labels, count, nil
}

// CreateOrUpdateLabels upserts a batch of labels for a resource.
func (m *ResourceLabelManager) CreateOrUpdateLabels(
	ctx context.Context,
	resourceType model.ResourceType,
	resourceID uuid.UUID,
	labels []*model.ResourceLabel,
) error {
	if len(labels) == 0 {
		return nil
	}

	for _, l := range labels {
		if l.Key == "" {
			return ErrEmptyInputLabelDB
		}

		if l.Key == model.SystemTagKey {
			return ErrSystemTagKeyForbidden
		}
	}

	return m.r.Transaction(ctx, func(ctx context.Context) error {
		for _, label := range labels {
			label.ResourceType = resourceType
			label.ResourceID = resourceID

			if err := m.upsertLabel(ctx, label); err != nil {
				return err
			}
		}

		return nil
	})
}

// DeleteLabel removes the label with the given key from the resource.
func (m *ResourceLabelManager) DeleteLabel(
	ctx context.Context,
	resourceType model.ResourceType,
	resourceID uuid.UUID,
	labelKey string,
) (bool, error) {
	ck := repo.NewCompositeKey().
		Where(repo.ResourceTypeField, resourceType).
		Where(repo.ResourceIDField, resourceID).
		Where(repo.KeyField, labelKey)

	deleted, err := m.r.Delete(ctx, &model.ResourceLabel{}, *repo.NewQuery().Where(repo.NewCompositeKeyGroup(ck)))
	if err != nil {
		return false, errs.Wrap(ErrDeleteLabelDB, err)
	}

	return deleted, nil
}

// GetTags returns all tag values (rows with key == "system.tag") for a resource.
func (m *ResourceLabelManager) GetTags(
	ctx context.Context,
	resourceType model.ResourceType,
	resourceID uuid.UUID,
) ([]string, error) {
	ck := repo.NewCompositeKey().
		Where(repo.ResourceTypeField, resourceType).
		Where(repo.ResourceIDField, resourceID).
		Where(repo.KeyField, model.SystemTagKey)

	var labels []*model.ResourceLabel

	query := repo.NewQuery().Where(repo.NewCompositeKeyGroup(ck))
	if err := m.r.List(ctx, &model.ResourceLabel{}, &labels, *query); err != nil {
		return nil, errs.Wrap(ErrGetTags, err)
	}

	values := make([]string, 0, len(labels))
	for _, l := range labels {
		values = append(values, l.Value)
	}

	return values, nil
}

// SetTags replaces all tags for a resource in a single transaction.
func (m *ResourceLabelManager) SetTags(
	ctx context.Context,
	resourceType model.ResourceType,
	resourceID uuid.UUID,
	tags []string,
) error {
	// Backward-compatible shortcut: single empty string → full delete.
	if len(tags) == 1 && tags[0] == "" {
		return m.DeleteTags(ctx, resourceType, resourceID)
	}

	return m.r.Transaction(ctx, func(ctx context.Context) error {
		if err := m.DeleteTags(ctx, resourceType, resourceID); err != nil {
			return err
		}

		for _, tag := range tags {
			if tag == "" {
				continue
			}

			label := &model.ResourceLabel{
				ID:           uuid.New(),
				ResourceType: resourceType,
				ResourceID:   resourceID,
				Key:          model.SystemTagKey,
				Value:        tag,
			}

			if err := m.r.Create(ctx, label); err != nil {
				return errs.Wrap(ErrCreateTag, err)
			}
		}

		return nil
	})
}

// DeleteTags removes all tags (rows with key == "system.tag") for a resource.
func (m *ResourceLabelManager) DeleteTags(
	ctx context.Context,
	resourceType model.ResourceType,
	resourceID uuid.UUID,
) error {
	ck := repo.NewCompositeKey().
		Where(repo.ResourceTypeField, resourceType).
		Where(repo.ResourceIDField, resourceID).
		Where(repo.KeyField, model.SystemTagKey)

	_, err := m.r.Delete(ctx, &model.ResourceLabel{}, *repo.NewQuery().Where(repo.NewCompositeKeyGroup(ck)))
	if err != nil {
		return errs.Wrap(ErrDeletingTags, err)
	}

	return nil
}

// DeleteAllLabels removes every label and tag row for the given resource.
// This is the cascade-delete substitute; resource_labels carries no FK to avoid
// coupling the table to a single parent resource type.
func (m *ResourceLabelManager) DeleteAllLabels(
	ctx context.Context,
	resourceType model.ResourceType,
	resourceID uuid.UUID,
) error {
	ck := repo.NewCompositeKey().
		Where(repo.ResourceTypeField, resourceType).
		Where(repo.ResourceIDField, resourceID)

	_, err := m.r.Delete(ctx, &model.ResourceLabel{}, *repo.NewQuery().Where(repo.NewCompositeKeyGroup(ck)))
	if err != nil {
		return errs.Wrap(ErrDeleteLabelDB, err)
	}

	return nil
}

// upsertLabel inserts a new label or updates the value of an existing one with the
// same (ResourceType, ResourceID, Key).
func (m *ResourceLabelManager) upsertLabel(ctx context.Context, label *model.ResourceLabel) error {
	// Caller guarantees key != SystemTagKey (checked in CreateOrUpdateLabels), but
	// defend in depth.
	if label.Key == model.SystemTagKey {
		return ErrSystemTagKeyForbidden
	}

	existing, found, err := m.findLabelByKey(ctx, label.ResourceType, label.ResourceID, label.Key)
	if err != nil {
		return errs.Wrap(ErrFetchLabel, err)
	}

	if found {
		if existing.Value == label.Value {
			return nil // already up-to-date, skip the round-trip
		}

		existing.Value = label.Value
		if _, err := m.r.Patch(ctx, existing, *repo.NewQuery().UpdateAll(true)); err != nil {
			return errs.Wrap(ErrUpdateLabelDB, err)
		}

		return nil
	}

	label.ID = uuid.New()

	if err := m.r.Create(ctx, label); err != nil {
		return errs.Wrap(ErrInsertLabel, err)
	}

	return nil
}

// findLabelByKey returns the first label matching (type, id, key), or (nil, false, nil)
// when no such row exists.
func (m *ResourceLabelManager) findLabelByKey(
	ctx context.Context,
	resourceType model.ResourceType,
	resourceID uuid.UUID,
	key string,
) (*model.ResourceLabel, bool, error) {
	ck := repo.NewCompositeKey().
		Where(repo.ResourceTypeField, resourceType).
		Where(repo.ResourceIDField, resourceID).
		Where(repo.KeyField, key)

	existing := &model.ResourceLabel{}
	found, err := m.r.First(ctx, existing, *repo.NewQuery().Where(repo.NewCompositeKeyGroup(ck)))

	if err != nil && !errors.Is(err, repo.ErrNotFound) {
		return nil, false, err
	}

	return existing, found, nil
}
