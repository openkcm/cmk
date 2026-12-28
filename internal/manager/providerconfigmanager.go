package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"sync"
	"time"

	"github.com/google/uuid"

	cmkapi "github.com/openkcm/cmk/internal/api/cmk/generated"
	"github.com/openkcm/cmk/internal/constants"
	"github.com/openkcm/cmk/internal/errs"
	"github.com/openkcm/cmk/internal/log"
	"github.com/openkcm/cmk/internal/model"
	serviceapi "github.com/openkcm/cmk/internal/pluginregistry/service/api"
	"github.com/openkcm/cmk/internal/pluginregistry/service/api/common"
	"github.com/openkcm/cmk/internal/pluginregistry/service/api/keymanagement"
	"github.com/openkcm/cmk/internal/pluginregistry/service/api/keystoremanagement"
	"github.com/openkcm/cmk/internal/repo"
	cmkcontext "github.com/openkcm/cmk/utils/context"
	pluginHelpers "github.com/openkcm/cmk/utils/plugins"
)

const (
	DefaultProviderConfigCacheExpiration = 24 * time.Hour
)

var (
	ErrCreateKeystore                = errors.New("failed to create keystore")
	ErrInvalidKeystore               = errors.New("invalid keystore")
	ErrGetTenantFromCtx              = errors.New("failed to get tenant from context")
	ErrGetDefaultTenantCertificate   = errors.New("failed to get default tenant HYOK certificate")
	ErrGetDefaultKeystoreCertificate = errors.New("failed to get default keystore certificate")
	ErrAddConfigToPool               = errors.New("failed to add keystore configuration to pool")
	ErrCountKeystorePool             = errors.New("failed to get keystore pool size")
	ErrListPendingKeystores          = errors.New("failed to list pending keystores")
	ErrGrantTrustFailed              = errors.New("failed to grant trust to certificate")
	ErrRenewKeystore                 = errors.New("failed to renew keystore")
)

type ProviderConfig struct {
	Config     *common.KeystoreConfig
	Client     keymanagement.KeyManagement
	Expiration time.Time // Optional expiration time for the provider config
}

func NewProviderConfig(
	config *common.KeystoreConfig,
	client keymanagement.KeyManagement,
	expiration *time.Time,
) *ProviderConfig {
	if expiration == nil {
		expiration = new(time.Now().Add(DefaultProviderConfigCacheExpiration)) // Default expiration if nil
	}

	return &ProviderConfig{
		Config:     config,
		Client:     client,
		Expiration: *expiration,
	}
}

func (c ProviderConfig) IsExpired() bool {
	return c.Expiration.Before(time.Now())
}

type ProviderConfigManager struct {
	svcRegistry   serviceapi.Registry
	providers     map[ProviderCachedKey]*ProviderConfig
	mu            sync.RWMutex
	tenantConfigs *TenantConfigManager
	certs         *CertificateManager
	repo          repo.Repo
	keystorePool  *Pool
}

func NewProviderConfigManager(
	svcRegistry serviceapi.Registry,
	providers map[ProviderCachedKey]*ProviderConfig,
	tenantConfigs *TenantConfigManager,
	certs *CertificateManager,
	pool *Pool,
	repo repo.Repo,
) *ProviderConfigManager {
	return &ProviderConfigManager{
		svcRegistry:   svcRegistry,
		providers:     providers,
		mu:            sync.RWMutex{},
		tenantConfigs: tenantConfigs,
		certs:         certs,
		repo:          repo,
		keystorePool:  pool,
	}
}

const (
	pluginAlgorithmPrefix = "KEY_ALGORITHM_"
)

// getPluginAlgorithm returns the plugin algorithm for the key
func getPluginAlgorithm(alg string) string {
	return pluginAlgorithmPrefix + alg
}

type ProviderCachedKey struct {
	KeyStore string
	Provider string
	Tenant   string
}

func (k ProviderCachedKey) String() string {
	return k.KeyStore + ":" + k.Provider + ":" + k.Tenant
}

//nolint:funlen,cyclop
func (pmc *ProviderConfigManager) GetOrInitProvider(ctx context.Context, key *model.Key) (*ProviderConfig, error) {
	tenant, err := cmkcontext.ExtractTenantID(ctx)
	if err != nil {
		return nil, errs.Wrap(ErrGetTenantFromCtx, err)
	}

	keystoreName := constants.DefaultKeyStore
	if key.KeyType == cmkapi.KeyTypeHYOK {
		keystoreName = constants.HYOKKeyStore
	}

	provider := key.Provider
	if keystoreName == constants.DefaultKeyStore {
		provider, err = pmc.GetDefaultKeystoreFromCatalog()
		if err != nil {
			return nil, err
		}
	}

	compositeKey := ProviderCachedKey{
		KeyStore: keystoreName,
		Provider: provider,
		Tenant:   tenant,
	}

	// First try read-only access
	pmc.mu.RLock()
	cfg, exists := pmc.providers[compositeKey]
	pmc.mu.RUnlock()

	if exists && !cfg.IsExpired() {
		return cfg, nil
	}

	// Need to initialize - acquire write lock
	pmc.mu.Lock()
	defer pmc.mu.Unlock()

	// Double-check after acquiring write lock
	if cfg, exists := pmc.providers[compositeKey]; exists && !cfg.IsExpired() {
		return cfg, nil
	}

	// Initialize config
	log.Debug(ctx, "Initializing Provider",
		slog.String("keystore", keystoreName),
		slog.String("provider", provider),
	)

	config, expiration, err := pmc.getKeystoreConfig(ctx, keystoreName)
	if err != nil {
		return nil, errs.Wrap(ErrConfigNotFound, err)
	}

	// Initialize client
	keyManagements, err := pmc.svcRegistry.KeyManagements()
	if err != nil {
		return nil, errs.Wrapf(ErrPluginNotFound, provider)
	}

	client, ok := keyManagements[provider]
	if !ok {
		return nil, errs.Wrapf(ErrPluginNotFound, provider)
	}

	providerCfg := NewProviderConfig(config, client, expiration)

	pmc.providers[compositeKey] = providerCfg

	return providerCfg, nil
}

func (pmc *ProviderConfigManager) FillKeystorePool(ctx context.Context, size int) error {
	count, err := pmc.keystorePool.Count(ctx)
	if err != nil {
		return errs.Wrap(ErrCountKeystorePool, err)
	}

	log.Debug(ctx, "Filling keystore pool",
		slog.Int("currentSize", count),
		slog.Int("targetSize", size),
	)

	for i := count; i < size; i++ {
		if err := pmc.createPooledKeystore(ctx); err != nil {
			return err
		}
	}

	log.Debug(ctx, "Keystore Pool Filled",
		slog.Int("newSize", size),
	)

	return nil
}

func (pmc *ProviderConfigManager) CreateKeystore(
	ctx context.Context,
) (string, *keystoremanagement.CreateKeystoreRequest, *keystoremanagement.CreateKeystoreResponse, error) {
	provider, err := pmc.GetDefaultKeystoreFromCatalog()
	if err != nil {
		return "", nil, nil, err
	}

	client, err := pmc.keystoreClient(provider)
	if err != nil {
		return "", nil, nil, err
	}

	req := &keystoremanagement.CreateKeystoreRequest{}
	resp, err := client.CreateKeystore(ctx, req)
	if err != nil {
		return "", nil, nil, errs.Wrapf(ErrCreateKeystore, fmt.Sprintf("provider: %s, error: %v", provider, err))
	}

	return provider, req, resp, nil
}

func (pmc *ProviderConfigManager) FinalizeKeystorePool(ctx context.Context, timeout time.Duration) error {
	pending, err := pmc.keystorePool.ListPending(ctx)
	if err != nil {
		return errs.Wrap(ErrListPendingKeystores, err)
	}

	for i := range pending {
		if err := pmc.finalizePooledKeystore(ctx, &pending[i], timeout); err != nil {
			log.Error(ctx, "failed to finalize pending keystore", err,
				slog.String("keystoreID", pending[i].ID.String()))
		}
	}

	return nil
}

// RenewKeystoreLease renews the account lease and re-confirms security attributes
// for the tenant's default keystore. A tenant with no default keystore is a no-op.
func (pmc *ProviderConfigManager) RenewKeystoreLease(ctx context.Context) error {
	ksConfig, found, err := pmc.tenantConfigs.GetStoredDefaultKeystoreConfig(ctx)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}

	provider, err := pmc.GetDefaultKeystoreFromCatalog()
	if err != nil {
		return err
	}

	client, err := pmc.keystoreClient(provider)
	if err != nil {
		return err
	}

	_, err = client.RenewKeystore(ctx, &keystoremanagement.RenewKeystoreRequest{
		Values: map[string]any(ksConfig.RoleManagementConfig.AccessData),
	})
	if err != nil {
		return errs.Wrapf(ErrRenewKeystore, fmt.Sprintf("provider: %s, error: %v", provider, err))
	}
	return nil
}

func (pmc *ProviderConfigManager) GetDefaultKeystoreFromCatalog() (string, error) {
	if pmc.svcRegistry == nil {
		return "", errs.Wrapf(ErrGetDefaultKeystore, "no plugin catalog available")
	}

	plugins, err := pmc.svcRegistry.KeyManagementList()
	if err != nil || len(plugins) == 0 {
		return "", errs.Wrapf(ErrGetDefaultKeystore, "no keystore plugins found in catalog")
	}

	providers := make([]string, 0)

	for _, plugin := range plugins {
		if pluginHelpers.HasTag(plugin.ServiceInfo().Tags(), constants.DefaultKeyStore) {
			providers = append(providers, plugin.ServiceInfo().Name())
		}
	}

	if len(providers) == 0 {
		return "", errs.Wrapf(ErrGetDefaultKeystore, "no keystore provider selected as default")
	}

	if len(providers) > 1 {
		return "", errs.Wrapf(ErrGetDefaultKeystore,
			fmt.Sprintf("multiple keystore providers found as default: %v", providers))
	}

	return providers[0], nil
}

func (pmc *ProviderConfigManager) createPooledKeystore(ctx context.Context) error {
	provider, req, resp, err := pmc.CreateKeystore(ctx)
	if err != nil {
		return err
	}

	ks := &model.Keystore{
		ID:       uuid.New(),
		Provider: provider,
	}

	switch resp.Status {
	case keystoremanagement.KeystoreStatusPending:
		ks.Status = model.KeystoreStatusPending
		ks.AccountID = resp.AccountID
		if len(req.Values) > 0 {
			values, err := json.Marshal(req.Values)
			if err != nil {
				return errs.Wrap(ErrMarshalConfig, err)
			}
			ks.Values = values
		}
	case keystoremanagement.KeystoreStatusFailed:
		return errs.Wrapf(ErrCreateKeystore, fmt.Sprintf("provider: %s, plugin returned FAILED", provider))
	default:
		config, err := json.Marshal(resp.ToKeystoreConfig().Values)
		if err != nil {
			return errs.Wrap(ErrMarshalConfig, err)
		}
		ks.Status = model.KeystoreStatusReady
		ks.Config = config
	}

	if _, err := pmc.keystorePool.Add(ctx, ks); err != nil {
		return errs.Wrap(ErrAddConfigToPool, err)
	}

	return nil
}

func (pmc *ProviderConfigManager) keystoreClient(
	provider string,
) (keystoremanagement.KeystoreManagement, error) {
	keystoreManagements, err := pmc.svcRegistry.KeystoreManagements()
	if err != nil {
		return nil, errs.Wrapf(ErrPluginNotFound, provider)
	}
	client, ok := keystoreManagements[provider]
	if !ok {
		return nil, errs.Wrapf(ErrPluginNotFound, provider)
	}

	return client, nil
}

func (pmc *ProviderConfigManager) finalizePooledKeystore(
	ctx context.Context,
	ks *model.Keystore,
	timeout time.Duration,
) error {
	client, err := pmc.keystoreClient(ks.Provider)
	if err != nil {
		return err
	}

	statusResp, err := client.GetKeystoreStatus(ctx, &keystoremanagement.GetKeystoreStatusRequest{
		AccountID: ks.AccountID,
	})
	if err != nil {
		return err
	}

	switch statusResp.Status {
	case keystoremanagement.KeystoreStatusActive:
		return pmc.finalizeSetup(ctx, client, ks)
	case keystoremanagement.KeystoreStatusFailed:
		return pmc.keystorePool.MarkFailed(ctx, ks.ID)
	default:
		if timeout > 0 && time.Since(ks.CreatedAt) > timeout {
			log.Warn(ctx, "pending keystore timed out before activation",
				slog.String("keystoreID", ks.ID.String()))
			return pmc.keystorePool.MarkFailed(ctx, ks.ID)
		}
		return nil
	}
}

func (pmc *ProviderConfigManager) finalizeSetup(
	ctx context.Context,
	client keystoremanagement.KeystoreManagement,
	ks *model.Keystore,
) error {
	var values map[string]any
	if len(ks.Values) > 0 {
		if err := json.Unmarshal(ks.Values, &values); err != nil {
			return errs.Wrap(ErrMarshalConfig, err)
		}
	}

	resp, err := client.FinalizeKeystoreSetup(ctx, &keystoremanagement.FinalizeKeystoreSetupRequest{
		AccountID: ks.AccountID,
		Values:    values,
	})
	if err != nil {
		return err
	}
	if resp.Status == keystoremanagement.KeystoreStatusFailed {
		return pmc.keystorePool.MarkFailed(ctx, ks.ID)
	}

	config, err := json.Marshal(resp.ToKeystoreConfig().Values)
	if err != nil {
		return errs.Wrap(ErrMarshalConfig, err)
	}

	return pmc.keystorePool.MarkReady(ctx, ks.ID, config)
}

func (pmc *ProviderConfigManager) getKeystoreConfig(
	ctx context.Context,
	keystoreName string,
) (*common.KeystoreConfig, *time.Time, error) {
	switch keystoreName {
	case constants.DefaultKeyStore:
		return pmc.getDefaultKeystoreConfig(ctx)
	case constants.HYOKKeyStore:
		return pmc.getHYOKKeystoreConfig(ctx)
	default:
		return nil, nil, ErrInvalidKeystore
	}
}

func (pmc *ProviderConfigManager) getDefaultKeystoreConfig(
	ctx context.Context,
) (*common.KeystoreConfig, *time.Time, error) {
	ksConfig, err := pmc.tenantConfigs.GetKeystoreConfig(ctx)
	if err != nil {
		return nil, nil, err
	}

	keyManagementCert, err := pmc.certs.getDefaultKeystoreClientCert(
		ctx,
		ksConfig.KeyManagementConfig.LocalityID,
		ksConfig.KeyManagementConfig.CommonName,
		model.CertificatePurposeKeyManagement,
	)
	if err != nil {
		return nil, nil, err
	}

	configMap := map[string]any{
		"authType":   constants.AuthTypeCertificate,
		"clientCert": keyManagementCert.CertPEM,
		"privateKey": keyManagementCert.PrivateKeyPEM,
	}

	maps.Copy(configMap, ksConfig.KeyManagementConfig.AccessData)

	return &common.KeystoreConfig{Values: configMap}, &keyManagementCert.ExpirationDate, nil
}

func (pmc *ProviderConfigManager) getHYOKKeystoreConfig(
	ctx context.Context,
) (*common.KeystoreConfig, *time.Time, error) {
	var expirationDate *time.Time

	configMap := map[string]any{}
	if pmc.tenantConfigs.cfg != nil && pmc.tenantConfigs.cfg.Certificates.DisableHYOKCertAuth {
		// If HYOK certificate authentication is disabled,
		// the plugin will determine the authentication method based on its configuration.
	} else {
		// If HYOK certificate authentication is enabled, retrieve the default HYOK client certificate.
		cert, err := pmc.certs.getDefaultHYOKClientCert(ctx)
		if err != nil {
			return nil, nil, err
		}

		maps.Copy(configMap, map[string]any{
			"authType":   constants.AuthTypeCertificate,
			"clientCert": cert.CertPEM,
			"privateKey": cert.PrivateKeyPEM,
		})
		expirationDate = &cert.ExpirationDate
	}

	return &common.KeystoreConfig{Values: configMap}, expirationDate, nil
}
