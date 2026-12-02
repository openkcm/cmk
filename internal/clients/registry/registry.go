package registry

import (
	"io"
	"time"

	"github.com/openkcm/common-sdk/pkg/commoncfg"
	"github.com/openkcm/common-sdk/pkg/commongrpc"

	mappinggrpcv1 "github.com/openkcm/api-sdk/proto/kms/api/cmk/registry/mapping/v1"
	tenantgrpcv1 "github.com/openkcm/api-sdk/proto/kms/api/cmk/registry/tenant/v1"
	tenantconfigv1 "github.com/openkcm/api-sdk/proto/kms/api/cmk/registry/tenant_config/v1"

	"github.com/openkcm/cmk/internal/clients/registry/systems"
	"github.com/openkcm/cmk/internal/config"
)

const (
	DefaultThrottleInterval = 5 * time.Second
)

type Service interface {
	io.Closer

	System() systems.ServiceClient
	Tenant() tenantgrpcv1.ServiceClient
	Mapping() mappinggrpcv1.ServiceClient
	TenantConfig() tenantconfigv1.ServiceClient
}

type service struct {
	system       systems.ServiceClient
	tenant       tenantgrpcv1.ServiceClient
	mapping      mappinggrpcv1.ServiceClient
	tenantConfig tenantconfigv1.ServiceClient

	grpcConn *commongrpc.DynamicClientConn
}

func NewService(rg *commoncfg.GRPCClient, systemContext config.System) (Service, error) {
	conn, err := commongrpc.NewDynamicClientConn(rg, DefaultThrottleInterval)
	if err != nil {
		return nil, err
	}

	sysClient, err := systems.NewSystemsClient(conn, systemContext)
	if err != nil {
		_ = conn.Close()

		return nil, err
	}

	tenantClient := tenantgrpcv1.NewServiceClient(conn)

	mappingClient := mappinggrpcv1.NewServiceClient(conn)

	tenantConfigClient := tenantconfigv1.NewServiceClient(conn)

	return &service{
		system:       sysClient,
		tenant:       tenantClient,
		mapping:      mappingClient,
		tenantConfig: tenantConfigClient,
		grpcConn:     conn,
	}, nil
}

func (rs *service) System() systems.ServiceClient {
	return rs.system
}

func (rs *service) Tenant() tenantgrpcv1.ServiceClient {
	return rs.tenant
}

func (rs *service) Mapping() mappinggrpcv1.ServiceClient {
	return rs.mapping
}

func (rs *service) TenantConfig() tenantconfigv1.ServiceClient {
	return rs.tenantConfig
}

func (rs *service) Close() error {
	return rs.grpcConn.Close()
}
