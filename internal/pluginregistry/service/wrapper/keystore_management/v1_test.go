package keystore_management_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/structpb"

	grpccommonv1 "github.com/openkcm/plugin-sdk/proto/plugin/keystore/common/v1"
	grpckeystoremanagementv1 "github.com/openkcm/plugin-sdk/proto/plugin/keystore/management/v1"

	"github.com/openkcm/cmk/internal/pluginregistry/service/api/keystoremanagement"
	keystoremanagementwrapper "github.com/openkcm/cmk/internal/pluginregistry/service/wrapper/keystore_management"
)

type fakePluginClient struct {
	grpckeystoremanagementv1.KeystoreProviderClient

	createResp   *grpckeystoremanagementv1.CreateKeystoreResponse
	statusResp   *grpckeystoremanagementv1.GetKeystoreStatusResponse
	finalizeResp *grpckeystoremanagementv1.FinalizeKeystoreSetupResponse
	finalizeReq  *grpckeystoremanagementv1.FinalizeKeystoreSetupRequest
}

func (f *fakePluginClient) CreateKeystore(
	_ context.Context, _ *grpckeystoremanagementv1.CreateKeystoreRequest, _ ...grpc.CallOption,
) (*grpckeystoremanagementv1.CreateKeystoreResponse, error) {
	return f.createResp, nil
}

func (f *fakePluginClient) GetKeystoreStatus(
	_ context.Context, _ *grpckeystoremanagementv1.GetKeystoreStatusRequest, _ ...grpc.CallOption,
) (*grpckeystoremanagementv1.GetKeystoreStatusResponse, error) {
	return f.statusResp, nil
}

func (f *fakePluginClient) FinalizeKeystoreSetup(
	_ context.Context, in *grpckeystoremanagementv1.FinalizeKeystoreSetupRequest, _ ...grpc.CallOption,
) (*grpckeystoremanagementv1.FinalizeKeystoreSetupResponse, error) {
	f.finalizeReq = in
	return f.finalizeResp, nil
}

func newV1(fake *fakePluginClient) *keystoremanagementwrapper.V1 {
	// Keyed to satisfy govet; modernize's counter-suggestion (drop the key) trips govet's unkeyed check.
	//nolint:modernize
	return &keystoremanagementwrapper.V1{
		KeystoreProviderPluginClient: grpckeystoremanagementv1.KeystoreProviderPluginClient{
			KeystoreProviderClient: fake,
		},
	}
}

func TestV1_CreateKeystore_MapsStatusAndAccountID(t *testing.T) {
	accountID := "acc-1"
	fake := &fakePluginClient{
		createResp: &grpckeystoremanagementv1.CreateKeystoreResponse{
			Status:    grpckeystoremanagementv1.KeystoreCreationStatus_KEYSTORE_CREATION_STATUS_PENDING_ACTIVATION.Enum(),
			AccountId: &accountID,
		},
	}
	v1 := newV1(fake)

	resp, err := v1.CreateKeystore(t.Context(), &keystoremanagement.CreateKeystoreRequest{})
	require.NoError(t, err)
	assert.Equal(t, keystoremanagement.KeystoreStatusPending, resp.Status)
	assert.Equal(t, accountID, resp.AccountID)
}

func TestV1_CreateKeystore_MapsRoleManagementConfig(t *testing.T) {
	accessData, err := structpb.NewStruct(map[string]any{"roleArn": "arn:test"})
	require.NoError(t, err)
	fake := &fakePluginClient{
		createResp: &grpckeystoremanagementv1.CreateKeystoreResponse{
			Status: grpckeystoremanagementv1.KeystoreCreationStatus_KEYSTORE_CREATION_STATUS_ACTIVE.Enum(),
			RoleManagementConfig: &grpckeystoremanagementv1.ManagementConfig{
				LocalityId: "eu-1",
				CommonName: "cn.test",
				AccessData: &grpccommonv1.KeystoreInstanceConfig{Values: accessData},
			},
			KeyManagementConfig: &grpckeystoremanagementv1.ManagementConfig{
				LocalityId: "eu-1",
				CommonName: "key.cn.test",
				AccessData: &grpccommonv1.KeystoreInstanceConfig{Values: accessData},
			},
			SupportedRegions: []*grpckeystoremanagementv1.SupportedRegion{
				{Name: "Europe", TechnicalName: "eu-1"},
			},
		},
	}
	v1 := newV1(fake)

	resp, err := v1.CreateKeystore(t.Context(), &keystoremanagement.CreateKeystoreRequest{})
	require.NoError(t, err)
	assert.Equal(t, keystoremanagement.KeystoreStatusActive, resp.Status)
	assert.Equal(t, "cn.test", resp.RoleManagementConfig.CommonName)
	assert.Equal(t, "arn:test", resp.RoleManagementConfig.AccessData.Values["roleArn"])
	assert.Equal(t, "key.cn.test", resp.KeyManagementConfig.CommonName)
	require.Len(t, resp.SupportedRegions, 1)
	assert.Equal(t, "eu-1", resp.SupportedRegions[0].TechnicalName)
}

func TestV1_GetKeystoreStatus(t *testing.T) {
	tests := []struct {
		name string
		grpc grpckeystoremanagementv1.KeystoreCreationStatus
		want keystoremanagement.KeystoreStatus
	}{
		{"active", grpckeystoremanagementv1.KeystoreCreationStatus_KEYSTORE_CREATION_STATUS_ACTIVE, keystoremanagement.KeystoreStatusActive},
		{"pending", grpckeystoremanagementv1.KeystoreCreationStatus_KEYSTORE_CREATION_STATUS_PENDING_ACTIVATION, keystoremanagement.KeystoreStatusPending},
		{"failed", grpckeystoremanagementv1.KeystoreCreationStatus_KEYSTORE_CREATION_STATUS_FAILED, keystoremanagement.KeystoreStatusFailed},
		{"unspecified", grpckeystoremanagementv1.KeystoreCreationStatus_KEYSTORE_CREATION_STATUS_UNSPECIFIED, keystoremanagement.KeystoreStatusUnspecified},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakePluginClient{
				statusResp: &grpckeystoremanagementv1.GetKeystoreStatusResponse{Status: tt.grpc.Enum()},
			}
			v1 := newV1(fake)

			resp, err := v1.GetKeystoreStatus(t.Context(), &keystoremanagement.GetKeystoreStatusRequest{AccountID: "acc-1"})
			require.NoError(t, err)
			assert.Equal(t, tt.want, resp.Status)
		})
	}
}

func TestV1_FinalizeKeystoreSetup(t *testing.T) {
	accessData, err := structpb.NewStruct(map[string]any{"roleArn": "arn:fin"})
	require.NoError(t, err)
	fake := &fakePluginClient{
		finalizeResp: &grpckeystoremanagementv1.FinalizeKeystoreSetupResponse{
			Status: grpckeystoremanagementv1.KeystoreCreationStatus_KEYSTORE_CREATION_STATUS_ACTIVE.Enum(),
			RoleManagementConfig: &grpckeystoremanagementv1.ManagementConfig{
				CommonName: "fin.cn",
				AccessData: &grpccommonv1.KeystoreInstanceConfig{Values: accessData},
			},
			KeyManagementConfig: &grpckeystoremanagementv1.ManagementConfig{
				CommonName: "fin.key.cn",
				AccessData: &grpccommonv1.KeystoreInstanceConfig{Values: accessData},
			},
			SupportedRegions: []*grpckeystoremanagementv1.SupportedRegion{
				{Name: "US", TechnicalName: "us-1"},
			},
		},
	}
	v1 := newV1(fake)

	resp, err := v1.FinalizeKeystoreSetup(t.Context(), &keystoremanagement.FinalizeKeystoreSetupRequest{
		AccountID: "acc-1",
		Values:    map[string]any{"k": "v"},
	})
	require.NoError(t, err)
	assert.Equal(t, keystoremanagement.KeystoreStatusActive, resp.Status)
	assert.Equal(t, "fin.cn", resp.RoleManagementConfig.CommonName)
	assert.Equal(t, "arn:fin", resp.RoleManagementConfig.AccessData.Values["roleArn"])
	require.Len(t, resp.SupportedRegions, 1)
	assert.Equal(t, "us-1", resp.SupportedRegions[0].TechnicalName)

	// The account id and values are forwarded to the plugin.
	require.NotNil(t, fake.finalizeReq)
	assert.Equal(t, "acc-1", fake.finalizeReq.GetAccountId())
	assert.Equal(t, "v", fake.finalizeReq.GetValues().GetFields()["k"].GetStringValue())
}
