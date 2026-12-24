package manager

import (
	"context"

	"github.com/google/uuid"

	"github.com/openkcm/cmk/internal/model"
)

// Tags is the backward-compatible interface for managing tags on key configurations.
// Consumers call SetTags/GetTags/DeleteTags without knowing about ResourceType; this
// adapter always passes model.ResourceTypeKeyConfig to the underlying ResourceLabelManager.
type Tags interface {
	SetTags(ctx context.Context, itemID uuid.UUID, values []string) error
	GetTags(ctx context.Context, itemID uuid.UUID) ([]string, error)
	DeleteTags(ctx context.Context, itemID uuid.UUID) error
}

// TagManager is a thin adapter that fulfils the Tags interface by delegating to
// ResourceLabelManager.  It fixes the resource type to KEY_CONFIG so callers never
// need to supply a ResourceType.
type TagManager struct {
	resourceLabels ResourceLabels
}

// NewTagManager returns a TagManager backed by the given ResourceLabels implementation.
func NewTagManager(resourceLabels ResourceLabels) *TagManager {
	return &TagManager{resourceLabels: resourceLabels}
}

// SetTags replaces all tags for a key configuration.
func (m *TagManager) SetTags(ctx context.Context, itemID uuid.UUID, values []string) error {
	return m.resourceLabels.SetTags(ctx, model.ResourceTypeKeyConfig, itemID, values)
}

// GetTags retrieves all tag values for a key configuration.
func (m *TagManager) GetTags(ctx context.Context, itemID uuid.UUID) ([]string, error) {
	return m.resourceLabels.GetTags(ctx, model.ResourceTypeKeyConfig, itemID)
}

// DeleteTags removes all tags for a key configuration.
func (m *TagManager) DeleteTags(ctx context.Context, itemID uuid.UUID) error {
	return m.resourceLabels.DeleteTags(ctx, model.ResourceTypeKeyConfig, itemID)
}
