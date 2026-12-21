package manager

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/openkcm/cmk/internal/auditor"
	"github.com/openkcm/cmk/internal/config"
	"github.com/openkcm/cmk/internal/errs"
	"github.com/openkcm/cmk/internal/model"
	serviceapi "github.com/openkcm/cmk/internal/pluginregistry/service/api"
	"github.com/openkcm/cmk/internal/pluginregistry/service/api/keymanagement"
	"github.com/openkcm/cmk/internal/repo"
)

type KeyVersion interface {
	GetKeyVersions(ctx context.Context, keyID uuid.UUID, pagination repo.Pagination) ([]*model.KeyVersion, int, error)
	GetLatestVersion(ctx context.Context, keyID uuid.UUID) (*model.KeyVersion, error)
	CreateVersion(
		ctx context.Context,
		keyID uuid.UUID, nativeID string, rotationTime *time.Time) (*model.KeyVersion, error)
}

type KeyVersionManager struct {
	ProviderConfigManager

	cmkAuditor      *auditor.Auditor
	landscapeConfig *config.Landscape
}

func NewKeyVersionManager(
	repo repo.Repo,
	svcRegistry serviceapi.Registry,
	tenantConfigs *TenantConfigManager,
	certManager *CertificateManager,
	cmkAuditor *auditor.Auditor,
	landscapeConfig *config.Landscape,
) *KeyVersionManager {
	return &KeyVersionManager{
		ProviderConfigManager: *NewProviderConfigManager(
			svcRegistry,
			make(map[ProviderCachedKey]*ProviderConfig),
			tenantConfigs,
			certManager,
			nil,
			repo,
		),
		cmkAuditor:      cmkAuditor,
		landscapeConfig: landscapeConfig,
	}
}

func (kvm *KeyVersionManager) GetKeyVersions(
	ctx context.Context,
	keyID uuid.UUID,
	pagination repo.Pagination,
) ([]*model.KeyVersion, int, error) {
	ck := repo.NewCompositeKey().
		Where(fmt.Sprintf("%s_%s", repo.KeyField, repo.IDField), keyID)

	return repo.ListAndCount(
		ctx,
		kvm.repo,
		pagination,
		model.KeyVersion{},
		repo.NewQuery().
			Where(repo.NewCompositeKeyGroup(ck)).
			Order(repo.OrderField{Field: repo.RotatedField, Direction: repo.Desc}).
			Order(repo.OrderField{Field: repo.CreatedField, Direction: repo.Desc}),
	)
}

// GetLatestVersion returns the latest (most recent) version for a key.
// Returns the version with the most recent RotatedAt timestamp.
// Uses created_at as a tie-breaker for deterministic ordering when multiple versions
// share the same rotated_at timestamp.
func (kvm *KeyVersionManager) GetLatestVersion(
	ctx context.Context,
	keyID uuid.UUID,
) (*model.KeyVersion, error) {
	ck := repo.NewCompositeKey().
		Where(fmt.Sprintf("%s_%s", repo.KeyField, repo.IDField), keyID)

	var version model.KeyVersion
	found, err := kvm.repo.First(
		ctx,
		&version,
		*repo.NewQuery().
			Where(repo.NewCompositeKeyGroup(ck)).
			Order(repo.OrderField{Field: repo.RotatedField, Direction: repo.Desc}).
			Order(repo.OrderField{Field: repo.CreatedField, Direction: repo.Desc}),
	)
	if err != nil {
		if errors.Is(err, repo.ErrNotFound) {
			return nil, ErrNoKeyVersionsFound
		}
		return nil, errs.Wrap(ErrGetKeyVersionDB, err)
	}

	if !found {
		return nil, ErrNoKeyVersionsFound
	}

	return &version, nil
}

// CreateVersion creates a new KeyVersion record.
// If a version with the same (key_id, native_id) already exists (enforced by unique
// constraint in schema), it returns the existing version instead of failing. This is
// idempotent and handles concurrent refresh operations gracefully.
func (kvm *KeyVersionManager) CreateVersion(
	ctx context.Context,
	keyID uuid.UUID,
	nativeID string,
	rotationTime *time.Time,
) (*model.KeyVersion, error) {
	// Use provided rotation time or fallback to current time
	rotatedAt := time.Now().UTC()
	if rotationTime != nil {
		rotatedAt = *rotationTime
	}

	newVersion := model.KeyVersion{
		ID:        uuid.New(),
		NativeID:  nativeID,
		KeyID:     keyID,
		RotatedAt: rotatedAt,
	}

	err := kvm.repo.Create(ctx, &newVersion)
	if err == nil {
		return &newVersion, nil
	}

	// Handle unique constraint violation
	if !errors.Is(err, repo.ErrUniqueConstraint) {
		return nil, errs.Wrap(ErrCreateKeyVersionDB, err)
	}

	// Version already exists - fetch and return it instead of failing
	ck := repo.NewCompositeKey().
		Where(fmt.Sprintf("%s_%s", repo.KeyField, repo.IDField), keyID).
		Where(repo.NativeIDField, nativeID)

	var existingVersion model.KeyVersion
	found, fetchErr := kvm.repo.First(
		ctx,
		&existingVersion,
		*repo.NewQuery().Where(repo.NewCompositeKeyGroup(ck)),
	)
	if fetchErr != nil {
		return nil, errs.Wrap(ErrGetKeyVersionDB, fetchErr)
	}
	if !found {
		// This shouldn't happen - unique constraint failed but version not found
		return nil, errs.Wrap(ErrCreateKeyVersionDB, err)
	}

	return &existingVersion, nil
}

func (kvm *KeyVersionManager) UpdateVersions(
	ctx context.Context,
	keyID uuid.UUID,
	versions []keymanagement.KeyVersion,
) error {
	for _, k := range versions {
		if k.CreationTime != nil {
			// Insert/Update key with keystore info
			err := kvm.repo.Set(ctx, &model.KeyVersion{
				ID:        uuid.New(),
				NativeID:  k.ID,
				KeyID:     keyID,
				RotatedAt: *k.CreationTime,
				Status:    k.Status,
			}, *repo.NewQuery().
				OnConflict(repo.KeyIDField, repo.NativeIDField).
				Update(repo.RotatedField, repo.UpdatedField, repo.StatusField),
			)
			if err != nil {
				return err
			}
		} else {
			// This only runs on inserts without keystore provided time as time is always set either on the keystore or manually
			k.CreationTime = new(time.Now().UTC())
			err := kvm.repo.Create(ctx, &model.KeyVersion{
				ID:        uuid.New(),
				NativeID:  k.ID,
				KeyID:     keyID,
				RotatedAt: *k.CreationTime,
				Status:    k.Status,
			})
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// EnforceVersionLimit deletes a key's tracked versions beyond its provider's configured
// limit, keeping the most recent ones. It is a no-op when no landscape config is set or the
// provider's limit is unlimited. The primary version (key.NativeID) is always kept.
func (kvm *KeyVersionManager) EnforceVersionLimit(ctx context.Context, key *model.Key) error {
	if kvm.landscapeConfig == nil {
		return nil
	}

	limit := kvm.landscapeConfig.GetMaxVersionsForProvider(key.Provider)
	if limit == config.UnlimitedKeyVersions {
		return nil
	}

	// Count ignores LIMIT, so Top:1 is a cheap probe that returns the real total.
	_, total, err := kvm.GetKeyVersions(ctx, key.ID, repo.Pagination{Top: 1, Count: true})
	if err != nil {
		return err
	}
	if total <= limit {
		return nil
	}

	versions, _, err := kvm.GetKeyVersions(ctx, key.ID, repo.Pagination{Skip: 0, Top: total})
	if err != nil {
		return err
	}

	return kvm.evictOldestVersions(ctx, key, versions, total-limit)
}

// evictOldestVersions deletes toDelete of the least-recent versions, skipping the primary.
func (kvm *KeyVersionManager) evictOldestVersions(
	ctx context.Context,
	key *model.Key,
	versions []*model.KeyVersion,
	toDelete int,
) error {
	for i := len(versions) - 1; i >= 0 && toDelete > 0; i-- {
		// never evict the primary — it may sort into the excess window after a re-promotion
		if key.NativeID != nil && versions[i].NativeID == *key.NativeID {
			continue
		}
		if _, err := kvm.repo.Delete(ctx, &model.KeyVersion{ID: versions[i].ID}, *repo.NewQuery()); err != nil {
			return err
		}
		toDelete--
	}
	return nil
}
