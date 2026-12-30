package manager

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	cmkapi "github.com/openkcm/cmk/internal/api/cmk/generated"
	"github.com/openkcm/cmk/internal/auditor"
	"github.com/openkcm/cmk/internal/authz"
	"github.com/openkcm/cmk/internal/config"
	"github.com/openkcm/cmk/internal/constants"
	"github.com/openkcm/cmk/internal/errs"
	eventprocessor "github.com/openkcm/cmk/internal/event-processor"
	"github.com/openkcm/cmk/internal/log"
	"github.com/openkcm/cmk/internal/model"
	"github.com/openkcm/cmk/internal/repo"
	cmkcontext "github.com/openkcm/cmk/utils/context"
	"github.com/openkcm/cmk/utils/ptr"
)

const (
	DefaultCertName = "hyok-default"
)

var (
	ErrCheckKeyConfigManagedByIAMGroups = errors.New("failed to check key configurations managed by IAM groups")
	ErrKeyConfigurationNotAllowed       = errors.New("user has no permission to access key configuration")
)

type KeyConfigurationAPI interface {
	GetKeyConfigurations(ctx context.Context, filter KeyConfigFilter) ([]*model.KeyConfiguration, int, error)
	PostKeyConfigurations(ctx context.Context, key *model.KeyConfiguration) (*model.KeyConfiguration, error)
	DeleteKeyConfigurationByID(ctx context.Context, keyConfigID uuid.UUID) error
	GetKeyConfigurationByID(
		ctx context.Context, keyConfigID uuid.UUID, extendedMetadata bool,
	) (*model.KeyConfiguration, error)
	UpdateKeyConfigurationByID(
		ctx context.Context,
		keyConfigID uuid.UUID,
		patchKeyConfig cmkapi.KeyConfigurationPatch,
	) (*model.KeyConfiguration, error)
	GetClientCertificates(ctx context.Context) (model.ClientCertificates, error)
	CanConnectSystems(ctx context.Context, keyConfig *model.KeyConfiguration) (bool, error)
}

type KeyConfigManager struct {
	r            repo.Repo
	user         User
	certs        *CertificateManager
	tagManager   Tags
	cmkAuditor   *auditor.Auditor
	cfg          *config.Config
	eventFactory *eventprocessor.EventFactory
	tenantCfg    TenantConfigs
}

// TenantConfigs is the subset of TenantConfigManager used by KeyConfigManager.
type TenantConfigs interface {
	GetTenantLimits(ctx context.Context) (model.TenantLimits, error)
}

type KeyConfigFilter struct {
	Expand           bool
	ExtendedMetadata bool
	Pagination       repo.Pagination
	Params           repo.Params
}

func NewKeyConfigManager(
	repository repo.Repo,
	certManager *CertificateManager,
	user User,
	tagManager Tags,
	cmkAuditor *auditor.Auditor,
	eventFactory *eventprocessor.EventFactory,
	cfg *config.Config,
	tenantCfg TenantConfigs,
) *KeyConfigManager {
	return &KeyConfigManager{
		r:            repository,
		certs:        certManager,
		user:         user,
		cmkAuditor:   cmkAuditor,
		tagManager:   tagManager,
		eventFactory: eventFactory,
		cfg:          cfg,
		tenantCfg:    tenantCfg,
	}
}

func (m *KeyConfigManager) CanConnectSystems(
	ctx context.Context,
	keyConfig *model.KeyConfiguration,
) (bool, error) {
	// Check if primary key exists
	if !ptr.IsNotNilUUID(keyConfig.PrimaryKeyID) {
		return false, ErrConnectSystemNoPrimaryKey
	}

	pKey := &model.Key{ID: *keyConfig.PrimaryKeyID}
	_, err := m.r.First(ctx, pKey, *repo.NewQuery())
	if err != nil {
		return false, errs.Wrap(ErrGettingKeyByID, err)
	}

	// Pre-check System key state.
	// Should fail if the key is not enabled
	if pKey.State != cmkapi.KeyStateENABLED {
		return false, ErrConnectSystemNoPrimaryKey
	}

	return true, nil
}

// EnforceSystemLimit checks the per-tenant system limit for a key configuration and returns
// ErrSystemLimitExceeded when the count is at or above the limit. Must be called inside a
// transaction so the lock it takes holds until commit.
func (m *KeyConfigManager) EnforceSystemLimit(ctx context.Context, keyConfigID uuid.UUID) error {
	if m.tenantCfg == nil {
		return nil
	}
	limits, err := m.tenantCfg.GetTenantLimits(ctx)
	if err != nil {
		return err
	}
	limit := *limits.Systems
	if limit <= 0 {
		return nil
	}
	if err = m.lockKeyConfigForUpdate(ctx, keyConfigID); err != nil {
		return err
	}
	// Count systems already linked (key_configuration_id) and in-flight
	// (target_key_configuration_id) to prevent TOCTOU over-limit when the
	// event processor sets key_configuration_id asynchronously.
	orCK := repo.NewCompositeKey().
		Where(repo.KeyConfigIDField, keyConfigID).
		Where(repo.TargetKeyConfigIDField, keyConfigID)
	orCK.IsStrict = false
	count, err := m.r.Count(
		ctx,
		&model.System{},
		*repo.NewQuery().Where(repo.NewCompositeKeyGroup(orCK)),
	)
	if err != nil {
		return errs.Wrap(repo.ErrGetResource, err)
	}
	if count >= limit {
		return ErrSystemLimitExceeded
	}
	return nil
}

// EnforceKeyLimit checks the per-tenant key limit for a key configuration and returns
// ErrKeyLimitExceeded when the count is at or above the limit. Must be called inside a
// transaction so the lock it takes holds until commit.
func (m *KeyConfigManager) EnforceKeyLimit(ctx context.Context, keyConfigID uuid.UUID) error {
	if m.tenantCfg == nil {
		return nil
	}
	limits, err := m.tenantCfg.GetTenantLimits(ctx)
	if err != nil {
		return err
	}
	limit := *limits.Keys
	if limit <= 0 {
		return nil
	}
	if err = m.lockKeyConfigForUpdate(ctx, keyConfigID); err != nil {
		return err
	}
	count, err := m.r.Count(
		ctx,
		&model.Key{},
		*repo.NewQuery().Where(repo.NewCompositeKeyGroup(
			repo.NewCompositeKey().
				Where(repo.KeyConfigIDField, keyConfigID).
				Where(repo.StateField, cmkapi.KeyStateDELETED, repo.NotEq).
				Where(repo.StateField, cmkapi.KeyStateDETACHED, repo.NotEq),
		)),
	)
	if err != nil {
		return errs.Wrap(repo.ErrGetResource, err)
	}
	if count >= limit {
		return ErrKeyLimitExceeded
	}
	return nil
}

// EnforceKeyConfigLimit checks the per-tenant key configuration limit and returns
// ErrKeyConfigLimitExceeded when the count is at or above the limit. Must be called inside
// a transaction so the lock it takes holds until commit.
func (m *KeyConfigManager) EnforceKeyConfigLimit(ctx context.Context) error {
	if m.tenantCfg == nil {
		return nil
	}
	limits, err := m.tenantCfg.GetTenantLimits(ctx)
	if err != nil {
		return err
	}
	limit := *limits.KeyConfigs
	if limit <= 0 {
		return nil
	}
	if err = m.lockTenantForUpdate(ctx); err != nil {
		return err
	}
	count, err := m.r.Count(ctx, &model.KeyConfiguration{}, *repo.NewQuery())
	if err != nil {
		return errs.Wrap(repo.ErrGetResource, err)
	}
	if count >= limit {
		return ErrKeyConfigLimitExceeded
	}
	return nil
}

func (m *KeyConfigManager) GetKeyConfigurations(
	ctx context.Context,
	filter KeyConfigFilter,
) ([]*model.KeyConfiguration, int, error) {
	var query *repo.Query
	if filter.ExtendedMetadata {
		query = getKeyConfigWithExtendedMetadataQuery()
	} else {
		query = getKeyConfigWithTotalsQuery()
	}
	if filter.Expand {
		query.Preload(repo.Preload{"AdminGroup"})
	}
	if filter.ExtendedMetadata {
		query.Preload(repo.Preload{"PrimaryKeyData"})
	}

	hasNoGroups, err := m.applyIAMGroupFilter(ctx, query)
	if err != nil {
		return nil, 0, err
	}

	if hasNoGroups {
		// User has no IAM groups - return empty result
		return []*model.KeyConfiguration{}, 0, nil
	}

	pagination := filter.Pagination
	if filter.Params != nil {
		if err := applyOrderOrDefault(filter.Params, query, func(q *repo.Query) {
			q.Order(repo.OrderField{Field: repo.CreatedField, Direction: repo.Desc})
		}); err != nil {
			return nil, 0, err
		}
		pagination = filter.Params.GetPagination()
	} else {
		query.Order(repo.OrderField{Field: repo.CreatedField, Direction: repo.Desc})
	}

	return repo.ListAndCount(ctx, m.r, pagination, model.KeyConfiguration{}, query)
}

func (m *KeyConfigManager) PostKeyConfigurations(
	ctx context.Context,
	keyConfiguration *model.KeyConfiguration,
) (*model.KeyConfiguration, error) {
	var group model.Group

	exist, err := m.r.First(
		ctx,
		&group,
		*repo.NewQuery().
			Where(repo.NewCompositeKeyGroup(
				repo.NewCompositeKey().Where(repo.IDField, keyConfiguration.AdminGroupID),
			)),
	)
	keyConfiguration.AdminGroup = group
	if err != nil || !exist {
		return nil, ErrInvalidKeyAdminGroup
	}

	if group.Role != constants.KeyAdminRole {
		return nil, ErrInvalidKeyAdminGroup
	}

	_, err = m.user.HasKeyConfigAccess(ctx, authz.APIActionCreate, keyConfiguration)
	if err != nil {
		return nil, err
	}

	if strings.TrimSpace(keyConfiguration.Name) == "" {
		return nil, ErrNameCannotBeEmpty
	}

	err = m.r.Transaction(ctx, func(ctx context.Context) error {
		if err := m.EnforceKeyConfigLimit(ctx); err != nil {
			return err
		}
		if err := m.r.Create(ctx, keyConfiguration); err != nil {
			return errs.Wrap(ErrCreateKeyConfiguration, err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	err = m.cmkAuditor.SendKeyConfigurationCreateAuditLog(
		ctx,
		keyConfiguration.ID.String(),
		keyConfiguration.CreatorID,
	)
	if err != nil {
		log.Error(ctx, "Failed to send audit log for key configuration creation", err)
	}

	return keyConfiguration, nil
}

func (m *KeyConfigManager) DeleteKeyConfigurationByID(
	ctx context.Context,
	keyConfigID uuid.UUID,
) error {
	keyConfig := &model.KeyConfiguration{ID: keyConfigID}

	_, err := m.user.HasKeyConfigAccess(ctx, authz.APIActionDelete, keyConfig)
	if err != nil {
		return err
	}

	_, err = m.r.First(ctx, keyConfig, *repo.NewQuery())
	if err != nil {
		return err
	}

	exist, err := repo.HasConnectedSystems(ctx, m.r, keyConfigID)
	if err != nil {
		return err
	}

	if exist {
		return errs.Wrap(ErrDeleteKeyConfiguration, ErrConnectedSystemToKeyConfig)
	}

	exist, err = repo.HasConnectedKeys(ctx, m.r, keyConfigID)
	if err != nil {
		return err
	}

	if exist {
		return errs.Wrap(ErrDeleteKeyConfiguration, ErrConnectedKeysToKeyConfig)
	}

	err = m.r.Transaction(ctx, func(ctx context.Context) error {
		_, err = m.r.Delete(ctx, keyConfig, *repo.NewQuery())
		if err != nil {
			return errs.Wrap(ErrDeleteKeyConfiguration, err)
		}

		return m.tagManager.DeleteTags(ctx, keyConfig.ID)
	})
	if err != nil {
		return err
	}

	err = m.cmkAuditor.SendKeyConfigurationDeleteAuditLog(
		ctx,
		keyConfigID.String(),
		keyConfig.Name,
		keyConfig.AdminGroup.Name,
	)
	if err != nil {
		log.Error(ctx, "Failed to send audit log for key configuration deletion", err)
	}

	return nil
}

func (m *KeyConfigManager) GetKeyConfigurationByID(
	ctx context.Context,
	keyConfigID uuid.UUID,
	extendedMetadata bool,
) (*model.KeyConfiguration, error) {
	keyConfig := &model.KeyConfiguration{
		ID: keyConfigID,
	}

	_, err := m.user.HasKeyConfigAccess(ctx, authz.APIActionRead, keyConfig)
	if err != nil {
		return nil, err
	}

	var query *repo.Query
	if extendedMetadata {
		query = getKeyConfigWithExtendedMetadataQuery()
	} else {
		query = getKeyConfigWithTotalsQuery()
	}
	query.Preload(repo.Preload{"AdminGroup"})
	if extendedMetadata {
		query.Preload(repo.Preload{"PrimaryKeyData"})
	}
	_, err = m.r.First(ctx, keyConfig, *query)
	if err != nil {
		return nil, errs.Wrap(ErrGettingKeyConfigByID, err)
	}

	return keyConfig, nil
}

// UpdateKeyConfigurationByID updates a keyconfig
// In case there is an update to the primaryKey invoke system switch events
//
//nolint:cyclop
func (m *KeyConfigManager) UpdateKeyConfigurationByID(
	ctx context.Context,
	keyConfigID uuid.UUID,
	patchKeyConfig cmkapi.KeyConfigurationPatch,
) (*model.KeyConfiguration, error) {
	keyConfig := &model.KeyConfiguration{
		ID: keyConfigID,
	}

	_, err := m.user.HasKeyConfigAccess(ctx, authz.APIActionUpdate, keyConfig)
	if err != nil {
		return nil, err
	}

	_, err = m.r.First(
		ctx,
		keyConfig,
		*repo.NewQuery(),
	)
	if err != nil {
		return nil, errs.Wrap(ErrGettingKeyConfigByID, err)
	}

	if patchKeyConfig.Name != nil && strings.TrimSpace(*patchKeyConfig.Name) == "" {
		return nil, ErrNameCannotBeEmpty
	}

	if patchKeyConfig.Name != nil {
		keyConfig.Name = *patchKeyConfig.Name
	}

	if patchKeyConfig.Description != nil {
		keyConfig.Description = *patchKeyConfig.Description
	}

	err = m.r.Transaction(ctx, func(ctx context.Context) error {
		if patchKeyConfig.PrimaryKeyID != nil {
			err := m.handleUpdatePrimaryKey(ctx, keyConfig, *patchKeyConfig.PrimaryKeyID)
			if err != nil {
				return errs.Wrap(ErrUpdateKeyConfiguration, err)
			}
			keyConfig.PrimaryKeyID = patchKeyConfig.PrimaryKeyID
		}

		_, err = m.r.Patch(ctx, keyConfig, *repo.NewQuery())
		if err != nil {
			return errs.Wrap(ErrUpdateKeyConfiguration, err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	return keyConfig, nil
}

// GetClientCertificates retrieves the client certificates
func (m *KeyConfigManager) GetClientCertificates(ctx context.Context) (
	model.ClientCertificates, error,
) {
	tenantDefaultCert, err := m.certs.getDefaultHYOKClientCert(ctx)
	if err != nil {
		return nil, errs.Wrap(ErrGetDefaultCerts, err)
	}

	defaultCerts := []*model.Certificate{tenantDefaultCert}

	clientCerts := make(model.ClientCertificates)
	clientCerts[model.CertificatePurposeHYOKManagement] = make([]*model.ClientCertificate, len(defaultCerts))

	for i := range defaultCerts {
		configCert, err := m.transformTenantDefaultCertificate(
			defaultCerts[i].CertPEM,
			m.cfg.Certificates.RootCertURL,
			ErrGetDefaultCerts,
		)
		if err != nil {
			return nil, err
		}

		clientCerts[model.CertificatePurposeHYOKManagement][i] = configCert
	}

	cryptoCerts, err := m.certs.getCryptoCertificates(ctx)
	clientCerts[model.CertificatePurposeCrypto] = cryptoCerts

	if err != nil {
		return nil, err
	}

	return clientCerts, nil
}

// lockKeyConfigForUpdate FOR UPDATE-locks the key_configuration row to serialize
// concurrent limit checks within the caller's transaction.
func (m *KeyConfigManager) lockKeyConfigForUpdate(ctx context.Context, keyConfigID uuid.UUID) error {
	if _, err := m.r.First(ctx, &model.KeyConfiguration{ID: keyConfigID},
		*repo.NewQuery().WithLock(repo.LockForUpdate)); err != nil {
		return errs.Wrap(ErrGettingKeyConfigByID, err)
	}
	return nil
}

// lockTenantForUpdate FOR UPDATE-locks the tenant row as the serialization token for
// key-configuration creates, which have no parent key_configuration row to lock.
func (m *KeyConfigManager) lockTenantForUpdate(ctx context.Context) error {
	tenantID, err := cmkcontext.ExtractTenantID(ctx)
	if err != nil {
		return err
	}
	if _, err = m.r.First(ctx, &model.Tenant{ID: tenantID},
		*repo.NewQuery().WithLock(repo.LockForUpdate)); err != nil {
		return err
	}
	return nil
}

func (m *KeyConfigManager) transformTenantDefaultCertificate(
	certRaw, rootCertURL string, errParent error,
) (*model.ClientCertificate, error) {
	block, _ := pem.Decode([]byte(certRaw))
	if block == nil {
		return nil, errs.Wrap(errParent, ErrDecodingCert)
	}

	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, errs.Wrap(errParent, err)
	}

	return &model.ClientCertificate{
		Name:    DefaultCertName,
		RootCA:  rootCertURL,
		Subject: model.ToCertificateSubjectFromPKIX(cert.Subject),
	}, nil
}

func getKeyConfigWithTotalsQuery() *repo.Query {
	return repo.NewQueryWithFieldLoading(
		model.KeyConfiguration{},
		repo.LoadingFields{
			Table:     model.System{},
			JoinField: repo.KeyConfigIDField,
			SelectField: repo.SelectField{
				Field: repo.IDField,
				Func: repo.QueryFunction{
					Function: repo.CountFunc,
					Distinct: true,
				},
				Alias: repo.KeyconfigTotalSystems,
			},
		},
		repo.LoadingFields{
			Table:     model.Key{},
			JoinField: repo.KeyConfigIDField,
			SelectField: repo.SelectField{
				Field: repo.IDField,
				Func: repo.QueryFunction{
					Function: repo.CountFunc,
					Distinct: true,
				},
				Alias: repo.KeyconfigTotalKeys,
			},
		},
	)
}

// getKeyConfigWithExtendedMetadataQuery extends the totals query with additional LEFT JOINs
// to compute systems-by-status counts in a single query.
// The systems join from getKeyConfigWithTotalsQuery is reused for status counts.
func getKeyConfigWithExtendedMetadataQuery() *repo.Query {
	query := getKeyConfigWithTotalsQuery()
	applySystemStatusCounts(query)
	applyPendingApprovalsJoin(query)
	return query
}

// applySystemStatusCounts adds CASE-WHEN selects for each system status and the connecting join.
func applySystemStatusCounts(query *repo.Query) {
	sysTable := model.System{}.TableName()

	sysCounts := []struct {
		status cmkapi.SystemStatus
		alias  repo.QueryField
	}{
		{cmkapi.SystemStatusCONNECTED, repo.KeyconfigSystemsConnected},
		{cmkapi.SystemStatusFAILED, repo.KeyconfigSystemsFailed},
		{cmkapi.SystemStatusPROCESSING, repo.KeyconfigSystemsProcessing},
	}

	for _, sc := range sysCounts {
		query.Select(
			repo.NewSelectField(repo.IDField,
				repo.QueryFunction{Function: repo.CountFunc, Distinct: true},
				repo.WithCaseWhen(repo.CaseWhenClause{
					Table:     sysTable,
					Field:     repo.StatusField,
					Value:     string(sc.status),
					ThenField: repo.IDField,
				}),
			).SetAlias(sc.alias),
		)
	}

	// Connecting: systems whose target_key_configuration_id points to this key config
	const sysConnAlias = "s_conn"
	query.Join(repo.LeftJoin, repo.JoinCondition{
		Table:     model.KeyConfiguration{},
		Field:     repo.IDField,
		JoinTable: model.System{},
		JoinField: repo.TargetKeyConfigIDField,
		Alias:     sysConnAlias,
	})
	query.Select(
		repo.NewSelectField(
			fmt.Sprintf(`"%s".%s`, sysConnAlias, repo.IDField),
			repo.QueryFunction{Function: repo.CountFunc, Distinct: true},
		).SetAlias(repo.KeyconfigSystemsConnecting),
	)
}

// applyPendingApprovalsJoin adds the LATERAL join for pending workflow approvals.
// The subquery is materialised once by the planner and joined rather than re-scanned per KC.
func applyPendingApprovalsJoin(query *repo.Query) {
	nonTerminalStates := make([]string, len(model.WorkflowNonTerminalStates))
	for i, s := range model.WorkflowNonTerminalStates {
		nonTerminalStates[i] = string(s)
	}

	query.LateralJoin(repo.LateralJoin{
		Alias:       "pa",
		SelectField: repo.KeyconfigPendingApprovals,
		FromTable:   model.WorkflowKeyConfiguration{},
		JoinTable:   model.Workflow{},
		JoinField:   repo.WorkflowIDField,
		FilterField: repo.KeyConfigIDField,
		FilterTable: model.KeyConfiguration{},
		StateField:  repo.StateField,
		States:      nonTerminalStates,
	})
	query.Select(
		repo.NewSelectField(
			"pa."+repo.KeyconfigPendingApprovals,
			repo.QueryFunction{Function: repo.MinFunc},
		).SetAlias(repo.KeyconfigPendingApprovals),
	)
}

// applyIAMGroupFilter applies IAM group filtering to the query based on the context.
// Returns true if filtering was applied (and user has no groups), false otherwise.
// System users bypass IAM filtering and can access all key configurations.
func (m *KeyConfigManager) applyIAMGroupFilter(
	ctx context.Context,
	query *repo.Query,
) (bool, error) {
	iamIdentifiers, err := cmkcontext.ExtractBusinessUserDataGroupsString(ctx)
	if err != nil {
		return false, err
	}

	isGroupFiltered, err := m.user.HasKeyConfigAccess(ctx, authz.APIActionRead, nil)
	if err != nil {
		return false, err
	}
	if !isGroupFiltered {
		return false, nil
	}

	// If IAM identifiers list is empty, user has no access
	if len(iamIdentifiers) == 0 {
		return true, nil
	}

	joinCond := repo.JoinCondition{
		Table:     &model.KeyConfiguration{},
		Field:     repo.AdminGroupIDField,
		JoinField: repo.IDField,
		JoinTable: &model.Group{},
	}

	groupTable := (&model.Group{}).TableName()

	// Create query with IAM identifier filter
	ck := repo.NewCompositeKey().
		Where(fmt.Sprintf(`"%s".%s`, groupTable, repo.IAMIdField), iamIdentifiers)

	*query = *query.
		Join(repo.InnerJoin, joinCond).
		Where(repo.NewCompositeKeyGroup(ck))

	return false, nil
}

// Whenever Keyconfig PrimaryKey switches, systems need to send switch events
// If systems had a previous switch event the event key needs to be updated for the retru
//
//nolint:funlen
func (m *KeyConfigManager) handleUpdatePrimaryKey(
	ctx context.Context,
	keyConfig *model.KeyConfiguration,
	primaryKeyID uuid.UUID,
) error {
	targetKey := &model.Key{ID: primaryKeyID, KeyConfigurationID: keyConfig.ID}
	_, err := m.r.First(ctx, targetKey, *repo.NewQuery())
	if err != nil {
		return err
	}
	if err := validateKeyForPrimarySwitch(targetKey); err != nil {
		return err
	}

	// Key is valid. If keyconfig has no existing key no need for further validations
	if keyConfig.PrimaryKeyID == nil {
		return nil
	}

	sourceKey := &model.Key{ID: *keyConfig.PrimaryKeyID}
	_, err = m.r.First(ctx, sourceKey, *repo.NewQuery())
	if err != nil {
		return err
	}
	if err := validateKeyForPrimarySwitch(sourceKey); err != nil {
		return err
	}

	err = m.updatePrimaryKeySystemEvents(
		ctx,
		ptr.GetSafeDeref(keyConfig.PrimaryKeyID).String(),
		primaryKeyID.String(),
	)
	if err != nil {
		return err
	}

	// Send system switches for systems in keyconfig
	query := repo.NewQuery().Where(
		repo.NewCompositeKeyGroup(
			repo.NewCompositeKey().Where(
				repo.KeyConfigIDField, keyConfig.ID,
			),
		),
	)
	return repo.ProcessInBatch(
		ctx,
		m.r,
		query,
		repo.DefaultLimit,
		func(systems []*model.System) error {
			for _, s := range systems {
				_, err := m.eventFactory.SystemSwitchNewPrimaryKey(
					ctx,
					s,
					primaryKeyID.String(),
					keyConfig.PrimaryKeyID.String(),
				)
				if err != nil {
					return err
				}
			}

			return nil
		},
	)
}

// updateOldPKeySystemEvents updates keyTo for system event retries
// This can be done as now there is a new primary key and systems
// can only be linked to primary keys, the previous keyTo needs now
// updated the newly set primary key
func (m *KeyConfigManager) updatePrimaryKeySystemEvents(ctx context.Context, oldPkey string, newPkey string) error {
	query := repo.NewQuery().Where(
		repo.NewCompositeKeyGroup(
			repo.NewCompositeKey().Where(
				repo.JSONBField(repo.DataField, "keyIDTo"), oldPkey,
			),
		),
	)
	return repo.ProcessInBatch(ctx, m.r, query, repo.DefaultLimit, func(events []*model.Event) error {
		for _, e := range events {
			systemJobData, err := eventprocessor.GetSystemJobData(e)
			if err != nil {
				return err
			}

			systemJobData.KeyIDTo = newPkey
			bytes, err := json.Marshal(systemJobData)
			if err != nil {
				return err
			}

			e.Data = bytes
			_, err = m.r.Patch(ctx, e, *repo.NewQuery())
			if err != nil {
				return err
			}
		}
		return nil
	})
}

func validateKeyForPrimarySwitch(key *model.Key) error {
	if key.State == cmkapi.KeyStateDELETED || key.State == cmkapi.KeyStatePENDINGDELETION {
		return ErrKeyIsDeleted
	}
	if key.State != cmkapi.KeyStateENABLED {
		return ErrKeyIsNotEnabled
	}
	return nil
}
