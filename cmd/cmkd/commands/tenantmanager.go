package commands

import (
	"context"
	"fmt"

	"github.com/openkcm/common-sdk/pkg/commoncfg"
	"github.com/openkcm/common-sdk/pkg/logger"
	"github.com/openkcm/common-sdk/pkg/otlp"
	"github.com/openkcm/orbital"
	"github.com/openkcm/orbital/client/amqp"
	"github.com/openkcm/orbital/codec"
	"github.com/samber/oops"
	"github.com/spf13/cobra"

	"github.com/openkcm/cmk/internal/auditor"
	"github.com/openkcm/cmk/internal/authz"
	authz_loader "github.com/openkcm/cmk/internal/authz/loader"
	authz_repo "github.com/openkcm/cmk/internal/authz/repo"
	"github.com/openkcm/cmk/internal/clients"
	"github.com/openkcm/cmk/internal/config"
	"github.com/openkcm/cmk/internal/db"
	eventprocessor "github.com/openkcm/cmk/internal/event-processor"
	cmkflags "github.com/openkcm/cmk/internal/featureflags"
	"github.com/openkcm/cmk/internal/manager"
	"github.com/openkcm/cmk/internal/operator"
	cmkpluginregistry "github.com/openkcm/cmk/internal/pluginregistry"
	"github.com/openkcm/cmk/internal/repo"
	"github.com/openkcm/cmk/internal/repo/sql"
	runcmd "github.com/openkcm/cmk/utils/cmd"
	"github.com/openkcm/cmk/utils/crypto"
	statusserver "github.com/openkcm/cmk/utils/status_server"
)

const logDomain = "tenant-manager"

func NewTenantManager() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "tenant-manager",
		Short: "Start the tenant manager",
		Long:  `Starts the tenant manager that handles tenant lifecycle events via AMQP.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			exitCode := runcmd.RunFuncWithSignalHandling(runTenantManager, runcmd.RunFlags{
				GracefulShutdownSec:     gracefulShutdownSec,
				GracefulShutdownMessage: gracefulShutdownMessage,
				Env:                     "TENANT_MANAGER",
				LoadOptions: []commoncfg.Option{
					commoncfg.WithPaths(
						"/etc/tenant-manager",
						".",
					),
				},
			})
			if exitCode != 0 {
				return fmt.Errorf("%w: tenant-manager exited with code %d", ErrNonZeroExit, exitCode)
			}
			return nil
		},
	}
	cmd.Flags().Int64Var(&gracefulShutdownSec, "graceful-shutdown", 1, "graceful shutdown seconds")
	cmd.Flags().StringVar(&gracefulShutdownMessage, "graceful-shutdown-message",
		"Graceful shutdown in %d seconds", "graceful shutdown message")

	return cmd
}

//nolint:cyclop,funlen
func runTenantManager(ctx context.Context, cfg *config.Config) error {
	err := validateConfig(cfg)
	if err != nil {
		return err
	}

	err = initializeLoggerAndTelemetry(ctx, cfg)
	if err != nil {
		return err
	}

	statusserver.StartStatusServer(ctx, cfg)

	// Feature flag provider initialisation
	err = cmkflags.Init(cfg.FeatureFlags)
	if err != nil {
		return oops.In(logDomain).Wrap(err)
	}

	dbConn, err := db.StartDB(ctx, cfg)
	if err != nil {
		return oops.In(logDomain).Wrapf(err, "Failed to start the database connection")
	}

	target, err := createAMQPClient(ctx, cfg)
	if err != nil {
		return err
	}

	clients, err := validateAndGetClients(cfg)
	if err != nil {
		return err
	}

	svcRegistry, err := cmkpluginregistry.New(ctx, cfg)
	if err != nil {
		return err
	}
	svcRegistry.WatchPlugins(ctx)

	r := sql.NewRepository(dbConn)

	authzRepoLoader := authz_loader.NewRepoAuthzLoader(ctx, r, cfg)
	if authzRepoLoader.AuthzHandler == nil {
		return oops.In(logDomain).Errorf("failed to create authz loader")
	}

	authzRepo := authz_repo.NewAuthzRepo(r, authzRepoLoader)

	tenantManager, tcm, err := createTenantManager(ctx, authzRepoLoader, authzRepo, clients, svcRegistry, cfg)
	if err != nil {
		return err
	}

	groupManager := manager.NewGroupManager(authzRepo, svcRegistry,
		manager.NewUserManager(authzRepo, auditor.New(ctx, cfg)))

	op, err := operator.NewTenantOperator(dbConn, cfg, target, clients, tenantManager, groupManager, tcm, authzRepo)
	if err != nil {
		return oops.In(logDomain).Wrapf(err, "Failed to run operator")
	}

	return op.RunOperator(ctx)
}

func createTenantManager(
	ctx context.Context,
	authzLoader *authz_loader.AuthzLoader[authz.RepoResourceType, authz.RepoAction],
	r repo.Repo,
	clients clients.Factory,
	svcRegistry *cmkpluginregistry.Registry,
	cfg *config.Config,
) (manager.Tenant, *manager.TenantConfigManager, error) {
	cmkAuditor := auditor.New(ctx, cfg)

	eventFactory, err := eventprocessor.NewEventFactory(ctx, cfg, r)
	if err != nil {
		return nil, nil, err
	}

	cm := manager.NewCertificateManager(ctx, r, svcRegistry, cfg)
	um := manager.NewUserManager(r, cmkAuditor)
	rlm := manager.NewResourceLabelManager(r)
	tagm := manager.NewTagManager(rlm)
	kcm := manager.NewKeyConfigManager(r, cm, um, tagm, cmkAuditor, eventFactory, cfg, nil)

	ff := manager.NewFeatureFlags(cfg, svcRegistry, cmkflags.NewClient())
	tcm := manager.NewTenantConfigManager(r, svcRegistry, cfg, cm, ff, nil)
	sys := manager.NewSystemManager(ctx, r, authzLoader, clients, eventFactory, svcRegistry, cfg, kcm, um, tcm)
	km := manager.NewKeyManager(
		r,
		svcRegistry,
		tcm,
		kcm,
		um,
		cm,
		eventFactory,
		cmkAuditor,
		nil,
		cfg,
		ff,
		rlm,
	)

	migrator, err := db.NewMigrator(r, cfg)
	if err != nil {
		return nil, nil, err
	}

	return manager.NewTenantManager(r, sys, km, um, cmkAuditor, migrator), tcm, nil
}

func initializeLoggerAndTelemetry(ctx context.Context, cfg *config.Config) error {
	err := logger.InitAsDefault(cfg.Logger, cfg.Application)
	if err != nil {
		return oops.In(logDomain).Wrapf(err, "Failed to initialise the logger")
	}

	err = otlp.Init(ctx, &cfg.Application, &cfg.Telemetry, &cfg.Logger)
	if err != nil {
		return oops.In(logDomain).Wrapf(err, "Failed to load the telemetry")
	}

	return nil
}

func createAMQPClient(ctx context.Context, cfg *config.Config) (orbital.TargetOperator, error) {
	target := orbital.TargetOperator{}
	if cfg.TenantManager.Signing.Enabled {
		signing := cfg.TenantManager.Signing
		signer, verifier, err := crypto.NewSignatureHandler(signing.SigningKey, signing.TrustedKeys)
		if err != nil {
			return target, oops.In(logDomain).Wrapf(err, "Failed to create signature handler")
		}
		handler, err := orbital.NewResponderSignatureHandler(signer, verifier)
		if err != nil {
			return target, oops.In(logDomain).Wrapf(err, "Failed to create response signature handler")
		}
		target.Signer = handler
		target.Verifier = handler
		target.MustCheckSignature = true
	}
	opts := amqp.WithNoAuth()
	if cfg.TenantManager.SecretRef.Type == commoncfg.MTLSSecretType {
		opts = operator.WithMTLS(cfg.TenantManager.SecretRef.MTLS)
	}

	amqpClient, err := amqp.NewClient(ctx, codec.Proto{}, amqp.ConnectionInfo{
		URL:    cfg.TenantManager.AMQP.URL,
		Target: cfg.TenantManager.AMQP.Target,
		Source: cfg.TenantManager.AMQP.Source,
	}, opts)
	if err != nil {
		return orbital.TargetOperator{}, oops.In(logDomain).Wrapf(err, "Failed to create AMQP client")
	}

	target.Client = amqpClient
	return target, nil
}

func validateAndGetClients(cfg *config.Config) (clients.Factory, error) {
	clientsFactory, err := clients.NewFactory(cfg)
	if err != nil {
		return nil, oops.In(logDomain).Wrapf(err, "Failed to create clients factory")
	}

	if clientsFactory.Registry() == nil || !cfg.Services.Registry.Enabled {
		return nil, oops.In(logDomain).Errorf("Registry client is nil, please check gRPC configuration")
	}

	if clientsFactory.SessionManager() == nil || !cfg.Services.SessionManager.Enabled {
		return nil, oops.In(logDomain).Errorf("session-manager client is nil, please check gRPC configuration")
	}

	return clientsFactory, nil
}

func validateConfig(cfg *config.Config) error {
	err := cfg.TenantManager.Validate()
	if err != nil {
		return oops.In(logDomain).Wrapf(err, "failed to validate tenant-manager configuration")
	}

	if cfg.Services.Registry == nil {
		return oops.In(logDomain).Errorf("registry service configuration is required")
	}

	if cfg.Services.SessionManager == nil {
		return oops.In(logDomain).Errorf("session-manager service configuration is required")
	}

	return nil
}
