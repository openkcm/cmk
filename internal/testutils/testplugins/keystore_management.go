package testplugins

import (
	"context"

	"github.com/google/uuid"
	"github.com/openkcm/plugin-sdk/api"

	"github.com/openkcm/cmk/internal/pluginregistry/service/api/common"
	"github.com/openkcm/cmk/internal/pluginregistry/service/api/keystoremanagement"
	servicewrapper "github.com/openkcm/cmk/internal/pluginregistry/service/wrapper"
)

type TestKeystoreManagement struct {
	renewErr error
}

var _ keystoremanagement.KeystoreManagement = (*TestKeystoreManagement)(nil)

func NewTestKeystoreManagement() *TestKeystoreManagement {
	return &TestKeystoreManagement{}
}

// WithRenewError makes RenewKeystore return err.
func (s *TestKeystoreManagement) WithRenewError(err error) *TestKeystoreManagement {
	s.renewErr = err
	return s
}

func (s *TestKeystoreManagement) ServiceInfo() api.Info {
	return testInfo{
		configuredType: servicewrapper.KeystoreManagementType,
	}
}

func (s *TestKeystoreManagement) CreateKeystore(
	_ context.Context,
	_ *keystoremanagement.CreateKeystoreRequest,
) (*keystoremanagement.CreateKeystoreResponse, error) {
	return &keystoremanagement.CreateKeystoreResponse{
		RoleManagementConfig: keystoremanagement.ManagementConfig{
			LocalityID: "test-uuid",
			CommonName: "default.kms.test",
			AccessData: common.KeystoreConfig{
				Values: map[string]any{
					"accountId": "mock-account",
					"userId":    "mock-user",
					"random":    uuid.NewString(),
				},
			},
		},
	}, nil
}

func (s *TestKeystoreManagement) DeleteKeystore(
	_ context.Context,
	_ *keystoremanagement.DeleteKeystoreRequest,
) (*keystoremanagement.DeleteKeystoreResponse, error) {
	return &keystoremanagement.DeleteKeystoreResponse{}, nil
}

func (s *TestKeystoreManagement) GrantTrust(
	_ context.Context,
	req *keystoremanagement.GrantTrustRequest,
) (*keystoremanagement.GrantTrustResponse, error) {
	return &keystoremanagement.GrantTrustResponse{
		AccessData: common.KeystoreConfig{
			Values: map[string]any{
				"accountId":      "mock-account",
				"trustedSubject": req.Subject,
				"trustedRegion":  req.Region,
				"random":         uuid.NewString(),
			},
		},
	}, nil
}

func (s *TestKeystoreManagement) RemoveTrust(
	_ context.Context,
	_ *keystoremanagement.RemoveTrustRequest,
) (*keystoremanagement.RemoveTrustResponse, error) {
	return &keystoremanagement.RemoveTrustResponse{}, nil
}

func (s *TestKeystoreManagement) RenewKeystore(
	_ context.Context,
	_ *keystoremanagement.RenewKeystoreRequest,
) (*keystoremanagement.RenewKeystoreResponse, error) {
	if s.renewErr != nil {
		return nil, s.renewErr
	}
	return &keystoremanagement.RenewKeystoreResponse{}, nil
}

func (s *TestKeystoreManagement) GetKeystoreStatus(
	_ context.Context,
	_ *keystoremanagement.GetKeystoreStatusRequest,
) (*keystoremanagement.GetKeystoreStatusResponse, error) {
	return &keystoremanagement.GetKeystoreStatusResponse{
		Status: keystoremanagement.KeystoreStatusActive,
	}, nil
}

func (s *TestKeystoreManagement) FinalizeKeystoreSetup(
	_ context.Context,
	_ *keystoremanagement.FinalizeKeystoreSetupRequest,
) (*keystoremanagement.FinalizeKeystoreSetupResponse, error) {
	return &keystoremanagement.FinalizeKeystoreSetupResponse{
		Status: keystoremanagement.KeystoreStatusActive,
		RoleManagementConfig: keystoremanagement.ManagementConfig{
			LocalityID: "test-uuid",
			CommonName: "default.kms.test",
			AccessData: common.KeystoreConfig{
				Values: map[string]any{
					"accountId": "mock-account",
					"userId":    "mock-user",
					"random":    uuid.NewString(),
				},
			},
		},
	}, nil
}
