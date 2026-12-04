package async

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"

	"github.com/openkcm/common-sdk/pkg/jwtsigning"

	"github.com/openkcm/cmk/internal/model"
	"github.com/openkcm/cmk/internal/repo"
	asyncUtils "github.com/openkcm/cmk/utils/async"
)

// tenantValidationRepo is the process-wide repo used to confirm a payload's
// tenant exists. It is nil until SetTenantValidationRepo runs; a nil repo skips
// the existence check (the empty-ID guard still applies), so an unconfigured
// deployment keeps working.
var tenantValidationRepo atomic.Pointer[repoHolder]

// asyncVerifier is the process-wide verifier for signed task payloads. It is nil
// until SetAsyncVerifier runs; a nil verifier skips verification, so an
// unconfigured deployment keeps working.
var asyncVerifier atomic.Pointer[verifierHolder]

type verifierHolder struct{ verifier *jwtsigning.Verifier }

// SetAsyncVerifier installs the process-wide verifier for signed task payloads.
// Call once at startup.
func SetAsyncVerifier(v *jwtsigning.Verifier) {
	if v == nil {
		asyncVerifier.Store(nil)
	} else {
		asyncVerifier.Store(&verifierHolder{verifier: v})
	}
}

func defaultAsyncVerifier() *jwtsigning.Verifier {
	if h := asyncVerifier.Load(); h != nil {
		return h.verifier
	}
	return nil
}

func VerifyTaskPayload(ctx context.Context, data []byte) ([]byte, error) {
	return asyncUtils.UnwrapAndVerify(ctx, defaultAsyncVerifier(), data)
}

type repoHolder struct{ repo repo.Repo }

// SetTenantValidationRepo installs the process-wide repo for fan-out tenant
// validation. Call once at startup.
func SetTenantValidationRepo(r repo.Repo) {
	if r == nil {
		tenantValidationRepo.Store(nil)
	} else {
		tenantValidationRepo.Store(&repoHolder{repo: r})
	}
}

func defaultTenantValidationRepo() repo.Repo {
	if h := tenantValidationRepo.Load(); h != nil {
		return h.repo
	}
	return nil
}

// validateTenantIDsExist rejects an empty tenant ID, and when r is non-nil
// rejects any ID that does not match a known tenant. Tenant IDs are free-form
// strings, so the check is existence, not a format check.
func validateTenantIDsExist(ctx context.Context, r repo.Repo, tenantIDs []string) error {
	if slices.Contains(tenantIDs, "") {
		return ErrEmptyTenantID
	}

	if r == nil {
		return nil
	}

	unique := slices.Compact(slices.Sorted(slices.Values(tenantIDs)))

	ck := repo.NewCompositeKey().Where(repo.IDField, unique)
	found, err := r.Count(ctx, &model.Tenant{}, *repo.NewQuery().Where(repo.NewCompositeKeyGroup(ck)))
	if err != nil {
		return fmt.Errorf("counting tenants for payload validation: %w", err)
	}

	if found != len(unique) {
		return ErrUnknownTenantID
	}

	return nil
}
