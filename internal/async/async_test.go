package async_test

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/hibiken/asynq"
	"github.com/openkcm/common-sdk/pkg/commoncfg"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"

	"github.com/openkcm/cmk/internal/async"
	"github.com/openkcm/cmk/internal/config"
	"github.com/openkcm/cmk/internal/constants"
	"github.com/openkcm/cmk/internal/repo"
	"github.com/openkcm/cmk/internal/testutils"
)

type MockTenantTask struct{}

func (t *MockTenantTask) ProcessTask(_ context.Context, _ *asynq.Task) error {
	return nil
}

func (t *MockTenantTask) TaskType() string {
	return config.TypeHYOKSync
}

func (t *MockTenantTask) Role() constants.InternalRole {
	return constants.InternalTaskHYOKSyncRole
}

func (t *MockTenantTask) FanOutFunc() async.FanOutFunc {
	return async.TenantFanOut
}

func (t *MockTenantTask) TenantQuery() *repo.Query {
	return repo.NewQuery()
}

func defaultAsyncApp(t *testing.T, cfg *config.Config) *async.App {
	t.Helper()

	dir := t.TempDir()
	file := filepath.Join(dir, "config.yaml")
	bytes, err := json.Marshal(cfg)
	assert.NoError(t, err)

	err = os.WriteFile(file, bytes, 0o600)
	assert.NoError(t, err)

	cfg, err = config.LoadConfig(
		commoncfg.WithPaths(dir),
	)
	assert.NoError(t, err)

	app, err := async.New(cfg)
	assert.NoError(t, err)

	return app
}

func defaultRedisConfig(tlsFiles testutils.TLSFiles) config.Redis {
	return config.Redis{
		Port: "6379",
		SecretRef: commoncfg.SecretRef{
			Type: commoncfg.MTLSSecretType,
			MTLS: commoncfg.MTLS{
				Cert: commoncfg.SourceRef{
					Source: commoncfg.FileSourceValue,
					File: commoncfg.CredentialFile{
						Path:   tlsFiles.ClientCertPath,
						Format: commoncfg.BinaryFileFormat,
					},
				},
				CertKey: commoncfg.SourceRef{
					Source: commoncfg.FileSourceValue,
					File: commoncfg.CredentialFile{
						Path:   tlsFiles.ClientKeyPath,
						Format: commoncfg.BinaryFileFormat,
					},
				},
				ServerCA: &commoncfg.SourceRef{
					Source: commoncfg.FileSourceValue,
					File: commoncfg.CredentialFile{
						Path:   tlsFiles.ServerCertPath,
						Format: commoncfg.BinaryFileFormat,
					},
				},
			},
		},
		ACL: config.RedisACL{
			Enabled: true,
			Username: commoncfg.SourceRef{
				Source: commoncfg.EmbeddedSourceValue,
				Value:  "default",
			},
			Password: commoncfg.SourceRef{
				Source: commoncfg.EmbeddedSourceValue,
				Value:  "password123",
			},
		},
		Host: commoncfg.SourceRef{
			Source: commoncfg.EmbeddedSourceValue,
			Value:  "localhost",
		},
	}
}

func TestAsyncNew(t *testing.T) {
	// Generate test TLS files using testutils
	tlsFiles := testutils.CreateTLSFiles(t)
	defaultCfg := defaultRedisConfig(tlsFiles)

	tests := []struct {
		name             string
		taskQueueCfg     config.Redis
		expectError      bool
		expectedAddr     string
		expectedPassword string
		expectedUsername string
		validateTLS      bool
		validateCA       bool
		aclEnabled       bool
		expectSentinel   bool
		expectedMaster   string
		expectedAddrs    []string
		telemetryEnabled bool
	}{
		{
			name:             "Valid MTLS configuration",
			telemetryEnabled: true,
			taskQueueCfg:     defaultCfg,
			expectError:      false,
			expectedAddr:     "localhost:6379",
			expectedPassword: "password123",
			expectedUsername: "default",
			validateTLS:      true,
			validateCA:       true,
			aclEnabled:       true,
		},
		{
			name: "Valid MTLS no server CA",
			taskQueueCfg: func() config.Redis {
				cfg := defaultCfg
				cfg.SecretRef.MTLS.ServerCA = nil // Remove ServerCA

				return cfg
			}(),
			expectError:      false,
			expectedAddr:     "localhost:6379",
			expectedPassword: "password123",
			expectedUsername: "default",
			validateTLS:      true,
			validateCA:       false,
			aclEnabled:       true,
		},
		{
			name: "Valid Insecure configuration",
			taskQueueCfg: config.Redis{
				Port: "6379",
				SecretRef: commoncfg.SecretRef{
					Type: commoncfg.InsecureSecretType,
				},
				ACL: config.RedisACL{
					Enabled: true,
					Username: commoncfg.SourceRef{
						Source: commoncfg.EmbeddedSourceValue,
						Value:  "default",
					},
					Password: commoncfg.SourceRef{
						Source: commoncfg.EmbeddedSourceValue,
						Value:  "password123",
					},
				},
				Host: commoncfg.SourceRef{
					Source: commoncfg.EmbeddedSourceValue,
					Value:  "localhost",
				},
			},
			expectError:      false,
			expectedAddr:     "localhost:6379",
			expectedPassword: "password123",
			expectedUsername: "default",
			validateTLS:      false,
			validateCA:       false,
		},
		{
			name: "Valid MTLS configuration with no ACL",
			taskQueueCfg: func() config.Redis {
				cfg := defaultCfg
				cfg.ACL.Enabled = false

				return cfg
			}(),
			expectError:      false,
			expectedAddr:     "localhost:6379",
			expectedPassword: "",
			expectedUsername: "",
			validateTLS:      true,
			validateCA:       true,
			aclEnabled:       false,
		},
		{
			name: "Valid Sentinel MTLS configuration",
			taskQueueCfg: func() config.Redis {
				cfg := defaultCfg
				cfg.Sentinel = config.Sentinel{
					Enabled:    true,
					MasterName: "mymaster",
					Addresses:  []string{"sentinel-0:26379", "sentinel-1:26379", "sentinel-2:26379"},
				}

				return cfg
			}(),
			expectError:      false,
			expectedPassword: "password123",
			expectedUsername: "default",
			validateTLS:      true,
			validateCA:       true,
			aclEnabled:       true,
			expectSentinel:   true,
			expectedMaster:   "mymaster",
			expectedAddrs:    []string{"sentinel-0:26379", "sentinel-1:26379", "sentinel-2:26379"},
		},
		{
			name: "Valid Sentinel insecure configuration",
			taskQueueCfg: config.Redis{
				SecretRef: commoncfg.SecretRef{
					Type: commoncfg.InsecureSecretType,
				},
				ACL: config.RedisACL{
					Enabled: true,
					Username: commoncfg.SourceRef{
						Source: commoncfg.EmbeddedSourceValue,
						Value:  "default",
					},
					Password: commoncfg.SourceRef{
						Source: commoncfg.EmbeddedSourceValue,
						Value:  "password123",
					},
				},
				Host: commoncfg.SourceRef{
					Source: commoncfg.EmbeddedSourceValue,
					Value:  "localhost",
				},
				Sentinel: config.Sentinel{
					Enabled:    true,
					MasterName: "mymaster",
					Addresses:  []string{"sentinel-0:26379"},
				},
			},
			expectError:      false,
			expectedPassword: "password123",
			expectedUsername: "default",
			expectSentinel:   true,
			expectedMaster:   "mymaster",
			expectedAddrs:    []string{"sentinel-0:26379"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			taskQueueHost, err := commoncfg.LoadValueFromSourceRef(tt.taskQueueCfg.Host)
			require.NoError(t, err)

			// Verify sentinel/addr config via buildRedisConnOpt directly.
			connOpt := async.BuildRedisConnOpt(tt.taskQueueCfg, string(taskQueueHost), nil, "", "")
			if tt.expectSentinel {
				opt, ok := connOpt.(asynq.RedisFailoverClientOpt)
				require.True(t, ok)
				assert.Equal(t, tt.expectedMaster, opt.MasterName)
				assert.Equal(t, tt.expectedAddrs, opt.SentinelAddrs)
			} else if tt.expectedAddr != "" {
				opt, ok := connOpt.(asynq.RedisClientOpt)
				require.True(t, ok)
				assert.Equal(t, tt.expectedAddr, opt.Addr)
			}

			cfg := &config.Config{
				Scheduler: config.Scheduler{
					TaskQueue: tt.taskQueueCfg,
				},
				Telemetry: commoncfg.Telemetry{
					Metrics: commoncfg.Metric{
						Enabled: tt.telemetryEnabled,
					},
					Traces: commoncfg.Trace{
						Enabled: tt.telemetryEnabled,
					},
				},
			}

			app, err := async.New(cfg)

			if tt.expectError {
				assert.Error(t, err)
				return
			}

			require.NoError(t, err)
			require.NotNil(t, app)

			// Verify credentials and TLS from the live redis client options.
			client, ok := app.GetRedisClient().(*redis.Client)
			require.True(t, ok)
			opts := client.Options()

			assert.Equal(t, tt.expectedUsername, opts.Username)
			assert.Equal(t, tt.expectedPassword, opts.Password)

			if tt.taskQueueCfg.SecretRef.Type == commoncfg.MTLSSecretType {
				require.NotNil(t, opts.TLSConfig)
				assert.Len(t, opts.TLSConfig.Certificates, 1)
				assert.Equal(t, uint16(tls.VersionTLS12), opts.TLSConfig.MinVersion)

				ca := tt.taskQueueCfg.SecretRef.MTLS.ServerCA
				if ca != nil && ca.Source != "" {
					assert.NotNil(t, opts.TLSConfig.RootCAs)
				}
			}
		})
	}
}

func TestAsyncNewMetricsError(t *testing.T) {
	instrumentErr := errors.New("instrumentation failed") //nolint:err113
	provider := &testutils.FailingMeterProvider{Err: instrumentErr}
	originalProvider := otel.GetMeterProvider()
	t.Cleanup(func() { otel.SetMeterProvider(originalProvider) })
	otel.SetMeterProvider(provider)

	cfg := &config.Config{
		Scheduler: config.Scheduler{
			TaskQueue: defaultRedisConfig(testutils.CreateTLSFiles(t)),
		},
	}
	cfg.Telemetry.Metrics.Enabled = true

	app, err := async.New(cfg)
	assert.ErrorIs(t, err, instrumentErr)
	assert.Nil(t, app)
	assert.True(t, provider.Called.Load(), "metric creation must fail during async initialization")
}

func TestAsyncNewWithSigning(t *testing.T) {
	signingKey, trustedKey := testutils.NewMessageSigningKeys(t)
	cfg := &config.Config{
		Scheduler: config.Scheduler{
			TaskQueue: defaultRedisConfig(testutils.CreateTLSFiles(t)),
			AsyncSigning: config.AsyncSigning{
				Enabled:     true,
				SigningKey:  signingKey,
				TrustedKeys: []config.MessageKey{trustedKey},
			},
		},
	}

	app, err := async.New(cfg)
	require.NoError(t, err)
	require.NotNil(t, app)
}

func TestAsyncNewSigningConfigError(t *testing.T) {
	signingKey, _ := testutils.NewMessageSigningKeys(t)
	cfg := &config.Config{
		Scheduler: config.Scheduler{
			TaskQueue: defaultRedisConfig(testutils.CreateTLSFiles(t)),
			AsyncSigning: config.AsyncSigning{
				Enabled:    true,
				SigningKey: signingKey,
			},
		},
	}

	app, err := async.New(cfg)
	assert.Error(t, err)
	assert.Nil(t, app)
}

func TestGetFanOutOpts(t *testing.T) {
	tlsFiles := testutils.CreateTLSFiles(t)
	defaultCfg := defaultRedisConfig(tlsFiles)
	cfg := &config.Config{
		Scheduler: config.Scheduler{
			TaskQueue: defaultCfg,
			Tasks: []config.Task{
				{
					Enabled:  new(true),
					Cronspec: "* * * * *",
					TaskType: config.TypeWorkflowCleanup,
				},
				{
					Enabled:  new(true),
					Cronspec: "* * * * *",
					TaskType: config.TypeWorkflowExpire,
					FanOutTask: &config.FanOutTask{
						Enabled: false,
					},
				},
				{
					Enabled:  new(true),
					Cronspec: "* * * * *",
					TaskType: config.TypeKeystorePool,
					FanOutTask: &config.FanOutTask{
						Enabled: true,
					},
				},
				{
					Enabled:  new(true),
					Cronspec: "* * * * *",
					TaskType: config.TypeHYOKSync,
				},
			},
		},
		Database: testutils.TestDB,
		Certificates: config.Certificates{
			ValidityDays: 7,
		},
		KeystorePool: config.KeystorePool{
			SupportedRegions: []config.Region{
				{
					Name:          "test",
					TechnicalName: "test",
				},
			},
			DefaultRegion: "test",
		},
	}
	app := defaultAsyncApp(t, cfg)

	t.Run("Should return false on non existing task", func(t *testing.T) {
		ok, _ := app.GetFanOutOpts("no-fanout")
		assert.False(t, ok)
	})

	t.Run("Should return false on nil fanout", func(t *testing.T) {
		ok, _ := app.GetFanOutOpts(config.TypeWorkflowCleanup)
		assert.False(t, ok)
	})

	t.Run("Should return false on fanout disabled", func(t *testing.T) {
		ok, _ := app.GetFanOutOpts(config.TypeWorkflowCleanup)
		assert.False(t, ok)
	})

	t.Run("Should return true on fanout enabled", func(t *testing.T) {
		ok, _ := app.GetFanOutOpts(config.TypeKeystorePool)
		assert.True(t, ok)
	})
}

func TestRegisterTasks(t *testing.T) {
	tlsFiles := testutils.CreateTLSFiles(t)
	defaultCfg := defaultRedisConfig(tlsFiles)
	_, _, dbCfg := testutils.NewTestDB(t, testutils.TestDBConfig{})
	cfg := &config.Config{
		Scheduler: config.Scheduler{
			TaskQueue: defaultCfg,
			Tasks: []config.Task{
				{
					Enabled:  new(true),
					Cronspec: "* * * * *",
					TaskType: config.TypeHYOKSync,
					FanOutTask: &config.FanOutTask{
						Enabled: true,
					},
				},
			},
		},
		Database: dbCfg,
		Certificates: config.Certificates{
			ValidityDays: 7,
		},
		KeystorePool: config.KeystorePool{
			SupportedRegions: []config.Region{
				{
					Name:          "test",
					TechnicalName: "test",
				},
			},
			DefaultRegion: "test",
		},
	}
	testutils.StartRedis(t, &cfg.Scheduler)
	app := defaultAsyncApp(t, cfg)
	task := MockTenantTask{}
	app.RegisterTasks(
		t.Context(),
		[]async.TaskHandler{&task},
	)
}
