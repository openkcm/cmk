package eventprocessor

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/openkcm/common-sdk/pkg/commoncfg"
	"github.com/openkcm/orbital"
	"github.com/openkcm/orbital/client/amqp"
	"github.com/openkcm/orbital/codec"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	goAmqp "github.com/Azure/go-amqp"
	otelAttr "go.opentelemetry.io/otel/attribute"

	"github.com/openkcm/cmk/internal/auditor"
	"github.com/openkcm/cmk/internal/clients"
	"github.com/openkcm/cmk/internal/clients/registry"
	"github.com/openkcm/cmk/internal/config"
	"github.com/openkcm/cmk/internal/errs"
	"github.com/openkcm/cmk/internal/log"
	_ "github.com/openkcm/cmk/internal/multitenancy/postgres"
	serviceapi "github.com/openkcm/cmk/internal/pluginregistry/service/api"
	"github.com/openkcm/cmk/internal/repo"
	"github.com/openkcm/cmk/utils/crypto"
)

const (
	// defaultMaxReconcileCount If want to limit the reconcile period for one task to one day,
	// need maxReconcileCount = 18, as there is an exponential backoff for retries,
	// starting with 10s and limiting at 10240s.
	defaultMaxReconcileCount = 18

	EmbeddedTarget = "embedded"
)

var (
	ErrInvalidJobType            = errors.New("invalid job type")
	ErrUnsupportedJobType        = errors.New("unsupported job type")
	ErrTargetNotConfigured       = errors.New("target not configured for region")
	ErrKeyAccessMetadataNotFound = errors.New("key access metadata not found for system region")
	ErrPluginNotFound            = errors.New("plugin not found for key provider")
	ErrSettingKeyClaim           = errors.New("error setting key claim for system")
	ErrSettingSystemLockedStatus = errors.New("error setting system status to locked")
	ErrUnsupportedRegion         = errors.New("unsupported region")
	ErrNoConnectedRegionsForKey  = errors.New("no connected regions found for key")
	ErrNoTasksResolvedForJob     = errors.New("no tasks resolved for the job")
	ErrKeyRotateMismatchedKeyIDs = errors.New("system key rotate requires identical key IDs")
)

type Option func(manager *orbital.Manager)

func WithMaxPendingReconciles(n uint64) Option {
	return func(m *orbital.Manager) {
		m.Config.MaxPendingReconciles = n
	}
}

func WithConfirmJobAfter(d time.Duration) Option {
	return func(m *orbital.Manager) {
		m.Config.ConfirmJobAfter = d
	}
}

func WithExecInterval(d time.Duration) Option {
	return func(m *orbital.Manager) {
		m.Config.ReconcileWorkerConfig.ExecInterval = d
		m.Config.CreateTasksWorkerConfig.ExecInterval = d
		m.Config.ConfirmJobWorkerConfig.ExecInterval = d
		m.Config.NotifyWorkerConfig.ExecInterval = d
	}
}

// CryptoReconciler is responsible for handling orbital jobs and managing the lifecycle of systems in CMK.
type CryptoReconciler struct {
	repo          repo.Repo
	manager       *orbital.Manager
	targets       map[string]struct{}
	initiators    []orbital.Initiator
	svcRegistry   serviceapi.Registry
	jobHandlerMap map[JobType]JobHandler
	tracer        trace.Tracer
}

// NewCryptoReconciler creates a new CryptoReconciler instance.
//
//nolint:funlen
func NewCryptoReconciler(
	ctx context.Context,
	cfg *config.Config,
	repository repo.Repo,
	svcRegistry serviceapi.Registry,
	clientsFactory clients.Factory,
	tenantConfigStore TenantConfigStore,
	opts ...Option,
) (*CryptoReconciler, error) {
	orbRepo, err := createOrbitalRepository(ctx, cfg.Database)
	if err != nil {
		return nil, errs.Wrapf(err, "failed to create orbital repository")
	}

	targets, err := createAMQPTargets(ctx, &cfg.EventProcessor)
	if err != nil {
		return nil, errs.Wrapf(err, "failed to create targets")
	}

	targetMap := make(map[string]struct{})
	initiators := make([]orbital.Initiator, 0)

	for region := range targets {
		targetMap[region] = struct{}{}
		initiators = append(initiators, targets[region].Client)
	}

	cmkAuditor := auditor.New(ctx, cfg)
	tracer := getTracer(cfg)

	reconciler := &CryptoReconciler{
		repo:        repository,
		tracer:      tracer,
		targets:     targetMap,
		initiators:  initiators,
		svcRegistry: svcRegistry,
	}

	var registry registry.Service
	if clientsFactory != nil {
		registry = clientsFactory.Registry()
	} else {
		log.Warn(ctx, "Creating CryptoReconciler without registry client")
	}

	managerOpts := []orbital.ManagerOptsFunc{
		orbital.WithTargets(targets),
		orbital.WithJobConfirmFunc(reconciler.confirmJob),
		orbital.WithJobDoneEventFunc(reconciler.jobDoneFunc),
		orbital.WithJobFailedEventFunc(reconciler.jobFailedFunc),
		orbital.WithJobCanceledEventFunc(reconciler.jobCanceledFunc),
	}

	mc, err := orbital.NewMetricCollector(otel.GetMeterProvider())
	if err != nil {
		log.Error(ctx, "Failed to initiate metric collector for event-processor", err)
	}
	if mc != nil {
		managerOpts = append(managerOpts, orbital.WithManagerMetrics(mc))
	}

	manager, err := orbital.NewManager(orbRepo, reconciler.resolveTasks(), managerOpts...)
	if err != nil {
		return nil, errs.Wrapf(err, "failed to create orbital manager")
	}

	manager.Config.MaxPendingReconciles = getMaxReconcileCount(&cfg.EventProcessor)
	for _, opt := range opts {
		opt(manager)
	}

	reconciler.manager = manager

	systemResolver := &SystemTaskInfoResolver{
		repo:              repository,
		svcRegistry:       svcRegistry,
		targets:           targetMap,
		cfg:               cfg,
		tenantConfigStore: tenantConfigStore,
	}

	keyResolver := &KeyTaskInfoResolver{
		repo:    repository,
		targets: targetMap,
		cfg:     cfg,
	}

	jobHandlerMap := map[JobType]JobHandler{
		JobTypeSystemLink:   NewSystemLinkJobHandler(repository, registry, cmkAuditor, manager, systemResolver),
		JobTypeSystemUnlink: NewSystemUnlinkJobHandler(repository, registry, cmkAuditor, manager, systemResolver),
		JobTypeSystemUnlinkDecommission: NewSystemUnlinkDecommissionJobHandler(
			repository, registry, cmkAuditor, manager, systemResolver),
		JobTypeSystemSwitch:      NewSystemSwitchJobHandler(repository, registry, cmkAuditor, manager, systemResolver),
		JobTypeSystemSwitchNewPK: NewSystemSwitchJobHandler(repository, registry, cmkAuditor, manager, systemResolver),
		JobTypeSystemKeyRotate:   NewSystemKeyRotateJobHandler(repository, cmkAuditor, manager, systemResolver),
		JobTypeKeyEnable:         NewKeyJobHandler(keyResolver),
		JobTypeKeyDisable:        NewKeyJobHandler(keyResolver),
		JobTypeKeyDelete:         NewKeyJobHandler(keyResolver),
		JobTypeKeyDetach:         NewKeyDetachJobHandler(repository, cmkAuditor, manager, keyResolver),
	}
	reconciler.jobHandlerMap = jobHandlerMap

	return reconciler, nil
}

// Start starts the orbital manager.
func (c *CryptoReconciler) Start(ctx context.Context) error {
	return c.manager.Start(ctx)
}

func (c *CryptoReconciler) CloseAmqpClients(ctx context.Context) {
	for _, initiator := range c.initiators {
		if amqpClient, ok := initiator.(*amqp.Client); ok {
			_ = amqpClient.Close(ctx)
		}
	}
}

func (c *CryptoReconciler) GetHandlerByJobType(jobType string) (JobHandler, error) {
	handler, ok := c.jobHandlerMap[JobType(jobType)]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedJobType, jobType)
	}
	return handler, nil
}

// resolveTasks is called to resolve tasks for a job.
//
//nolint:nilerr
func (c *CryptoReconciler) resolveTasks() orbital.TaskResolveFunc {
	return func(ctx context.Context, job orbital.Job, _ orbital.TaskResolverCursor) (orbital.TaskResolverResult, error) {
		handler, err := c.GetHandlerByJobType(job.Type)
		if err != nil {
			return orbital.CancelTaskResolver("unsupported job type: " + job.Type), nil
		}

		var tasks []orbital.TaskInfo
		err = c.trace(ctx, job, "ResolveTasks", func(ctx context.Context, job orbital.Job) error {
			tasks, err = handler.ResolveTasks(ctx, job)
			return err
		})
		if err != nil {
			return orbital.CancelTaskResolver(GetOrbitalError(ctx, err)), nil
		}

		if len(tasks) == 0 {
			return orbital.CancelTaskResolver(GetOrbitalError(ctx, ErrNoTasksResolvedForJob)), nil
		}

		return orbital.CompleteTaskResolver().WithTaskInfo(tasks), nil
	}
}

// confirmJob is called to confirm if a job can be processed.
func (c *CryptoReconciler) confirmJob(ctx context.Context, job orbital.Job) (orbital.JobConfirmerResult, error) {
	handler, err := c.GetHandlerByJobType(job.Type)
	if err != nil {
		return orbital.CancelJobConfirmer("unsupported job type: " + job.Type), err
	}

	var result orbital.JobConfirmerResult
	err = c.trace(ctx, job, "ConfirmJob", func(ctx context.Context, job orbital.Job) error {
		result, err = handler.HandleJobConfirm(ctx, job)
		return err
	})

	return result, err
}

// jobDoneFunc is called when a job is marked as done
func (c *CryptoReconciler) jobDoneFunc(ctx context.Context, job orbital.Job) error {
	handler, err := c.GetHandlerByJobType(job.Type)
	if err != nil {
		return err
	}

	return c.trace(ctx, job, "JobDone", handler.HandleJobDoneEvent)
}

// jobFailedFunc is called when a job is marked as failed
func (c *CryptoReconciler) jobFailedFunc(ctx context.Context, job orbital.Job) error {
	handler, err := c.GetHandlerByJobType(job.Type)
	if err != nil {
		return err
	}

	return c.trace(ctx, job, "JobFailed", handler.HandleJobFailedEvent)
}

// jobCanceledFunc is called when a job is marked as canceled
func (c *CryptoReconciler) jobCanceledFunc(ctx context.Context, job orbital.Job) error {
	handler, err := c.GetHandlerByJobType(job.Type)
	if err != nil {
		return err
	}

	return c.trace(ctx, job, "JobCanceled", handler.HandleJobCanceledEvent)
}

func (c *CryptoReconciler) trace(
	ctx context.Context,
	job orbital.Job,
	actionName string,
	f func(ctx context.Context, job orbital.Job) error,
) error {
	if c.tracer == nil {
		return f(ctx, job)
	}

	ctx, span := c.tracer.Start(ctx, actionName+":"+job.Type)
	defer span.End()

	span.SetAttributes(
		otelAttr.String("job.id", job.ID.String()),
		otelAttr.String("job.type", job.Type),
	)

	err := f(ctx, job)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}

	return err
}

func getMaxReconcileCount(cfg *config.EventProcessor) uint64 {
	if cfg.MaxReconcileCount <= 0 {
		return defaultMaxReconcileCount
	}

	return cfg.MaxReconcileCount
}

// createTargets initializes the AMQP clients for each manager target defined in the orbital configuration.
func createAMQPTargets(ctx context.Context, cfg *config.EventProcessor) (map[string]orbital.TargetManager, error) {
	targets := make(map[string]orbital.TargetManager)

	options, err := getAMQPOptions(cfg)
	if err != nil {
		return nil, err
	}

	for _, r := range cfg.Targets {
		target := orbital.TargetManager{}
		if cfg.Signing.Enabled {
			signer, verifier, err := crypto.NewSignatureHandler(cfg.Signing.SigningKey, r.TrustedKeys)
			if err != nil {
				return nil, err
			}
			handler, err := orbital.NewInitiatorSignatureHandler(signer, verifier)
			if err != nil {
				return nil, err
			}
			target.Signer = handler
			target.Verifier = handler
			target.MustCheckSignature = true
		}
		connInfo := amqp.ConnectionInfo{
			URL:    r.AMQP.URL,
			Target: r.AMQP.Target,
			Source: r.AMQP.Source,
		}

		client, err := amqp.NewClient(ctx, &codec.Proto{}, connInfo, options...)
		if err != nil {
			return nil, fmt.Errorf("failed to create AMQP client for responder %s: %w", r.Region, err)
		}

		target.Client = client
		targets[r.Region] = target
	}

	return targets, nil
}

func getAMQPOptions(cfg *config.EventProcessor) ([]amqp.ClientOption, error) {
	var opts []amqp.ClientOption
	switch cfg.SecretRef.Type {
	case commoncfg.InsecureSecretType:
		opts = append(opts, amqp.WithNoAuth())
	case commoncfg.MTLSSecretType:
		tlsConfig, err := commoncfg.LoadMTLSConfig(&cfg.SecretRef.MTLS)
		if err != nil {
			return nil, errs.Wrap(config.ErrLoadMTLSConfig, err)
		}
		opts = append(opts, func(o *goAmqp.ConnOptions) error {
			o.TLSConfig = tlsConfig
			o.SASLType = goAmqp.SASLTypeExternal("")

			return nil
		})
	case commoncfg.BasicSecretType:
		username, err := commoncfg.ExtractValueFromSourceRef(&cfg.SecretRef.Basic.Username)
		if err != nil {
			return nil, errs.Wrap(config.ErrLoadUsernameConfig, err)
		}

		pwd, err := commoncfg.ExtractValueFromSourceRef(&cfg.SecretRef.Basic.Password)
		if err != nil {
			return nil, errs.Wrap(config.ErrLoadPasswordConfig, err)
		}

		opts = append(opts, amqp.WithBasicAuth(string(username), string(pwd)))
	default:
		// everything else is ignore intentionally
	}

	return opts, nil
}

func getTracer(cfg *config.Config) trace.Tracer {
	if !cfg.Telemetry.Traces.Enabled {
		return nil
	}

	tracer := otel.Tracer(cfg.Application.Name)

	return tracer
}
