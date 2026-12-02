package testutils

import (
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/openkcm/common-sdk/pkg/commoncfg"
	"github.com/openkcm/common-sdk/pkg/commongrpc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

const (
	DefaultThrottleInterval = 5 * time.Second
)

// ServiceRegistrar registers a service with a gRPC server
type ServiceRegistrar func(*grpc.Server)

// TestRegistryConfig is a default registry config for testing purposes
var TestRegistryConfig = &commoncfg.GRPCClient{
	Enabled: true,
	Address: "localhost:9092",
	Attributes: commoncfg.GRPCClientAttributes{
		Retry: commoncfg.GRPCRetry{
			RetryableStatusCodes: []string{"UNAVAILABLE", "RESOURCE_EXHAUSTED"},
		},
	},
	SecretRef: &commoncfg.SecretRef{
		Type: commoncfg.InsecureSecretType,
	},
}

// TestSessionManagerConfig is a default session manager config for testing purposes
var TestSessionManagerConfig = &commoncfg.GRPCClient{
	Enabled: true,
	Address: "localhost:9091",
	Attributes: commoncfg.GRPCClientAttributes{
		Retry: commoncfg.GRPCRetry{
			RetryableStatusCodes: []string{"UNAVAILABLE", "RESOURCE_EXHAUSTED"},
		},
	},
	SecretRef: &commoncfg.SecretRef{
		Type: commoncfg.InsecureSecretType,
	},
}

var TestBaseConfig = commoncfg.BaseConfig{
	Logger: commoncfg.Logger{
		Format: "json",
		Level:  "info",
	},
}

// NewGRPCSuite creates a new gRPC server and client connection for testing purposes.
// Returns the server and client connection for use in tests.
func NewGRPCSuite(
	tb testing.TB,
	registrars ...ServiceRegistrar,
) (
	*grpc.Server,
	*commongrpc.DynamicClientConn,
) {
	tb.Helper()

	port, err := GetFreePortString()
	assert.NoError(tb, err)

	cfg := commoncfg.GRPCClient{
		Enabled: true,
		Address: "localhost:" + port,
	}

	grpcServer := grpc.NewServer()
	for _, register := range registrars {
		register(grpcServer)
	}

	var wg sync.WaitGroup
	wg.Add(1)

	lis, err := net.Listen("tcp", cfg.Address)
	require.NoError(tb, err)

	go func(lis net.Listener) {
		defer wg.Done()

		if err := grpcServer.Serve(lis); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			assert.NoError(tb, err)
		}
	}(lis)

	grpcClient, err := commongrpc.NewDynamicClientConn(&cfg, DefaultThrottleInterval)
	require.NoError(tb, err)

	tb.Cleanup(func() {
		grpcServer.GracefulStop()
		wg.Wait()

		err := grpcClient.Close()
		assert.NoError(tb, err)
	})

	return grpcServer, grpcClient
}
