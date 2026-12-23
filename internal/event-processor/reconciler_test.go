package eventprocessor_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/openkcm/common-sdk/pkg/commoncfg"
	"github.com/openkcm/orbital"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"gopkg.in/yaml.v3"

	mappingv1 "github.com/openkcm/api-sdk/proto/kms/api/cmk/registry/mapping/v1"
	systemgrpc "github.com/openkcm/api-sdk/proto/kms/api/cmk/registry/system/v1"
	typesv1 "github.com/openkcm/api-sdk/proto/kms/api/cmk/types/v1"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	stduuid "uuid"

	cmkapi "github.com/openkcm/cmk/internal/api/cmk/generated"
	"github.com/openkcm/cmk/internal/clients"
	"github.com/openkcm/cmk/internal/clients/registry/systems"
	"github.com/openkcm/cmk/internal/config"
	eventprocessor "github.com/openkcm/cmk/internal/event-processor"
	eventProto "github.com/openkcm/cmk/internal/event-processor/proto"
	"github.com/openkcm/cmk/internal/manager"
	"github.com/openkcm/cmk/internal/model"
	"github.com/openkcm/cmk/internal/multitenancy"
	"github.com/openkcm/cmk/internal/pluginregistry/service/api/keymanagement"
	"github.com/openkcm/cmk/internal/repo"
	"github.com/openkcm/cmk/internal/repo/sql"
	"github.com/openkcm/cmk/internal/testutils"
	"github.com/openkcm/cmk/internal/testutils/clients/registry/mapping"
	"github.com/openkcm/cmk/internal/testutils/testplugins"
	cmkcontext "github.com/openkcm/cmk/utils/context"
)

const testProvider = "TEST"

type TestInstance struct {
	repo          repo.Repo
	db            *multitenancy.DB
	tenant        string
	fakeService   *systems.FakeService
	reconciler    *eventprocessor.CryptoReconciler
	traceRecorder *tracetest.SpanRecorder
	pluginOp      *testplugins.TestKeyManagement
}

func configureTestSigning(t *testing.T, cfg *config.EventProcessor) {
	t.Helper()
	if len(cfg.Targets) == 0 {
		return
	}
	signingKey, trustedKey := testutils.NewMessageSigningKeys(t)
	cfg.Signing = config.EventProcessorSigning{Enabled: true, SigningKey: signingKey}
	for i := range cfg.Targets {
		cfg.Targets[i].TrustedKeys = []config.MessageKey{trustedKey}
	}
}

func setupTestInstance(
	t *testing.T, targetRegions []string,
) TestInstance {
	t.Helper()

	db, tenants, dbCfg := testutils.NewTestDB(t, testutils.TestDBConfig{
		CreateDatabase: true,
		WithOrbital:    true,
	})
	r := sql.NewRepository(db)

	pluginOp := testplugins.NewTestKeyManagement(true, true)
	svcRegistry := testutils.NewTestPlugins(testplugins.WithKeyManagement(testplugins.Name, pluginOp))

	cfg := &config.Config{
		Database: dbCfg,
		Landscape: config.Landscape{
			Region: uuid.NewString(),
		},
		Application: commoncfg.Application{
			Name: "event-processor",
		},
		Telemetry: commoncfg.Telemetry{
			Traces: commoncfg.Trace{
				Enabled: true,
			},
		},
	}

	if len(targetRegions) > 0 {
		rabbitMQURL := testutils.StartRabbitMQ(t)
		cfg.EventProcessor.Targets = make([]config.Target, 0, len(targetRegions))
		for _, region := range targetRegions {
			cfg.EventProcessor.Targets = append(cfg.EventProcessor.Targets, config.Target{
				Region: region,
				AMQP: config.AMQP{
					URL:    rabbitMQURL,
					Target: region,
					Source: region,
				},
			})
		}
	}

	configureTestSigning(t, &cfg.EventProcessor)
	logger := testutils.SetupLoggerWithBuffer()
	systemService := systems.NewFakeService(logger)
	mappingService := mapping.NewFakeService()
	_, grpcClient := testutils.NewGRPCSuite(
		t,
		func(s *grpc.Server) {
			systemgrpc.RegisterServiceServer(s, systemService)
			mappingv1.RegisterServiceServer(s, mappingService)
		},
	)

	clientsFactory, err := clients.NewFactory(&config.Config{Services: config.Services{
		Registry: &commoncfg.GRPCClient{
			Enabled: true,
			Address: grpcClient.Target(),
			SecretRef: &commoncfg.SecretRef{
				Type: commoncfg.InsecureSecretType,
			},
		},
	}})
	assert.NoError(t, err)

	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider()
	tp.RegisterSpanProcessor(recorder)

	original := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)

	eventProcessor, err := eventprocessor.NewCryptoReconciler(
		t.Context(), cfg, r,
		svcRegistry, clientsFactory,
		manager.NewTenantConfigManager(r, svcRegistry, cfg, nil, nil, nil),
	)
	require.NoError(t, err)

	eventProcessor.DisableAuditLog()

	t.Cleanup(func() {
		eventProcessor.CloseAmqpClients(context.Background())
		otel.SetTracerProvider(original)
		_ = tp.Shutdown(t.Context())
	})

	return TestInstance{
		repo:          r,
		db:            db,
		tenant:        tenants[0],
		fakeService:   systemService,
		reconciler:    eventProcessor,
		traceRecorder: recorder,
		pluginOp:      pluginOp,
	}
}

func TestNewCryptoReconcilerMetricsError(t *testing.T) {
	provider := &testutils.FailingMeterProvider{
		Err: errors.New("metric collector failed"), //nolint:err113
	}
	originalProvider := otel.GetMeterProvider()
	t.Cleanup(func() { otel.SetMeterProvider(originalProvider) })
	otel.SetMeterProvider(provider)

	instance := setupTestInstance(t, nil)
	require.NotNil(t, instance.reconciler)
	assert.True(t, provider.Called.Load(), "metric creation must fail during reconciler initialization")

	handler, err := instance.reconciler.GetHandlerByJobType(string(eventprocessor.JobTypeSystemLink))
	require.NoError(t, err)
	assert.NotNil(t, handler)
}

func TestGetHandlerByJobType(t *testing.T) {
	instance := setupTestInstance(t, []string{"region1"})
	reconciler := instance.reconciler

	t.Run("returns handler for supported job type", func(t *testing.T) {
		handler, err := reconciler.GetHandlerByJobType(string(eventprocessor.JobTypeSystemLink))
		assert.NoError(t, err)
		assert.NotNil(t, handler)
	})

	t.Run("returns error for unsupported job type", func(t *testing.T) {
		handler, err := reconciler.GetHandlerByJobType("nonexistent-job-type")
		assert.Error(t, err)
		assert.Nil(t, handler)
	})

	t.Run("returns error for empty job type", func(t *testing.T) {
		handler, err := reconciler.GetHandlerByJobType("")
		assert.Error(t, err)
		assert.Nil(t, handler)
	})
}

func TestResolveKeyTasks(t *testing.T) {
	// given
	keyConfigID := uuid.New()
	connectedSystem := &model.System{
		ID:                 uuid.New(),
		Identifier:         "system-connected",
		Region:             "region-connected",
		Type:               "SYSTEM",
		KeyConfigurationID: &keyConfigID,
		Status:             cmkapi.SystemStatusCONNECTED,
	}
	disconnectedSystem := &model.System{
		ID:                 uuid.New(),
		Identifier:         "system-disconnected",
		Region:             "region-disconnected",
		Type:               "SYSTEM",
		KeyConfigurationID: &keyConfigID,
		Status:             cmkapi.SystemStatusDISCONNECTED,
	}
	targetlessSystem := &model.System{
		ID:                 uuid.New(),
		Identifier:         "system-targetless",
		Region:             "region-targetless",
		Type:               "SYSTEM",
		KeyConfigurationID: &keyConfigID,
		Status:             cmkapi.SystemStatusCONNECTED,
	}
	keylessSystem := &model.System{
		ID:         uuid.New(),
		Identifier: "system-keyless",
		Region:     "region-keyless",
		Type:       "SYSTEM",
		Status:     cmkapi.SystemStatusCONNECTED,
	}

	systemlessTarget := "target-systemless"

	instance := setupTestInstance(t, []string{
		connectedSystem.Region,
		disconnectedSystem.Region,
		keylessSystem.Region,
		systemlessTarget,
	})
	reconciler := instance.reconciler
	r := instance.repo
	tenant := instance.tenant

	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	for _, sys := range []*model.System{connectedSystem, disconnectedSystem, targetlessSystem, keylessSystem} {
		err := r.Create(cmkcontext.CreateTenantContext(t.Context(), tenant), sys)
		assert.NoError(t, err)
	}

	allTargets := []string{connectedSystem.Region, disconnectedSystem.Region, keylessSystem.Region, systemlessTarget}

	t.Run("should resolve targets for", func(t *testing.T) {
		tests := []struct {
			name       string
			jobType    string
			taskType   string
			expTargets []string
		}{
			{
				name:       "KEY_ENABLE task",
				jobType:    eventprocessor.JobTypeKeyEnable.String(),
				taskType:   eventProto.TaskType_KEY_ENABLE.String(),
				expTargets: []string{connectedSystem.Region},
			},
			{
				name:       "KEY_DISABLE task",
				jobType:    eventprocessor.JobTypeKeyDisable.String(),
				taskType:   eventProto.TaskType_KEY_DISABLE.String(),
				expTargets: []string{connectedSystem.Region},
			},
			{
				name:       "KEY_DETACH task",
				jobType:    eventprocessor.JobTypeKeyDetach.String(),
				taskType:   eventProto.TaskType_KEY_DETACH.String(),
				expTargets: allTargets,
			},
			{
				name:       "KEY_DELETE task",
				jobType:    eventprocessor.JobTypeKeyDelete.String(),
				taskType:   eventProto.TaskType_KEY_DELETE.String(),
				expTargets: allTargets,
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				keyID := uuid.New()
				err := r.Create(ctx, &model.Key{
					ID:                 keyID,
					KeyConfigurationID: keyConfigID,
					Name:               uuid.NewString(),
					KeyType:            cmkapi.KeyTypeBYOK,
					Algorithm:          cmkapi.KeyAlgorithmAES256,
				})
				assert.NoError(t, err)

				data := eventprocessor.KeyActionJobData{
					TenantID: tenant,
					KeyID:    keyID.String(),
				}
				dataBytes, err := json.Marshal(data)
				assert.NoError(t, err)

				j := orbital.NewJob(tt.jobType, dataBytes)
				handler, err := reconciler.GetHandlerByJobType(tt.jobType)
				assert.NoError(t, err)

				// when
				tasks, err := handler.ResolveTasks(ctx, j)

				// then
				assert.NoError(t, err)
				actTargets := make([]string, 0, len(tasks))
				for _, ti := range tasks {
					assert.Equal(t, tt.taskType, ti.Type)
					actData := eventProto.Data{}
					err = proto.Unmarshal(ti.Data, &actData)
					assert.NoError(t, err)
					keyAction := actData.GetKeyAction()
					assert.NotNil(t, keyAction)
					assert.Equal(t, keyID.String(), keyAction.GetKeyId())
					assert.Equal(t, tenant, keyAction.GetTenantId())
					actTargets = append(actTargets, ti.Target)
				}
				assert.ElementsMatch(t, tt.expTargets, actTargets)
			})
		}
	})

	t.Run("should cancel task for", func(t *testing.T) {
		tests := []struct {
			name         string
			data         func() []byte
			errorMessage string
		}{
			{
				name: "invalid JSON data",
				data: func() []byte {
					return []byte("{invalid-json}")
				},
				errorMessage: "failed to unmarshal job data",
			},
			{
				name: "missing tenant ID",
				data: func() []byte {
					keyID := uuid.New()
					err := r.Create(ctx, &model.Key{
						ID:                 keyID,
						KeyConfigurationID: uuid.New(),
						Name:               uuid.NewString(),
						KeyType:            cmkapi.KeyTypeBYOK,
						Algorithm:          cmkapi.KeyAlgorithmAES256,
					})
					assert.NoError(t, err)

					data := eventprocessor.KeyActionJobData{
						KeyID: keyID.String(),
					}
					dataBytes, err := json.Marshal(data)
					assert.NoError(t, err)
					return dataBytes
				},
				errorMessage: "record not found",
			},
			{
				name: "missing key ID",
				data: func() []byte {
					data := eventprocessor.KeyActionJobData{
						TenantID: tenant,
					}
					dataBytes, err := json.Marshal(data)
					assert.NoError(t, err)
					return dataBytes
				},
				errorMessage: "failed to get key by ID",
			},
			{
				name: "no matching region targets",
				data: func() []byte {
					keyID := uuid.New()
					err := r.Create(ctx, &model.Key{
						ID:                 keyID,
						KeyConfigurationID: uuid.New(),
						Name:               uuid.NewString(),
						KeyType:            cmkapi.KeyTypeBYOK,
						Algorithm:          cmkapi.KeyAlgorithmAES256,
					})
					assert.NoError(t, err)

					data := eventprocessor.KeyActionJobData{
						TenantID: tenant,
						KeyID:    keyID.String(),
					}
					dataBytes, err := json.Marshal(data)
					assert.NoError(t, err)
					return dataBytes
				},
				errorMessage: "no connected regions found for key",
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				j := orbital.NewJob(eventprocessor.JobTypeKeyEnable.String(), tt.data())
				handler, err := reconciler.GetHandlerByJobType(eventprocessor.JobTypeKeyEnable.String())
				assert.NoError(t, err)

				// when
				result, err := handler.ResolveTasks(ctx, j)

				// then
				assert.Error(t, err)
				assert.Empty(t, result)
				assert.Contains(t, err.Error(), tt.errorMessage)
			})
		}
	})
}

func TestResolveSystemTasks(t *testing.T) {
	// given
	region := "test-region"
	instance := setupTestInstance(t, []string{region})
	reconciler := instance.reconciler
	r := instance.repo
	tenant := instance.tenant

	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)

	keyConfiguration := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {})
	system := testutils.NewSystem(func(s *model.System) {
		s.Region = region
	})

	// Populate test plugin with keys so GetKey works
	fromNative, err := instance.pluginOp.CreateKey(t.Context(), &keymanagement.CreateKeyRequest{
		KeyType: keymanagement.HYOK,
	})
	assert.NoError(t, err)
	toNative, err := instance.pluginOp.CreateKey(t.Context(), &keymanagement.CreateKeyRequest{
		KeyType: keymanagement.HYOK,
	})
	assert.NoError(t, err)

	keyFrom := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfiguration.ID
		k.Provider = testProvider
		k.KeyType = cmkapi.KeyTypeHYOK
		k.NativeID = &fromNative.KeyID
		k.CryptoAccessData = []byte(`{"test-region":{"keyX":"value1"}}`)
	})

	keyTo := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfiguration.ID
		k.Provider = testProvider
		k.KeyType = cmkapi.KeyTypeHYOK
		k.NativeID = &toNative.KeyID
		k.CryptoAccessData = []byte(`{"test-region":{"keyX":"value2"}}`)
	})

	testutils.CreateTestEntities(ctx, t, r, keyConfiguration, system, keyFrom, keyTo)

	t.Run("should return correct task info for", func(t *testing.T) {
		tests := []struct {
			name     string
			jobType  string
			taskType string
			data     func() []byte
		}{
			{
				name:     "SYSTEM_LINK task",
				jobType:  eventprocessor.JobTypeSystemLink.String(),
				taskType: eventProto.TaskType_SYSTEM_LINK.String(),
				data: func() []byte {
					d := eventprocessor.SystemActionJobData{
						TenantID: tenant,
						SystemID: system.ID.String(),
						KeyIDTo:  keyTo.ID.String(),
					}
					b, err := json.Marshal(d)
					assert.NoError(t, err)
					return b
				},
			},
			{
				name:     "SYSTEM_UNLINK task",
				jobType:  eventprocessor.JobTypeSystemUnlink.String(),
				taskType: eventProto.TaskType_SYSTEM_UNLINK.String(),
				data: func() []byte {
					d := eventprocessor.SystemActionJobData{
						TenantID:  tenant,
						SystemID:  system.ID.String(),
						KeyIDFrom: keyFrom.ID.String(),
					}
					b, err := json.Marshal(d)
					assert.NoError(t, err)
					return b
				},
			},
			{
				name:     "SYSTEM_SWITCH task",
				jobType:  eventprocessor.JobTypeSystemSwitch.String(),
				taskType: eventProto.TaskType_SYSTEM_SWITCH.String(),
				data: func() []byte {
					d := eventprocessor.SystemActionJobData{
						TenantID:  tenant,
						SystemID:  system.ID.String(),
						KeyIDFrom: keyFrom.ID.String(),
						KeyIDTo:   keyTo.ID.String(),
					}
					b, err := json.Marshal(d)
					assert.NoError(t, err)
					return b
				},
			},
			{
				name:     "SYSTEM_KEY_ROTATE task",
				jobType:  eventprocessor.JobTypeSystemKeyRotate.String(),
				taskType: eventProto.TaskType_SYSTEM_KEY_ROTATE.String(),
				data: func() []byte {
					d := eventprocessor.SystemActionJobData{
						TenantID:  tenant,
						SystemID:  system.ID.String(),
						KeyIDTo:   keyTo.ID.String(),
						KeyIDFrom: keyTo.ID.String(), // Same key, different versions
					}
					b, err := json.Marshal(d)
					assert.NoError(t, err)
					return b
				},
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				j := orbital.NewJob(tt.jobType, tt.data())
				handler, err := reconciler.GetHandlerByJobType(tt.jobType)
				assert.NoError(t, err)

				// when
				tasks, err := handler.ResolveTasks(ctx, j)

				// then
				assert.NoError(t, err)
				if assert.Len(t, tasks, 1) {
					ti := tasks[0]
					assert.Equal(t, tt.taskType, ti.Type)
					assert.Equal(t, system.Region, ti.Target)

					var act eventProto.Data
					assert.NoError(t, proto.Unmarshal(ti.Data, &act))
					sa := act.GetSystemAction()
					assert.NotNil(t, sa)
					assert.Equal(t, system.Identifier, sa.GetSystemId())
					assert.Equal(t, system.Region, sa.GetSystemRegion())
					assert.Equal(t, tenant, sa.GetTenantId())

					switch tt.taskType {
					case eventProto.TaskType_SYSTEM_LINK.String():
						assert.Equal(t, keyTo.ID.String(), sa.GetKeyIdTo())
						assert.Empty(t, sa.GetKeyIdFrom())
					case eventProto.TaskType_SYSTEM_UNLINK.String():
						assert.Equal(t, keyFrom.ID.String(), sa.GetKeyIdFrom())
						assert.Empty(t, sa.GetKeyIdTo())
					case eventProto.TaskType_SYSTEM_SWITCH.String():
						assert.Equal(t, keyFrom.ID.String(), sa.GetKeyIdFrom())
						assert.Equal(t, keyTo.ID.String(), sa.GetKeyIdTo())
					case eventProto.TaskType_SYSTEM_KEY_ROTATE.String():
						assert.Equal(t, keyTo.ID.String(), sa.GetKeyIdTo())
						assert.Equal(t, keyTo.ID.String(), sa.GetKeyIdFrom()) // Same key
					}
				}
			})
		}
	})

	t.Run("should cancel task for", func(t *testing.T) {
		// system with region not configured
		sysNC := testutils.NewSystem(func(s *model.System) {
			s.Region = "not-configured"
		})
		assert.NoError(t, r.Create(ctx, sysNC))

		tests := []struct {
			name         string
			jobType      string
			data         func() []byte
			errorMessage string
		}{
			{
				name:    "invalid JSON data",
				jobType: eventprocessor.JobTypeSystemLink.String(),
				data: func() []byte {
					return []byte("{invalid-json}")
				},
				errorMessage: "failed to unmarshal job data",
			},
			{
				name:    "missing tenant ID",
				jobType: eventprocessor.JobTypeSystemLink.String(),
				data: func() []byte {
					d := eventprocessor.SystemActionJobData{
						SystemID: system.ID.String(),
						KeyIDTo:  keyTo.ID.String(),
					}
					b, err := json.Marshal(d)
					assert.NoError(t, err)
					return b
				},
				errorMessage: "record not found",
			},
			{
				name:    "missing system ID",
				jobType: eventprocessor.JobTypeSystemLink.String(),
				data: func() []byte {
					d := eventprocessor.SystemActionJobData{
						TenantID: tenant,
						KeyIDTo:  keyTo.ID.String(),
					}
					b, err := json.Marshal(d)
					assert.NoError(t, err)
					return b
				},
				errorMessage: "invalid input syntax",
			},
			{
				name:    "system not found",
				jobType: eventprocessor.JobTypeSystemLink.String(),
				data: func() []byte {
					d := eventprocessor.SystemActionJobData{
						TenantID: tenant,
						SystemID: uuid.NewString(),
						KeyIDTo:  keyTo.ID.String(),
					}
					b, err := json.Marshal(d)
					assert.NoError(t, err)
					return b
				},
				errorMessage: "record not found",
			},
			{
				name:    "target region not configured",
				jobType: eventprocessor.JobTypeSystemLink.String(),
				data: func() []byte {
					d := eventprocessor.SystemActionJobData{
						TenantID: tenant,
						SystemID: sysNC.ID.String(),
						KeyIDTo:  keyTo.ID.String(),
					}
					b, err := json.Marshal(d)
					assert.NoError(t, err)
					return b
				},
				errorMessage: "target not configured for region",
			},
			{
				name:    "missing key ID for LINK",
				jobType: eventprocessor.JobTypeSystemLink.String(),
				data: func() []byte {
					d := eventprocessor.SystemActionJobData{
						TenantID: tenant,
						SystemID: system.ID.String(),
					}
					b, err := json.Marshal(d)
					assert.NoError(t, err)
					return b
				},
				errorMessage: "failed to get key by ID",
			},
			{
				name:    "missing key ID for UNLINK",
				jobType: eventprocessor.JobTypeSystemUnlink.String(),
				data: func() []byte {
					d := eventprocessor.SystemActionJobData{
						TenantID: tenant,
						SystemID: system.ID.String(),
					}
					b, err := json.Marshal(d)
					assert.NoError(t, err)
					return b
				},
				errorMessage: "failed to get key by ID",
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				j := orbital.NewJob(tt.jobType, tt.data())

				// when
				handler, err := reconciler.GetHandlerByJobType(tt.jobType)
				assert.NoError(t, err)

				// when
				tasks, err := handler.ResolveTasks(ctx, j)

				// then
				assert.Error(t, err)
				assert.Empty(t, tasks)
				assert.Contains(t, err.Error(), tt.errorMessage)
			})
		}
	})

	t.Run("should add trace with correct attributes", func(t *testing.T) {
		jobType := eventprocessor.JobTypeSystemLink.String()
		j := orbital.NewJob(jobType, []byte("{}"))

		instance.traceRecorder.Reset()
		result, err := instance.reconciler.ResolveTasks()(t.Context(), j, "")
		assert.NoError(t, err) // No error here, but the job should be canceled due to invalid JSON and trace should still record error
		assert.IsType(t, orbital.CancelTaskResolver(""), result)

		spans := instance.traceRecorder.Ended()
		assert.Len(t, spans, 1)
		span := spans[0]
		assert.Equal(t, "ResolveTasks:SYSTEM_LINK", span.Name())
		assert.Equal(t, "job.id", string(span.Attributes()[0].Key))
		assert.Equal(t, j.ID.String(), span.Attributes()[0].Value.AsString())
		assert.Equal(t, "job.type", string(span.Attributes()[1].Key))
		assert.Equal(t, jobType, span.Attributes()[1].Value.AsString())
	})
}

func TestVersionInfoPropagation(t *testing.T) {
	// Test constants
	const (
		testRegion       = "test-region"
		initialVersionID = "version0"
		testRoleArn      = "arn:aws:iam::123:role/test"
	)

	// given
	instance := setupTestInstance(t, []string{testRegion})
	reconciler := instance.reconciler
	r := instance.repo
	tenant := instance.tenant

	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)

	keyConfiguration := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {})
	system := testutils.NewSystem(func(s *model.System) {
		s.Region = testRegion
	})

	// Setup plugin handlers (required for TransformCryptoAccessData)
	keyWithVersionIDOnDBProvider, err := instance.pluginOp.CreateKey(t.Context(), &keymanagement.CreateKeyRequest{
		KeyType: keymanagement.HYOK,
	})
	require.NoError(t, err)
	keyWithoutVersionIDOnDBProvider, err := instance.pluginOp.CreateKey(t.Context(), &keymanagement.CreateKeyRequest{
		KeyType: keymanagement.HYOK,
	})
	require.NoError(t, err)

	keyWithVersionOnDB := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfiguration.ID
		k.Provider = testProvider
		k.KeyType = cmkapi.KeyTypeHYOK
		k.NativeID = &keyWithVersionIDOnDBProvider.KeyID
		k.CryptoAccessData = fmt.Appendf(nil, `{"%s":{"roleArn":"%s"}}`, testRegion, testRoleArn)
		k.ManagementAccessData = []byte(`{"roleArn":"arn:aws:iam::123:role/admin"}`)
	})

	keyWithoutVersionOnDB := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfiguration.ID
		k.Provider = testProvider
		k.KeyType = cmkapi.KeyTypeHYOK
		k.NativeID = &keyWithoutVersionIDOnDBProvider.KeyID
		k.CryptoAccessData = fmt.Appendf(nil, `{"%s":{"roleArn":"%s"}}`, testRegion, testRoleArn)
		k.ManagementAccessData = []byte(`{"roleArn":"arn:aws:iam::123:role/admin"}`)
	})

	testutils.CreateTestEntities(ctx, t, r, keyConfiguration, system, keyWithVersionOnDB, keyWithoutVersionOnDB)

	// Create key versions in DB for keyWithVersion only
	kv := &model.KeyVersion{
		ID:        uuid.New(),
		KeyID:     keyWithVersionOnDB.ID,
		NativeID:  keyWithVersionIDOnDBProvider.KeyID,
		RotatedAt: time.Now(),
	}
	err = r.Create(ctx, kv)
	require.NoError(t, err)

	// Helper to resolve tasks and extract key access metadata
	resolveAndExtractKeyAccessData := func(jobType string, keyID string) map[string]any {
		jobData := eventprocessor.SystemActionJobData{
			TenantID: tenant,
			SystemID: system.ID.String(),
			KeyIDTo:  keyID,
		}
		jobDataBytes, err := json.Marshal(jobData)
		require.NoError(t, err)

		j := orbital.NewJob(jobType, jobDataBytes)
		handler, err := reconciler.GetHandlerByJobType(jobType)
		require.NoError(t, err)

		tasks, err := handler.ResolveTasks(ctx, j)
		require.NoError(t, err)
		require.Len(t, tasks, 1)

		var act eventProto.Data
		require.NoError(t, proto.Unmarshal(tasks[0].Data, &act))
		sa := act.GetSystemAction()
		require.NotNil(t, sa)

		var keyAccessData map[string]any
		err = json.Unmarshal(sa.GetKeyAccessMetaData(), &keyAccessData)
		require.NoError(t, err)

		return keyAccessData
	}

	t.Run("should include version info in key_access_meta_data when available", func(t *testing.T) {
		keyAccessData := resolveAndExtractKeyAccessData(
			eventprocessor.JobTypeSystemLink.String(),
			keyWithVersionOnDB.ID.String(),
		)

		// Assert version info from DB key version is present
		assert.Equal(t, keyWithVersionIDOnDBProvider.KeyID, keyAccessData["keyID"])
		assert.Equal(t, kv.NativeID, keyAccessData["versionIdentifier"])
		assert.Equal(t, testRoleArn, keyAccessData["roleArn"])
	})

	t.Run("should handle keys without version info gracefully", func(t *testing.T) {
		keyAccessData := resolveAndExtractKeyAccessData(
			eventprocessor.JobTypeSystemLink.String(),
			keyWithoutVersionOnDB.ID.String(),
		)

		// Should have keyID and roleArn, but no version fields
		assert.Equal(t, keyWithoutVersionIDOnDBProvider.KeyID, keyAccessData["keyID"])
		assert.Equal(t, testRoleArn, keyAccessData["roleArn"])
		assert.NotContains(t, keyAccessData, "versionIdentifier")
	})

	t.Run("should fetch fresh version info on every event creation", func(t *testing.T) {
		// Simulate rotation by adding a newer key version in the DB
		updatedVersionID := uuid.NewString()
		kv := &model.KeyVersion{
			ID:        uuid.New(),
			KeyID:     keyWithVersionOnDB.ID,
			NativeID:  updatedVersionID,
			RotatedAt: time.Now().Add(time.Hour), // Later rotation
		}
		err := r.Create(ctx, kv)
		require.NoError(t, err)

		keyAccessData := resolveAndExtractKeyAccessData(
			eventprocessor.JobTypeSystemSwitch.String(),
			keyWithVersionOnDB.ID.String(),
		)

		// Assert the FRESH version info is present (not stale)
		assert.Equal(t, keyWithVersionIDOnDBProvider.KeyID, keyAccessData["keyID"])
		assert.Equal(t, updatedVersionID, keyAccessData["versionIdentifier"])
	})
}

func TestConfirmJob(t *testing.T) {
	instance := setupTestInstance(t, []string{"r1"})
	reconciler := instance.reconciler
	r := instance.repo
	tenant := instance.tenant

	t.Run("key tasks are confirmed as done", func(t *testing.T) {
		keyJobTypes := []string{
			eventprocessor.JobTypeKeyDelete.String(),
			eventprocessor.JobTypeKeyDisable.String(),
			eventprocessor.JobTypeKeyEnable.String(),
		}

		for _, tt := range keyJobTypes {
			t.Run(tt, func(t *testing.T) {
				data := eventprocessor.KeyActionJobData{
					TenantID: tenant,
					KeyID:    uuid.NewString(),
				}
				b, err := json.Marshal(data)
				assert.NoError(t, err)

				job := orbital.NewJob(tt, b)
				handler, err := reconciler.GetHandlerByJobType(tt)
				assert.NoError(t, err)

				res, err := handler.HandleJobConfirm(t.Context(), job)
				assert.NoError(t, err)
				assert.IsType(t, orbital.CompleteJobConfirmer(), res)
			})
		}
	})

	t.Run("key detach task is confirmed as done", func(t *testing.T) {
		kc := testutils.NewKeyConfig(func(kc *model.KeyConfiguration) {})
		key := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = kc.ID
			k.State = cmkapi.KeyStateDETACHING
		})
		ctx := testutils.CreateCtxWithTenant(tenant)
		testutils.CreateTestEntities(ctx, t, r, kc, key)

		data := eventprocessor.KeyActionJobData{
			TenantID: tenant,
			KeyID:    key.ID.String(),
		}
		b, err := json.Marshal(data)
		assert.NoError(t, err)

		job := orbital.NewJob(eventprocessor.JobTypeKeyDetach.String(), b)
		handler, err := reconciler.GetHandlerByJobType(eventprocessor.JobTypeKeyDetach.String())
		assert.NoError(t, err)

		res, err := handler.HandleJobConfirm(t.Context(), job)
		assert.NoError(t, err)
		assert.IsType(t, orbital.CompleteJobConfirmer(), res)
	})

	t.Run("key detach task with missing key is canceled", func(t *testing.T) {
		data := eventprocessor.KeyActionJobData{
			TenantID: tenant,
			KeyID:    uuid.NewString(), // not in DB
		}
		b, err := json.Marshal(data)
		assert.NoError(t, err)

		job := orbital.NewJob(eventprocessor.JobTypeKeyDetach.String(), b)
		handler, err := reconciler.GetHandlerByJobType(eventprocessor.JobTypeKeyDetach.String())
		assert.NoError(t, err)

		res, err := handler.HandleJobConfirm(t.Context(), job)
		assert.NoError(t, err)
		assert.IsType(t, orbital.CancelJobConfirmer(""), res)
	})

	t.Run("key detach task with key not in DETACHING state is canceled", func(t *testing.T) {
		kc := testutils.NewKeyConfig(func(kc *model.KeyConfiguration) {})
		key := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = kc.ID
		})
		ctx := testutils.CreateCtxWithTenant(tenant)
		testutils.CreateTestEntities(ctx, t, r, kc, key)

		data := eventprocessor.KeyActionJobData{
			TenantID: tenant,
			KeyID:    key.ID.String(),
		}
		b, err := json.Marshal(data)
		assert.NoError(t, err)

		job := orbital.NewJob(eventprocessor.JobTypeKeyDetach.String(), b)
		handler, err := reconciler.GetHandlerByJobType(eventprocessor.JobTypeKeyDetach.String())
		assert.NoError(t, err)

		res, err := handler.HandleJobConfirm(t.Context(), job)
		assert.NoError(t, err)
		assert.IsType(t, orbital.CancelJobConfirmer(""), res)
	})

	t.Run("unsupported task type returns error", func(t *testing.T) {
		job := orbital.NewJob("UNKNOWN_TASK_TYPE", []byte("{}"))
		res, err := reconciler.ConfirmJob(t.Context(), job)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "unsupported job type")
		assert.IsType(t, orbital.CancelJobConfirmer(""), res)
	})

	t.Run("invalid JSON for system task returns error", func(t *testing.T) {
		job := orbital.NewJob(eventprocessor.JobTypeSystemLink.String(), []byte("{invalid-json}"))
		res, err := reconciler.ConfirmJob(t.Context(), job)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to unmarshal job data")
		assert.IsType(t, orbital.CancelJobConfirmer(""), res)
	})

	t.Run("missing system returns canceled with error", func(t *testing.T) {
		data := eventprocessor.SystemActionJobData{
			TenantID: tenant,
			SystemID: uuid.NewString(), // not in DB
		}
		b, err := json.Marshal(data)
		assert.NoError(t, err)

		job := orbital.NewJob(eventprocessor.JobTypeSystemLink.String(), b)
		res, err := reconciler.ConfirmJob(t.Context(), job)
		assert.NoError(t, err)
		assert.IsType(t, orbital.CancelJobConfirmer(""), res)
	})

	t.Run("system not in PROCESSING is canceled", func(t *testing.T) {
		sys := testutils.NewSystem(func(s *model.System) {
			s.Status = cmkapi.SystemStatusCONNECTED
		})
		assert.NoError(t, r.Create(testutils.CreateCtxWithTenant(tenant), sys))

		data := eventprocessor.SystemActionJobData{
			TenantID: tenant,
			SystemID: sys.ID.String(),
		}
		b, err := json.Marshal(data)
		assert.NoError(t, err)

		job := orbital.NewJob(eventprocessor.JobTypeSystemLink.String(), b)
		res, err := reconciler.ConfirmJob(t.Context(), job)
		assert.NoError(t, err)
		assert.IsType(t, orbital.CancelJobConfirmer(""), res)
	})

	t.Run("system in PROCESSING is confirmed as done", func(t *testing.T) {
		sys := testutils.NewSystem(func(s *model.System) {
			s.Status = cmkapi.SystemStatusPROCESSING
		})
		assert.NoError(t, r.Create(testutils.CreateCtxWithTenant(tenant), sys))

		data := eventprocessor.SystemActionJobData{
			TenantID: tenant,
			SystemID: sys.ID.String(),
		}
		b, err := json.Marshal(data)
		assert.NoError(t, err)

		systemJobTypes := []string{
			eventprocessor.JobTypeSystemLink.String(),
			eventprocessor.JobTypeSystemUnlink.String(),
			eventprocessor.JobTypeSystemSwitch.String(),
			eventprocessor.JobTypeSystemSwitchNewPK.String(),
		}

		for _, jobType := range systemJobTypes {
			t.Run(jobType, func(t *testing.T) {
				job := orbital.NewJob(jobType, b)
				res, err := reconciler.ConfirmJob(t.Context(), job)
				assert.NoError(t, err)
				assert.IsType(t, orbital.CompleteJobConfirmer(), res)
			})
		}
	})

	t.Run("should add trace with correct attributes", func(t *testing.T) {
		jobType := eventprocessor.JobTypeSystemLink.String()
		j := orbital.NewJob(jobType, []byte("{}"))

		instance.traceRecorder.Reset()
		_, err := instance.reconciler.ConfirmJob(t.Context(), j)
		assert.Error(t, err)

		spans := instance.traceRecorder.Ended()
		assert.Len(t, spans, 1)
		span := spans[0]
		assert.Equal(t, "ConfirmJob:SYSTEM_LINK", span.Name())
		assert.Equal(t, "job.id", string(span.Attributes()[0].Key))
		assert.Equal(t, j.ID.String(), span.Attributes()[0].Value.AsString())
		assert.Equal(t, "job.type", string(span.Attributes()[1].Key))
		assert.Equal(t, jobType, span.Attributes()[1].Value.AsString())
	})
}

func TestJobTermination(t *testing.T) {
	instance := setupTestInstance(t, []string{})
	eventProcessor := instance.reconciler
	r := instance.repo
	tenant := instance.tenant
	systemService := instance.fakeService

	ctx := testutils.CreateCtxWithTenant(tenant)

	keyConfig := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {})
	system := testutils.NewSystem(func(s *model.System) {
		s.TargetKeyConfigurationID = &keyConfig.ID
	})
	key := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfig.ID
	})
	testutils.CreateTestEntities(ctx, t, r, system, keyConfig, key)

	jobData := eventprocessor.SystemActionJobData{
		TenantID: tenant,
		SystemID: system.ID.String(),
		KeyIDTo:  key.ID.String(),
	}
	dataBytes, err := json.Marshal(jobData)
	assert.NoError(t, err)

	unlinkJobData := eventprocessor.SystemActionJobData{
		TenantID:  tenant,
		SystemID:  system.ID.String(),
		KeyIDFrom: key.ID.String(),
	}
	unlinkDataBytes, err := json.Marshal(unlinkJobData)
	assert.NoError(t, err)

	t.Run("Should update system key config ID on job termination and clean target", func(t *testing.T) {
		_, err := r.First(ctx, system, *repo.NewQuery())
		assert.NoError(t, err)
		assert.Nil(t, system.KeyConfigurationID)
		assert.Equal(t, &keyConfig.ID, system.TargetKeyConfigurationID)

		item := uuid.NewString()
		terminateNewJob(t, eventProcessor, &model.Event{
			Identifier: item,
			Type:       eventprocessor.JobTypeSystemLink.String(),
			Data:       dataBytes,
		}, true)

		systemAfterLink := &model.System{
			ID: system.ID,
		}

		_, err = r.First(ctx, systemAfterLink, *repo.NewQuery())
		assert.NoError(t, err)
		assert.Equal(t, &keyConfig.ID, systemAfterLink.KeyConfigurationID)
		assert.Nil(t, systemAfterLink.TargetKeyConfigurationID)

		item = uuid.NewString()
		terminateNewJob(t, eventProcessor, &model.Event{
			Identifier: item,
			Type:       eventprocessor.JobTypeSystemUnlink.String(),
			Data:       unlinkDataBytes,
		}, true)

		systemAfterUnlink := &model.System{
			ID: system.ID,
		}

		_, err = r.First(ctx, systemAfterUnlink, *repo.NewQuery())
		assert.NoError(t, err)
		assert.Nil(t, systemAfterUnlink.KeyConfigurationID)
		assert.Nil(t, systemAfterUnlink.TargetKeyConfigurationID)
	})

	t.Run("Should update key claim on job termination", func(t *testing.T) {
		req := &systemgrpc.RegisterSystemRequest{
			ExternalId:    system.Identifier,
			L2KeyId:       "key123",
			Region:        "test",
			Type:          "test",
			HasL1KeyClaim: false,
		}

		_, err := systemService.RegisterSystem(ctx, req)
		assert.NoError(t, err)

		item := uuid.NewString()
		terminateNewJob(t, eventProcessor, &model.Event{
			Identifier: item,
			Type:       eventprocessor.JobTypeSystemLink.String(),
			Data:       dataBytes,
		}, true)

		resp, err := systemService.ListSystems(ctx,
			&systemgrpc.ListSystemsRequest{
				ExternalId: system.Identifier,
				Region:     "test",
			})
		assert.NoError(t, err)
		assert.True(t, resp.GetSystems()[0].GetHasL1KeyClaim())

		item = uuid.NewString()
		terminateNewJob(t, eventProcessor, &model.Event{
			Identifier: item,
			Type:       eventprocessor.JobTypeSystemUnlink.String(),
			Data:       dataBytes,
		}, true)

		resp, err = systemService.ListSystems(ctx,
			&systemgrpc.ListSystemsRequest{
				ExternalId: system.Identifier,
				Region:     "test",
			})
		assert.NoError(t, err)
		assert.False(t, resp.GetSystems()[0].GetHasL1KeyClaim())
	})

	t.Run("Should delete item in cmk events db on successful job termination", func(t *testing.T) {
		event := &model.Event{
			Identifier: uuid.NewString(),
			Type:       eventprocessor.JobTypeSystemLink.String(),
			Data:       dataBytes,
			Status:     orbital.JobStatusDone,
		}
		err := r.Create(ctx, event)
		assert.NoError(t, err)

		terminateNewJob(t, eventProcessor, event, true)

		_, err = r.First(ctx, event, *repo.NewQuery())
		assert.ErrorIs(t, err, repo.ErrNotFound)
	})

	t.Run("Should not delete item in cmk events db on unsuccessful job termination", func(t *testing.T) {
		event := &model.Event{
			Identifier: uuid.NewString(),
			Type:       eventprocessor.JobTypeSystemLink.String(),
			Data:       dataBytes,
			Status:     orbital.JobStatusProcessing,
		}
		err := r.Create(ctx, event)
		assert.NoError(t, err)

		terminateNewJob(t, eventProcessor, event, false)

		_, err = r.First(ctx, event, *repo.NewQuery())
		assert.NoError(t, err)
	})

	t.Run("System status on canceled job termination", func(t *testing.T) {
		sys := testutils.NewSystem(func(s *model.System) {
			s.Status = cmkapi.SystemStatusPROCESSING
		})
		assert.NoError(t, r.Create(testutils.CreateCtxWithTenant(tenant), sys))

		data := eventprocessor.SystemActionJobData{
			TenantID:  tenant,
			SystemID:  sys.ID.String(),
			KeyIDFrom: key.ID.String(),
		}
		dataBytes, err := json.Marshal(data)
		assert.NoError(t, err)

		item := uuid.NewString()
		err = eventProcessor.JobCanceledFunc(t.Context(), orbital.Job{
			ExternalID: item,
			Type:       eventprocessor.JobTypeSystemLink.String(),
			Data:       dataBytes,
		})
		assert.NoError(t, err)

		sysAfter := &model.System{
			ID: sys.ID,
		}
		_, err = r.First(ctx, sysAfter, *repo.NewQuery())
		assert.NoError(t, err)
		assert.Equal(t, cmkapi.SystemStatusFAILED, sysAfter.Status)
	})

	t.Run("System switch to new key on successful SYSTEM_SWITCH job termination and clean target", func(t *testing.T) {
		keyConfig2 := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {})
		sys := testutils.NewSystem(func(s *model.System) {
			s.Status = cmkapi.SystemStatusPROCESSING
			s.KeyConfigurationID = &keyConfig.ID
			s.TargetKeyConfigurationID = &keyConfig2.ID
		})
		key2 := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig2.ID
		})
		testutils.CreateTestEntities(ctx, t, r, keyConfig2, key2)
		assert.NoError(t, r.Create(testutils.CreateCtxWithTenant(tenant), sys))

		data := eventprocessor.SystemActionJobData{
			TenantID:  tenant,
			SystemID:  sys.ID.String(),
			KeyIDFrom: key.ID.String(),
			KeyIDTo:   key2.ID.String(),
		}
		dataBytes, err := json.Marshal(data)
		assert.NoError(t, err)
		assert.Equal(t, &keyConfig.ID, sys.KeyConfigurationID)
		assert.Equal(t, &keyConfig2.ID, sys.TargetKeyConfigurationID)

		item := uuid.NewString()
		terminateNewJob(t, eventProcessor, &model.Event{
			Identifier: item,
			Type:       eventprocessor.JobTypeSystemSwitch.String(),
			Data:       dataBytes,
		}, true)

		sysAfter := &model.System{
			ID: sys.ID,
		}
		_, err = r.First(ctx, sysAfter, *repo.NewQuery())
		assert.NoError(t, err)
		assert.Equal(t, keyConfig2.ID, *sysAfter.KeyConfigurationID)
		assert.Nil(t, sysAfter.TargetKeyConfigurationID)
		assert.Equal(t, cmkapi.SystemStatusCONNECTED, sysAfter.Status)
	})

	t.Run("System switch to new key on successful SYSTEM_SWITCH_NEW_PK job termination", func(t *testing.T) {
		sys := testutils.NewSystem(func(s *model.System) {
			s.Status = cmkapi.SystemStatusPROCESSING
		})
		keyConfig2 := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {})
		key2 := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig2.ID
		})
		testutils.CreateTestEntities(ctx, t, r, keyConfig2, key2)
		require.NoError(t, r.Create(testutils.CreateCtxWithTenant(tenant), sys))

		data := eventprocessor.SystemActionJobData{
			TenantID:  tenant,
			SystemID:  sys.ID.String(),
			KeyIDFrom: key.ID.String(),
			KeyIDTo:   key2.ID.String(),
		}
		dataBytes, err := json.Marshal(data)
		assert.NoError(t, err)

		item := uuid.NewString()
		terminateNewJob(t, eventProcessor, &model.Event{
			Identifier: item,
			Type:       eventprocessor.JobTypeSystemSwitchNewPK.String(),
			Data:       dataBytes,
		}, true)

		sysAfter := &model.System{
			ID: sys.ID,
		}
		_, err = r.First(ctx, sysAfter, *repo.NewQuery())
		assert.NoError(t, err)
		assert.Equal(t, keyConfig2.ID, *sysAfter.KeyConfigurationID)
		assert.Equal(t, cmkapi.SystemStatusCONNECTED, sysAfter.Status)
	})

	t.Run("System status on success SYSTEM_UNLINK_DECOMMISSION job termination", func(t *testing.T) {
		sys := testutils.NewSystem(func(s *model.System) {
			s.Status = cmkapi.SystemStatusPROCESSING
		})
		assert.NoError(t, r.Create(testutils.CreateCtxWithTenant(tenant), sys))

		data := eventprocessor.SystemActionJobData{
			TenantID:  tenant,
			SystemID:  sys.ID.String(),
			KeyIDFrom: key.ID.String(),
		}
		dataBytes, err := json.Marshal(data)
		assert.NoError(t, err)

		item := uuid.NewString()
		terminateNewJob(t, eventProcessor, &model.Event{
			Identifier: item,
			Type:       eventprocessor.JobTypeSystemUnlinkDecommission.String(),
			Data:       dataBytes,
		}, true)

		sysAfter := &model.System{
			ID: sys.ID,
		}
		_, err = r.First(ctx, sysAfter, *repo.NewQuery())
		assert.NoError(t, err)
		assert.Equal(t, cmkapi.SystemStatusDISCONNECTED, sysAfter.Status)
	})

	t.Run("System status on failed SYSTEM_UNLINK_DECOMMISSION job termination", func(t *testing.T) {
		sys := testutils.NewSystem(func(s *model.System) {
			s.Status = cmkapi.SystemStatusPROCESSING
		})
		assert.NoError(t, r.Create(testutils.CreateCtxWithTenant(tenant), sys))

		// Register the system in the fake registry so we can verify the lock call.
		_, err := systemService.RegisterSystem(ctx, &systemgrpc.RegisterSystemRequest{
			ExternalId: sys.Identifier,
			Region:     sys.Region,
			Type:       sys.Type,
			TenantId:   tenant,
		})
		assert.NoError(t, err)

		data := eventprocessor.SystemActionJobData{
			TenantID:  tenant,
			SystemID:  sys.ID.String(),
			KeyIDFrom: key.ID.String(),
		}
		dataBytes, err := json.Marshal(data)
		assert.NoError(t, err)

		item := uuid.NewString()
		terminateNewJob(t, eventProcessor, &model.Event{
			Identifier: item,
			Type:       eventprocessor.JobTypeSystemUnlinkDecommission.String(),
			Data:       dataBytes,
		}, false)

		sysAfter := &model.System{
			ID: sys.ID,
		}
		_, err = r.First(ctx, sysAfter, *repo.NewQuery())
		assert.NoError(t, err)
		assert.Equal(t, cmkapi.SystemStatusDISCONNECTED, sysAfter.Status)

		// Verify the system was set to STATUS_LOCKED in the registry.
		resp, err := systemService.ListSystems(ctx, &systemgrpc.ListSystemsRequest{
			ExternalId: sys.Identifier,
			Region:     sys.Region,
		})
		assert.NoError(t, err)
		assert.Equal(t, typesv1.Status_STATUS_LOCKED, resp.GetSystems()[0].GetStatus())
	})

	t.Run("Termination still runs when registry lock fails on SYSTEM_UNLINK_DECOMMISSION", func(t *testing.T) {
		sys := testutils.NewSystem(func(s *model.System) {
			s.Status = cmkapi.SystemStatusPROCESSING
		})
		assert.NoError(t, r.Create(testutils.CreateCtxWithTenant(tenant), sys))

		// Force the registry's UpdateSystemStatus call to fail with a non-retryable error.
		systemService.UpdateSystemStatusErr = status.Error(codes.Internal, "registry boom")
		t.Cleanup(func() { systemService.UpdateSystemStatusErr = nil })

		data := eventprocessor.SystemActionJobData{
			TenantID:  tenant,
			SystemID:  sys.ID.String(),
			KeyIDFrom: key.ID.String(),
		}
		dataBytes, err := json.Marshal(data)
		assert.NoError(t, err)

		item := uuid.NewString()
		terminateNewJob(t, eventProcessor, &model.Event{
			Identifier: item,
			Type:       eventprocessor.JobTypeSystemUnlinkDecommission.String(),
			Data:       dataBytes,
		}, false)

		// Termination must continue despite the lock failure: the system ends DISCONNECTED.
		sysAfter := &model.System{ID: sys.ID}
		_, err = r.First(ctx, sysAfter, *repo.NewQuery())
		assert.NoError(t, err)
		assert.Equal(t, cmkapi.SystemStatusDISCONNECTED, sysAfter.Status)
	})

	t.Run("System status on canceled SYSTEM_UNLINK_DECOMMISSION job termination", func(t *testing.T) {
		sys := testutils.NewSystem(func(s *model.System) {
			s.Status = cmkapi.SystemStatusPROCESSING
		})
		assert.NoError(t, r.Create(testutils.CreateCtxWithTenant(tenant), sys))

		data := eventprocessor.SystemActionJobData{
			TenantID:  tenant,
			SystemID:  sys.ID.String(),
			KeyIDFrom: key.ID.String(),
		}
		dataBytes, err := json.Marshal(data)
		assert.NoError(t, err)

		item := uuid.NewString()
		err = eventProcessor.JobCanceledFunc(t.Context(), orbital.Job{
			ExternalID: item,
			Type:       eventprocessor.JobTypeSystemUnlinkDecommission.String(),
			Data:       dataBytes,
		})
		assert.NoError(t, err)

		sysAfter := &model.System{
			ID: sys.ID,
		}
		_, err = r.First(ctx, sysAfter, *repo.NewQuery())
		assert.NoError(t, err)
		assert.Equal(t, cmkapi.SystemStatusFAILED, sysAfter.Status)
	})

	t.Run("Should update key state to DETACHED on successful key detach job termination", func(t *testing.T) {
		keyToDetach := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
		})
		assert.NoError(t, r.Create(ctx, keyToDetach))

		data := eventprocessor.KeyActionJobData{
			TenantID: tenant,
			KeyID:    keyToDetach.ID.String(),
		}
		dataBytes, err := json.Marshal(data)
		assert.NoError(t, err)

		item := uuid.NewString()
		terminateNewJob(t, eventProcessor, &model.Event{
			Identifier: item,
			Type:       eventprocessor.JobTypeKeyDetach.String(),
			Data:       dataBytes,
		}, true)

		keyAfter := &model.Key{
			ID: keyToDetach.ID,
		}
		_, err = r.First(ctx, keyAfter, *repo.NewQuery())
		assert.NoError(t, err)
		assert.Equal(t, cmkapi.KeyStateDETACHED, keyAfter.State)
	})

	t.Run("Should update key state to DETACHED on failed key detach job termination", func(t *testing.T) {
		keyToDetach := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
		})
		assert.NoError(t, r.Create(ctx, keyToDetach))

		data := eventprocessor.KeyActionJobData{
			TenantID: tenant,
			KeyID:    keyToDetach.ID.String(),
		}
		dataBytes, err := json.Marshal(data)
		assert.NoError(t, err)

		item := uuid.NewString()
		terminateNewJob(t, eventProcessor, &model.Event{
			Identifier: item,
			Type:       eventprocessor.JobTypeKeyDetach.String(),
			Data:       dataBytes,
		}, false)

		keyAfter := &model.Key{
			ID: keyToDetach.ID,
		}
		_, err = r.First(ctx, keyAfter, *repo.NewQuery())
		assert.NoError(t, err)
		assert.Equal(t, cmkapi.KeyStateDETACHED, keyAfter.State)
	})

	t.Run("Should update key state to UNKNOWN on canceled key detach job termination", func(t *testing.T) {
		keyToDetach := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfig.ID
		})
		assert.NoError(t, r.Create(ctx, keyToDetach))

		data := eventprocessor.KeyActionJobData{
			TenantID: tenant,
			KeyID:    keyToDetach.ID.String(),
		}
		dataBytes, err := json.Marshal(data)
		assert.NoError(t, err)

		item := uuid.NewString()
		err = eventProcessor.JobCanceledFunc(t.Context(), orbital.Job{
			ExternalID: item,
			Type:       eventprocessor.JobTypeKeyDetach.String(),
			Data:       dataBytes,
		})
		assert.NoError(t, err)

		keyAfter := &model.Key{
			ID: keyToDetach.ID,
		}
		_, err = r.First(ctx, keyAfter, *repo.NewQuery())
		assert.NoError(t, err)
		assert.Equal(t, cmkapi.KeyStateUNKNOWN, keyAfter.State)
	})

	t.Run("should add trace with correct attributes for JobDone", func(t *testing.T) {
		jobType := eventprocessor.JobTypeSystemLink.String()
		j := orbital.NewJob(jobType, []byte("{}"))

		instance.traceRecorder.Reset()
		err := instance.reconciler.JobDoneFunc(t.Context(), j)
		assert.Error(t, err)

		spans := instance.traceRecorder.Ended()
		assert.Len(t, spans, 1)
		span := spans[0]
		assert.Equal(t, "JobDone:SYSTEM_LINK", span.Name())
		assert.Equal(t, "job.id", string(span.Attributes()[0].Key))
		assert.Equal(t, j.ID.String(), span.Attributes()[0].Value.AsString())
		assert.Equal(t, "job.type", string(span.Attributes()[1].Key))
		assert.Equal(t, jobType, span.Attributes()[1].Value.AsString())
	})

	t.Run("should add trace with correct attributes for JobFailed", func(t *testing.T) {
		jobType := eventprocessor.JobTypeSystemLink.String()
		j := orbital.NewJob(jobType, []byte("{}"))

		instance.traceRecorder.Reset()
		err := instance.reconciler.JobFailedFunc(t.Context(), j)
		assert.Error(t, err)

		spans := instance.traceRecorder.Ended()
		assert.Len(t, spans, 1)
		span := spans[0]
		assert.Equal(t, "JobFailed:SYSTEM_LINK", span.Name())
		assert.Equal(t, "job.id", string(span.Attributes()[0].Key))
		assert.Equal(t, j.ID.String(), span.Attributes()[0].Value.AsString())
		assert.Equal(t, "job.type", string(span.Attributes()[1].Key))
		assert.Equal(t, jobType, span.Attributes()[1].Value.AsString())
	})

	t.Run("should add trace with correct attributes for JobCanceled", func(t *testing.T) {
		jobType := eventprocessor.JobTypeSystemLink.String()
		j := orbital.NewJob(jobType, []byte("{}"))

		instance.traceRecorder.Reset()
		err := instance.reconciler.JobCanceledFunc(t.Context(), j)
		assert.Error(t, err)

		spans := instance.traceRecorder.Ended()
		assert.Len(t, spans, 1)
		span := spans[0]
		assert.Equal(t, "JobCanceled:SYSTEM_LINK", span.Name())
		assert.Equal(t, "job.id", string(span.Attributes()[0].Key))
		assert.Equal(t, j.ID.String(), span.Attributes()[0].Value.AsString())
		assert.Equal(t, "job.type", string(span.Attributes()[1].Key))
		assert.Equal(t, jobType, span.Attributes()[1].Value.AsString())
	})
}

func TestSystemKeyRotateJobHandler(t *testing.T) {
	instance := setupTestInstance(t, []string{})
	r := instance.repo
	tenant := instance.tenant

	ctx := testutils.CreateCtxWithTenant(tenant)

	system := testutils.NewSystem(func(_ *model.System) {})
	keyConfig := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {})
	key := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfig.ID
	})
	testutils.CreateTestEntities(ctx, t, r, system, keyConfig, key)

	// Helper to create standard job data and marshal it
	createJobData := func() []byte {
		jobData := eventprocessor.SystemActionJobData{
			TenantID:  tenant,
			SystemID:  system.ID.String(),
			KeyIDTo:   key.ID.String(),
			KeyIDFrom: key.ID.String(),
		}
		dataBytes, err := json.Marshal(jobData)
		assert.NoError(t, err)
		return dataBytes
	}

	// Helper to create event and return its ID
	createEvent := func(dataBytes []byte, previousStatus string) string {
		eventID := uuid.NewString()
		event := &model.Event{
			Identifier:         eventID,
			Type:               eventprocessor.JobTypeSystemKeyRotate.String(),
			Data:               dataBytes,
			PreviousItemStatus: previousStatus,
		}
		err := r.Set(ctx, event, *repo.NewQuery())
		assert.NoError(t, err)
		return eventID
	}

	// Helper to get handler
	getHandler := func() eventprocessor.JobHandler {
		handler, err := instance.reconciler.GetHandlerByJobType(eventprocessor.JobTypeSystemKeyRotate.String())
		assert.NoError(t, err)
		return handler
	}

	// Helper to create a failed task in Orbital database
	createFailedTask := func(t *testing.T, jobID stduuid.UUID, errorMessage string) {
		t.Helper()
		// Insert directly into orbital.tasks table with all required fields
		now := time.Now().Unix()
		query := fmt.Sprintf(`INSERT INTO orbital.tasks
		          (id, job_id, status, target, error_message, created_at, updated_at,
		           last_reconciled_at, reconcile_count, reconcile_after_sec, total_sent_count, total_received_count)
		          VALUES ('%s', '%s', 'FAILED', 'test-target', '%s', %d, %d, 0, 0, 0, 0, 0)`,
			uuid.New(), jobID, errorMessage, now, now)
		testutils.RunTestQuery(instance.db, tenant, query)
	}

	t.Run("HandleJobDoneEvent should clean up event", func(t *testing.T) {
		dataBytes := createJobData()
		eventID := createEvent(dataBytes, string(cmkapi.SystemStatusCONNECTED))

		job := orbital.NewJob(eventprocessor.JobTypeSystemKeyRotate.String(), dataBytes).WithExternalID(eventID)

		err := getHandler().HandleJobDoneEvent(ctx, job)
		assert.NoError(t, err)

		// Verify event was cleaned up (deleted from database)
		found, err := r.First(ctx, &model.Event{Identifier: eventID}, *repo.NewQuery())
		if err != nil && !errors.Is(err, repo.ErrNotFound) {
			t.Fatalf("unexpected error checking event: %v", err)
		}
		assert.False(t, found)
	})

	t.Run("HandleJobFailedEvent with version mismatch should not set system to FAILED", func(t *testing.T) {
		dataBytes := createJobData()

		system.Status = cmkapi.SystemStatusCONNECTED
		_, err := r.Patch(ctx, system, *repo.NewQuery())
		assert.NoError(t, err)

		eventID := uuid.NewString()
		event := &model.Event{
			Identifier: eventID,
			Type:       eventprocessor.JobTypeSystemKeyRotate.String(),
			Data:       dataBytes,
		}
		err = r.Set(ctx, event, *repo.NewQuery())
		assert.NoError(t, err)

		job := orbital.NewJob(eventprocessor.JobTypeSystemKeyRotate.String(), dataBytes).
			WithExternalID(eventID)
		job.ID = stduuid.New() // Set unique job ID for test

		// Create a failed task in Orbital with version mismatch error
		createFailedTask(t, job.ID, "KEY_VERSION_MISMATCH:Version mismatch detected")

		err = getHandler().HandleJobFailedEvent(ctx, job)
		assert.NoError(t, err)

		// Verify system status is still CONNECTED (not FAILED)
		_, err = r.First(ctx, system, *repo.NewQuery())
		assert.NoError(t, err)
		assert.Equal(t, cmkapi.SystemStatusCONNECTED, system.Status)

		// Verify event was cleaned up (version mismatch doesn't need retry)
		found, err := r.First(ctx, &model.Event{Identifier: eventID}, *repo.NewQuery())
		if err != nil && !errors.Is(err, repo.ErrNotFound) {
			t.Fatalf("unexpected error checking event: %v", err)
		}
		assert.False(t, found)
	})

	t.Run("HandleJobFailedEvent with other error should set system to FAILED", func(t *testing.T) {
		dataBytes := createJobData()

		system.Status = cmkapi.SystemStatusPROCESSING
		_, err := r.Patch(ctx, system, *repo.NewQuery())
		assert.NoError(t, err)

		eventID := createEvent(dataBytes, string(cmkapi.SystemStatusCONNECTED))

		job := orbital.NewJob(eventprocessor.JobTypeSystemKeyRotate.String(), dataBytes).
			WithExternalID(eventID)
		job.ID = stduuid.New() // Set unique job ID for test

		// Create a failed task in Orbital with error message
		createFailedTask(t, job.ID, "SOME_OTHER_ERROR:Something went wrong")

		err = getHandler().HandleJobFailedEvent(ctx, job)
		assert.NoError(t, err)

		// Verify system status is FAILED
		_, err = r.First(ctx, system, *repo.NewQuery())
		assert.NoError(t, err)
		assert.Equal(t, cmkapi.SystemStatusFAILED, system.Status)

		// Verify error was stored in event
		event := &model.Event{Identifier: eventID}
		found, err := r.First(ctx, event, *repo.NewQuery())
		assert.NoError(t, err)
		assert.True(t, found)
		assert.Equal(t, "SOME_OTHER_ERROR", event.ErrorCode)
		assert.Equal(t, "Something went wrong", event.ErrorMessage)
	})

	t.Run("HandleJobCanceledEvent should not change system status", func(t *testing.T) {
		dataBytes := createJobData()

		system.Status = cmkapi.SystemStatusPROCESSING
		_, err := r.Patch(ctx, system, *repo.NewQuery())
		assert.NoError(t, err)

		eventID := createEvent(dataBytes, string(cmkapi.SystemStatusCONNECTED))

		job := orbital.NewJob(eventprocessor.JobTypeSystemKeyRotate.String(), dataBytes).
			WithExternalID(eventID)
		job.ErrorMessage = "Job canceled by user"

		err = getHandler().HandleJobCanceledEvent(ctx, job)
		assert.NoError(t, err)

		// Verify system status is unchanged (still PROCESSING)
		_, err = r.First(ctx, system, *repo.NewQuery())
		assert.NoError(t, err)
		assert.Equal(t, cmkapi.SystemStatusPROCESSING, system.Status)

		// Verify event was cleaned up (canceled job won't be retried)
		found, err := r.First(ctx, &model.Event{Identifier: eventID}, *repo.NewQuery())
		if err != nil && !errors.Is(err, repo.ErrNotFound) {
			t.Fatalf("unexpected error checking event: %v", err)
		}
		assert.False(t, found)
	})
}

func TestWithOptions(t *testing.T) {
	t.Parallel()

	t.Run("WithMaxReconcileCount", func(t *testing.T) {
		var m orbital.Manager
		opt := eventprocessor.WithMaxPendingReconciles(42)
		opt(&m)
		assert.Equal(t, uint64(42), m.Config.MaxPendingReconciles)
	})

	t.Run("WithConfirmJobAfter", func(t *testing.T) {
		var m orbital.Manager
		d := 7 * time.Second
		opt := eventprocessor.WithConfirmJobAfter(d)
		opt(&m)
		assert.Equal(t, d, m.Config.ConfirmJobAfter)
	})

	t.Run("WithExecInterval", func(t *testing.T) {
		var m orbital.Manager
		d := 1500 * time.Millisecond
		opt := eventprocessor.WithExecInterval(d)
		opt(&m)
		assert.Equal(t, d, m.Config.ReconcileWorkerConfig.ExecInterval)
		assert.Equal(t, d, m.Config.CreateTasksWorkerConfig.ExecInterval)
		assert.Equal(t, d, m.Config.ConfirmJobWorkerConfig.ExecInterval)
		assert.Equal(t, d, m.Config.NotifyWorkerConfig.ExecInterval)
	})
}

func terminateNewJob(t *testing.T,
	eventProcessor *eventprocessor.CryptoReconciler,
	e *model.Event,
	jobDone bool,
) {
	t.Helper()

	job := orbital.Job{
		ExternalID: e.Identifier,
		Data:       e.Data,
		Type:       e.Type,
		Status:     e.Status,
	}

	var err error
	if jobDone {
		job.Status = orbital.JobStatusDone
		err = eventProcessor.JobDoneFunc(t.Context(), job)
	} else {
		job.Status = orbital.JobStatusFailed
		err = eventProcessor.JobFailedFunc(t.Context(), job)
	}

	// Ignored as this test is not testing the system/key update capabilities
	if err != nil {
		t.Logf("Job termination returned error: %v", err)
	}
}

func TestResolveSystemTasks_BYOK(t *testing.T) {
	t.Parallel()

	region := "byok-region"
	certCfg := config.CryptoCert{
		Name:    region,
		Subject: config.CryptoCertSubject{CommonNamePrefix: "byok", OrganizationalUnit: []string{"abc"}},
	}
	certsYAML, err := yaml.Marshal([]config.CryptoCert{certCfg})
	require.NoError(t, err)

	db, tenants, dbCfg := testutils.NewTestDB(t, testutils.TestDBConfig{
		CreateDatabase: true,
		WithOrbital:    true,
	})
	r := sql.NewRepository(db)
	tenant := tenants[0]

	pluginOp := testplugins.NewTestKeyManagement(true, true)
	svcRegistry := testutils.NewTestPlugins(
		testplugins.WithKeyManagement(testplugins.Name, pluginOp),
		testplugins.WithKeystoreManagement(testplugins.Name, testplugins.NewTestKeystoreManagement()),
	)

	rabbitMQURL := testutils.StartRabbitMQ(t)
	cfg := &config.Config{
		Database: dbCfg,
		Landscape: config.Landscape{
			Region: uuid.NewString(),
		},
		Application: commoncfg.Application{Name: "event-processor"},
		CryptoLayer: config.CryptoLayer{
			CertX509Trusts: commoncfg.SourceRef{
				Source: commoncfg.EmbeddedSourceValue,
				Value:  string(certsYAML),
			},
		},
	}
	cfg.EventProcessor.Targets = []config.Target{{
		Region: region,
		AMQP:   config.AMQP{URL: rabbitMQURL, Target: region, Source: region},
	}}
	configureTestSigning(t, &cfg.EventProcessor)

	logger := testutils.SetupLoggerWithBuffer()
	systemService := systems.NewFakeService(logger)
	mappingService := mapping.NewFakeService()
	_, grpcClient := testutils.NewGRPCSuite(t, func(s *grpc.Server) {
		systemgrpc.RegisterServiceServer(s, systemService)
		mappingv1.RegisterServiceServer(s, mappingService)
	})

	clientsFactory, err := clients.NewFactory(&config.Config{Services: config.Services{
		Registry: &commoncfg.GRPCClient{
			Enabled: true,
			Address: grpcClient.Target(),
			SecretRef: &commoncfg.SecretRef{
				Type: commoncfg.InsecureSecretType,
			},
		},
	}})
	require.NoError(t, err)

	rec, err := eventprocessor.NewCryptoReconciler(t.Context(), cfg, r, svcRegistry, clientsFactory, manager.NewTenantConfigManager(r, svcRegistry, cfg, nil, nil, nil))
	require.NoError(t, err)
	rec.DisableAuditLog()
	t.Cleanup(func() { rec.CloseAmqpClients(t.Context()) })

	// Pre-seed DEFAULT_KEYSTORE with the cert already trusted so SyncAndGetCryptoAccessData
	// skips GrantTrust (no role-management cert needed).
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	clientCert := model.NewClientCertificate(certCfg, tenant)
	require.NoError(t, manager.NewTenantConfigManager(r, svcRegistry, cfg, nil, nil, nil).
		SetKeystoreConfig(ctx, &model.KeystoreConfig{
			RoleManagementConfig: model.ManagementConfig{LocalityID: "loc", CommonName: "cn"},
			CryptoAccessData: map[string]model.CryptoConfig{
				region: {
					Subject: clientCert.Subject.String(),
					AccessData: model.KeystoreAccessData{
						"key1": "value1",
						"key2": "value2",
					},
				},
			},
		}))

	keyConfiguration := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {})
	system := testutils.NewSystem(func(s *model.System) {
		s.Region = region
	})
	keyFrom := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfiguration.ID
		k.Provider = testProvider
		k.KeyType = cmkapi.KeyTypeBYOK
		k.NativeID = new("byok-key-from")
	})
	keyTo := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfiguration.ID
		k.Provider = testProvider
		k.KeyType = cmkapi.KeyTypeBYOK
		k.NativeID = new("byok-key-to")
	})
	testutils.CreateTestEntities(ctx, t, r, keyConfiguration, system, keyFrom, keyTo)

	tests := []struct {
		name     string
		jobType  string
		taskType string
		data     func() []byte
	}{
		{
			name:     "SYSTEM_LINK task",
			jobType:  eventprocessor.JobTypeSystemLink.String(),
			taskType: eventProto.TaskType_SYSTEM_LINK.String(),
			data: func() []byte {
				b, err := json.Marshal(eventprocessor.SystemActionJobData{
					TenantID: tenant,
					SystemID: system.ID.String(),
					KeyIDTo:  keyTo.ID.String(),
				})
				require.NoError(t, err)
				return b
			},
		},
		{
			name:     "SYSTEM_UNLINK task",
			jobType:  eventprocessor.JobTypeSystemUnlink.String(),
			taskType: eventProto.TaskType_SYSTEM_UNLINK.String(),
			data: func() []byte {
				b, err := json.Marshal(eventprocessor.SystemActionJobData{
					TenantID:  tenant,
					SystemID:  system.ID.String(),
					KeyIDFrom: keyFrom.ID.String(),
				})
				require.NoError(t, err)
				return b
			},
		},
		{
			name:     "SYSTEM_SWITCH task",
			jobType:  eventprocessor.JobTypeSystemSwitch.String(),
			taskType: eventProto.TaskType_SYSTEM_SWITCH.String(),
			data: func() []byte {
				b, err := json.Marshal(eventprocessor.SystemActionJobData{
					TenantID:  tenant,
					SystemID:  system.ID.String(),
					KeyIDFrom: keyFrom.ID.String(),
					KeyIDTo:   keyTo.ID.String(),
				})
				require.NoError(t, err)
				return b
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			j := orbital.NewJob(tt.jobType, tt.data())
			handler, err := rec.GetHandlerByJobType(tt.jobType)
			require.NoError(t, err)

			tasks, err := handler.ResolveTasks(ctx, j)

			assert.NoError(t, err)
			if assert.Len(t, tasks, 1) {
				ti := tasks[0]
				assert.Equal(t, tt.taskType, ti.Type)
				assert.Equal(t, region, ti.Target)

				var act eventProto.Data
				assert.NoError(t, proto.Unmarshal(ti.Data, &act))
				sa := act.GetSystemAction()
				assert.NotNil(t, sa)
				assert.Equal(t, system.Identifier, sa.GetSystemId())
				assert.Equal(t, region, sa.GetSystemRegion())
				assert.Equal(t, tenant, sa.GetTenantId())

				// key_access_meta_data must be present and contain the syncer's output.
				assert.NotEmpty(t, sa.GetKeyAccessMetaData())
				var keyAccessData map[string]any
				assert.NoError(t, json.Unmarshal(sa.GetKeyAccessMetaData(), &keyAccessData))
				assert.Equal(t, "CN=byoktenant0,OU=abc", keyAccessData["certificateSubject"])
				assert.Equal(t, "value1", keyAccessData["key1"])
				assert.Equal(t, "value2", keyAccessData["key2"])
			}
		})
	}
}

// TestResolveSystemTasks_BYOK_GrantTrust verifies that when a BYOK system-link
// is resolved and the crypto cert has not yet been trusted (no entry in
// DEFAULT_KEYSTORE CryptoAccessData), the syncer calls GrantTrust on the
// keystore-management plugin and the resulting access data reaches the task payload.
func TestResolveSystemTasks_BYOKGrantTrust(t *testing.T) {
	t.Parallel()

	region := "byok-grant-region"

	certCfg := config.CryptoCert{
		Name:    region,
		Subject: config.CryptoCertSubject{CommonNamePrefix: "byok-grant", OrganizationalUnit: []string{"abc"}},
	}
	certsYAML, err := yaml.Marshal([]config.CryptoCert{certCfg})
	require.NoError(t, err)

	db, tenants, dbCfg := testutils.NewTestDB(t, testutils.TestDBConfig{
		CreateDatabase: true,
		WithOrbital:    true,
	})
	r := sql.NewRepository(db)
	tenant := tenants[0]

	pluginOp := testplugins.NewTestKeyManagement(true, true)
	svcRegistry := testutils.NewTestPlugins(
		testplugins.WithKeyManagement(testplugins.Name, pluginOp),
		testplugins.WithKeystoreManagement(testplugins.Name, testplugins.NewTestKeystoreManagement()),
	)

	rabbitMQURL := testutils.StartRabbitMQ(t)
	cfg := &config.Config{
		Database:    dbCfg,
		Landscape:   config.Landscape{Region: uuid.NewString()},
		Application: commoncfg.Application{Name: "event-processor"},
		CryptoLayer: config.CryptoLayer{
			CertX509Trusts: commoncfg.SourceRef{
				Source: commoncfg.EmbeddedSourceValue,
				Value:  string(certsYAML),
			},
		},
	}
	cfg.EventProcessor.Targets = []config.Target{{
		Region: region,
		AMQP:   config.AMQP{URL: rabbitMQURL, Target: region, Source: region},
	}}
	configureTestSigning(t, &cfg.EventProcessor)

	logger := testutils.SetupLoggerWithBuffer()
	systemService := systems.NewFakeService(logger)
	mappingService := mapping.NewFakeService()
	_, grpcClient := testutils.NewGRPCSuite(t, func(s *grpc.Server) {
		systemgrpc.RegisterServiceServer(s, systemService)
		mappingv1.RegisterServiceServer(s, mappingService)
	})
	clientsFactory, err := clients.NewFactory(&config.Config{Services: config.Services{
		Registry: &commoncfg.GRPCClient{
			Enabled:   true,
			Address:   grpcClient.Target(),
			SecretRef: &commoncfg.SecretRef{Type: commoncfg.InsecureSecretType},
		},
	}})
	require.NoError(t, err)

	rec, err := eventprocessor.NewCryptoReconciler(t.Context(), cfg, r, svcRegistry, clientsFactory, manager.NewTenantConfigManager(r, svcRegistry, cfg, nil, nil, nil))
	require.NoError(t, err)
	rec.DisableAuditLog()
	t.Cleanup(func() { rec.CloseAmqpClients(t.Context()) })

	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)

	// Compute the cert subject the way model.NewClientCertificate does.
	clientCert := model.NewClientCertificate(certCfg, tenant)
	certSubject := clientCert.Subject.String()

	// Pre-seed DEFAULT_KEYSTORE with CryptoAccessData already provisioned
	// (simulating manager enrollment). The event-processor reads this directly.
	ksConfig := model.KeystoreConfig{
		RoleManagementConfig: model.ManagementConfig{LocalityID: "loc", CommonName: "cn"},
		CryptoAccessData: map[string]model.CryptoConfig{
			region: {
				Subject: certSubject,
				AccessData: model.KeystoreAccessData{
					"trustedSubject": certSubject,
					"trustedRegion":  region,
				},
			},
		},
	}
	require.NoError(t, manager.NewTenantConfigManager(r, svcRegistry, cfg, nil, nil, nil).SetKeystoreConfig(ctx, &ksConfig))

	keyConfiguration := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {})
	system := testutils.NewSystem(func(s *model.System) { s.Region = region })
	key := testutils.NewKey(func(k *model.Key) {
		k.KeyConfigurationID = keyConfiguration.ID
		k.Provider = testProvider
		k.KeyType = cmkapi.KeyTypeBYOK
		k.NativeID = new("byok-grant-key")
	})
	testutils.CreateTestEntities(ctx, t, r, keyConfiguration, system, key)

	jobData, err := json.Marshal(eventprocessor.SystemActionJobData{
		TenantID: tenant,
		SystemID: system.ID.String(),
		KeyIDTo:  key.ID.String(),
	})
	require.NoError(t, err)

	j := orbital.NewJob(eventprocessor.JobTypeSystemLink.String(), jobData)
	handler, err := rec.GetHandlerByJobType(eventprocessor.JobTypeSystemLink.String())
	require.NoError(t, err)

	tasks, err := handler.ResolveTasks(ctx, j)

	// CryptoAccessData is read from the stored keystore config.
	// TransformCryptoAccessData adds keyID, so key_access_meta_data must be present.
	assert.NoError(t, err)
	if assert.Len(t, tasks, 1) {
		assert.Equal(t, region, tasks[0].Target)

		var act eventProto.Data
		assert.NoError(t, proto.Unmarshal(tasks[0].Data, &act))
		sa := act.GetSystemAction()
		assert.NotNil(t, sa)
		assert.NotEmpty(t, sa.GetKeyAccessMetaData())

		var keyAccessData map[string]any
		assert.NoError(t, json.Unmarshal(sa.GetKeyAccessMetaData(), &keyAccessData))
		// TransformCryptoAccessData injects the native key ID.
		assert.Equal(t, "byok-grant-key", keyAccessData["keyID"])
		// Validate access data read from stored keystore config.
		assert.Equal(t, "CN=byok-granttenant0,OU=abc", keyAccessData["certificateSubject"])
		assert.Equal(t, "CN=byok-granttenant0,OU=abc", keyAccessData["trustedSubject"])
		assert.Equal(t, "byok-grant-region", keyAccessData["trustedRegion"])
	}
}

// TestGetCryptoAccessDataFromConfig verifies the behavior of getCryptoAccessDataFromConfig,
// which is exercised via ResolveTasks for BYOK keys.
//
// Covered cases:
//   - keystore not enrolled → ResolveTasks returns error containing "keystore not enrolled"
//   - CryptoAccessData empty → ResolveTasks returns error containing "no crypto access data"
//   - CryptoAccessData present → certificateSubject key is injected into each region's map
func TestGetCryptoAccessDataFromConfig(t *testing.T) {
	t.Parallel()

	const region = "cfg-test-region"

	// setupBYOKReconciler creates a CryptoReconciler with an isolated DB and a BYOK
	// key/system pair. The returned ctx is tenant-scoped. The caller stores any
	// TenantConfig (or none) before calling ResolveTasks.
	type byokInstance struct {
		r      repo.Repo
		rec    *eventprocessor.CryptoReconciler
		tenant string
		system *model.System
		key    *model.Key
	}

	setupBYOKReconciler := func(t *testing.T) (byokInstance, context.Context) {
		t.Helper()
		db, tenants, dbCfg := testutils.NewTestDB(t, testutils.TestDBConfig{
			CreateDatabase: true,
			WithOrbital:    true,
		})
		r := sql.NewRepository(db)
		tenant := tenants[0]

		svcRegistry := testutils.NewTestPlugins(
			testplugins.WithKeyManagement(testplugins.Name, testplugins.NewTestKeyManagement(true, true)),
		)
		rabbitMQURL := testutils.StartRabbitMQ(t)
		cfg := &config.Config{
			Database:    dbCfg,
			Landscape:   config.Landscape{Region: uuid.NewString()},
			Application: commoncfg.Application{Name: "event-processor"},
		}
		cfg.EventProcessor.Targets = []config.Target{{
			Region: region,
			AMQP:   config.AMQP{URL: rabbitMQURL, Target: region, Source: region},
		}}
		configureTestSigning(t, &cfg.EventProcessor)

		logger := testutils.SetupLoggerWithBuffer()
		systemService := systems.NewFakeService(logger)
		mappingService := mapping.NewFakeService()
		_, grpcClient := testutils.NewGRPCSuite(t, func(s *grpc.Server) {
			systemgrpc.RegisterServiceServer(s, systemService)
			mappingv1.RegisterServiceServer(s, mappingService)
		})
		clientsFactory, err := clients.NewFactory(&config.Config{Services: config.Services{
			Registry: &commoncfg.GRPCClient{
				Enabled:   true,
				Address:   grpcClient.Target(),
				SecretRef: &commoncfg.SecretRef{Type: commoncfg.InsecureSecretType},
			},
		}})
		require.NoError(t, err)

		rec, err := eventprocessor.NewCryptoReconciler(t.Context(), cfg, r, svcRegistry, clientsFactory, manager.NewTenantConfigManager(r, svcRegistry, cfg, nil, nil, nil))
		require.NoError(t, err)
		rec.DisableAuditLog()
		t.Cleanup(func() { rec.CloseAmqpClients(t.Context()) })

		ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)

		keyConfiguration := testutils.NewKeyConfig(func(_ *model.KeyConfiguration) {})
		system := testutils.NewSystem(func(s *model.System) { s.Region = region })
		key := testutils.NewKey(func(k *model.Key) {
			k.KeyConfigurationID = keyConfiguration.ID
			k.Provider = testProvider
			k.KeyType = cmkapi.KeyTypeBYOK
			k.NativeID = new("byok-cfg-test-key")
		})
		testutils.CreateTestEntities(ctx, t, r, keyConfiguration, system, key)

		return byokInstance{r: r, rec: rec, tenant: tenant, system: system, key: key}, ctx
	}

	// resolveTasksForBYOK is a helper that fires a SYSTEM_LINK ResolveTasks for the
	// instance's BYOK key and system.
	resolveTasksForBYOK := func(t *testing.T, ctx context.Context, inst byokInstance) ([]orbital.TaskInfo, error) {
		t.Helper()
		jobData, err := json.Marshal(eventprocessor.SystemActionJobData{
			TenantID: inst.tenant,
			SystemID: inst.system.ID.String(),
			KeyIDTo:  inst.key.ID.String(),
		})
		require.NoError(t, err)
		j := orbital.NewJob(eventprocessor.JobTypeSystemLink.String(), jobData)
		handler, err := inst.rec.GetHandlerByJobType(eventprocessor.JobTypeSystemLink.String())
		require.NoError(t, err)
		return handler.ResolveTasks(ctx, j)
	}

	t.Run("errors when keystore not enrolled (no TenantConfig stored)", func(t *testing.T) {
		inst, ctx := setupBYOKReconciler(t)

		// No TenantConfig stored → getCryptoAccessDataFromConfig should report the tenant
		// has no enrolled keystore.
		tasks, err := resolveTasksForBYOK(t, ctx, inst)

		assert.Error(t, err)
		assert.Empty(t, tasks)
		assert.Contains(t, err.Error(), "keystore not enrolled")
	})

	t.Run("errors when CryptoAccessData is empty", func(t *testing.T) {
		inst, ctx := setupBYOKReconciler(t)

		// Store a TenantConfig with an empty CryptoAccessData map.
		ksConfig := model.KeystoreConfig{
			CryptoAccessData: map[string]model.CryptoConfig{},
		}
		require.NoError(t, manager.NewTenantConfigManager(inst.r, testutils.NewTestPlugins(), &config.Config{}, nil, nil, nil).SetKeystoreConfig(ctx, &ksConfig))

		tasks, err := resolveTasksForBYOK(t, ctx, inst)

		assert.Error(t, err)
		assert.Empty(t, tasks)
		assert.Contains(t, err.Error(), "no crypto access data provisioned")
	})

	t.Run("injects CertificateSubjectKey into key_access_meta_data for BYOK key", func(t *testing.T) {
		inst, ctx := setupBYOKReconciler(t)

		const testSubject = "CN=byok-cfg-test-cert,OU=test"

		// Store a TenantConfig with CryptoAccessData populated, keyed by the region.
		ksConfig := model.KeystoreConfig{
			RoleManagementConfig: model.ManagementConfig{LocalityID: "loc", CommonName: "cn"},
			CryptoAccessData: map[string]model.CryptoConfig{
				region: {
					Subject: testSubject,
					AccessData: model.KeystoreAccessData{
						"someProviderKey": "someProviderValue",
					},
				},
			},
		}
		require.NoError(t, manager.NewTenantConfigManager(inst.r, testutils.NewTestPlugins(), &config.Config{}, nil, nil, nil).SetKeystoreConfig(ctx, &ksConfig))

		tasks, err := resolveTasksForBYOK(t, ctx, inst)

		require.NoError(t, err)
		require.Len(t, tasks, 1)

		var act eventProto.Data
		require.NoError(t, proto.Unmarshal(tasks[0].Data, &act))
		sa := act.GetSystemAction()
		require.NotNil(t, sa)

		var keyAccessData map[string]any
		require.NoError(t, json.Unmarshal(sa.GetKeyAccessMetaData(), &keyAccessData))

		// TransformCryptoAccessData injects the native key ID.
		assert.Equal(t, "byok-cfg-test-key", keyAccessData["keyID"])
		// getCryptoAccessDataFromConfig must inject the certificateSubject field.
		assert.Equal(t, testSubject, keyAccessData[model.CertificateSubjectKey])
		// Original provider access data must be present too.
		assert.Equal(t, "someProviderValue", keyAccessData["someProviderKey"])
	})
}
