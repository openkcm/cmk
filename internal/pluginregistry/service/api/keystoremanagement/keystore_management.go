package keystoremanagement

import (
	"context"

	"github.com/openkcm/plugin-sdk/api"

	"github.com/openkcm/cmk/internal/config"
	"github.com/openkcm/cmk/internal/pluginregistry/service/api/common"
)

type TrustType string

const (
	TrustTypeManagement TrustType = "MANAGEMENT"
	TrustTypeCrypto     TrustType = "CRYPTO"
)

type ManagementConfig struct {
	// V1 Fields
	LocalityID string
	CommonName string
	AccessData common.KeystoreConfig
}

type KeystoreManagement interface {
	ServiceInfo() api.Info

	CreateKeystore(ctx context.Context, req *CreateKeystoreRequest) (*CreateKeystoreResponse, error)
	GetKeystoreStatus(ctx context.Context, req *GetKeystoreStatusRequest) (*GetKeystoreStatusResponse, error)
	FinalizeKeystoreSetup(ctx context.Context, req *FinalizeKeystoreSetupRequest) (*FinalizeKeystoreSetupResponse, error)
	DeleteKeystore(ctx context.Context, req *DeleteKeystoreRequest) (*DeleteKeystoreResponse, error)
	GrantTrust(ctx context.Context, req *GrantTrustRequest) (*GrantTrustResponse, error)
	RemoveTrust(ctx context.Context, req *RemoveTrustRequest) (*RemoveTrustResponse, error)
	RenewKeystore(ctx context.Context, req *RenewKeystoreRequest) (*RenewKeystoreResponse, error)
}

type KeystoreStatus string

const (
	KeystoreStatusUnspecified KeystoreStatus = "UNSPECIFIED"
	KeystoreStatusActive      KeystoreStatus = "ACTIVE"
	KeystoreStatusPending     KeystoreStatus = "PENDING_ACTIVATION"
	KeystoreStatusFailed      KeystoreStatus = "FAILED"
)

type CreateKeystoreRequest struct {
	// V1 Fields
	Values map[string]any
}

type CreateKeystoreResponse struct {
	// V1 Fields
	RoleManagementConfig ManagementConfig
	KeyManagementConfig  ManagementConfig
	SupportedRegions     []config.Region

	Status    KeystoreStatus
	AccountID string
}

func (c *CreateKeystoreResponse) ToKeystoreConfig() common.KeystoreConfig {
	return common.KeystoreConfig{
		Values: map[string]any{
			"roleManagementConfig": map[string]any{
				"localityID": c.RoleManagementConfig.LocalityID,
				"commonName": c.RoleManagementConfig.CommonName,
				"accessData": c.RoleManagementConfig.AccessData.Values,
			},
			"keyManagementConfig": map[string]any{
				"localityID": c.KeyManagementConfig.LocalityID,
				"commonName": c.KeyManagementConfig.CommonName,
				"accessData": c.KeyManagementConfig.AccessData.Values,
			},
			"supportedRegions": c.SupportedRegions,
		},
	}
}

type DeleteKeystoreRequest struct {
	// V1 Fields
	Config common.KeystoreConfig
}

type DeleteKeystoreResponse struct{}

type GrantTrustRequest struct {
	// V1 Fields
	Config  common.KeystoreConfig
	Subject string
	Region  string
	Type    TrustType
}

type GrantTrustResponse struct {
	AccessData common.KeystoreConfig
}

type RemoveTrustRequest struct {
	// V1 Fields
	Config     common.KeystoreConfig
	AccessData common.KeystoreConfig
}

type RemoveTrustResponse struct{}

type RenewKeystoreRequest struct {
	Values map[string]any
}

type RenewKeystoreResponse struct{}
type GetKeystoreStatusRequest struct {
	AccountID string
}

type GetKeystoreStatusResponse struct {
	Status KeystoreStatus
}

type FinalizeKeystoreSetupRequest struct {
	AccountID string
	Values    map[string]any
}

type FinalizeKeystoreSetupResponse struct {
	RoleManagementConfig ManagementConfig
	KeyManagementConfig  ManagementConfig
	SupportedRegions     []config.Region

	Status KeystoreStatus
}

func (r *FinalizeKeystoreSetupResponse) ToKeystoreConfig() common.KeystoreConfig {
	return common.KeystoreConfig{
		Values: map[string]any{
			"roleManagementConfig": map[string]any{
				"localityID": r.RoleManagementConfig.LocalityID,
				"commonName": r.RoleManagementConfig.CommonName,
				"accessData": r.RoleManagementConfig.AccessData.Values,
			},
			"keyManagementConfig": map[string]any{
				"localityID": r.KeyManagementConfig.LocalityID,
				"commonName": r.KeyManagementConfig.CommonName,
				"accessData": r.KeyManagementConfig.AccessData.Values,
			},
			"supportedRegions": r.SupportedRegions,
		},
	}
}
