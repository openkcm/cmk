package model

import (
	"context"

	"github.com/google/uuid"

	"github.com/openkcm/cmk/internal/authz"
)

// ResourceType identifies the kind of resource that a label is attached to.
type ResourceType string

const (
	// ResourceTypeKey represents labels attached to cryptographic keys.
	ResourceTypeKey ResourceType = "KEY"
	// ResourceTypeKeyConfig represents labels (and tags) attached to key configurations.
	ResourceTypeKeyConfig ResourceType = "KEY_CONFIG"
)

// SystemTagKey is the reserved label key used to store tags.
// Tags are stored as ordinary ResourceLabel rows, distinguished only by this key.
// A key configuration may have many rows with Key==SystemTagKey (one per tag value).
const SystemTagKey = "system.tag"

// ResourceLabel stores user-defined labels and system tags for a resource.
type ResourceLabel struct {
	AutoTimeModel

	ID           uuid.UUID    `gorm:"type:uuid;primaryKey"`
	ResourceType ResourceType `gorm:"type:varchar(50);not null"`
	ResourceID   uuid.UUID    `gorm:"type:uuid;not null"`
	Key          string       `gorm:"type:varchar(255);not null"`
	Value        string       `gorm:"type:varchar(255);not null"`
}

// TableResourceType return the authz resource type
func (m ResourceLabel) TableResourceType() authz.RepoResourceType {
	return authz.RepoResourceTypeResourceLabel
}

func (m ResourceLabel) TableName() string {
	return string(m.TableResourceType())
}

func (ResourceLabel) IsSharedModel() bool { return false }

func (m ResourceLabel) CheckAuthz(
	ctx context.Context,
	authzHandler *authz.Handler[authz.RepoResourceType, authz.RepoAction],
	action authz.RepoAction,
) (bool, error) {
	return authz.CheckAuthz(ctx, authzHandler, m.TableResourceType(), action)
}
