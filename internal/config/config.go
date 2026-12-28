package config

import (
	"errors"
	"strings"
	"time"

	"github.com/openkcm/common-sdk/pkg/commoncfg"
	"gopkg.in/yaml.v3"

	plugincatalog "github.com/openkcm/plugin-sdk/pkg/catalog"

	"github.com/openkcm/cmk/internal/errs"
)

var (
	ErrConfigurationValuesError          = errors.New("configuration value error")
	ErrCertificateValidityOutsideRange   = errors.New("certificate validity must not be outside 7 to 30 days")
	ErrRotationThresholdNotBelowValidity = errors.New("certificate rotation threshold must be less than validity")
	ErrNonDefinedTaskType                = errors.New("task type is unknown")
	ErrRepeatedTaskType                  = errors.New("task type is specified more than once")
	ErrCNPrefixLength                    = errors.New("certificate common name prefix cannot exceed 24 characters")

	ErrAMQPEmptyURL      = errors.New("AMQP URL must be specified")
	ErrAMQPEmptyTarget   = errors.New("AMQP target must be specified")
	ErrAMQPEmptySource   = errors.New("AMQP source must be specified")
	ErrTargetEmptyRegion = errors.New("target region must be specified")

	ErrTenantLimitsSystemsBelowMinimum   = errors.New("tenant limits systems must be at least 1")
	ErrTenantLimitsKeyBelowMinimum       = errors.New("tenant limits keys must be at least 1")
	ErrTenantLimitsKeyConfigBelowMinimum = errors.New("tenant limits key configs must be at least 1")

	ErrKeystoreInvalidDefaultRegion = errors.New("keystore default region must match a supported region technicalName")

	ErrInvalidMaxKeyVersions = errors.New("key version limit must be -1 (unlimited) or at least 1")
)

// Config holds all application configuration parameters
type Config struct {
	commoncfg.BaseConfig `mapstructure:",squash" yaml:",inline"`

	Database         Database                     `yaml:"database"`
	DatabaseReplicas []Database                   `yaml:"databaseReplicas"`
	Scheduler        Scheduler                    `yaml:"scheduler"`
	HTTP             HTTPServer                   `yaml:"http"`
	Plugins          []plugincatalog.PluginConfig `yaml:"plugins"`
	Services         Services                     `yaml:"services"`
	Certificates     Certificates                 `yaml:"certificates"`
	Provisioning     Provisioning                 `yaml:"provisioning"`

	ConfigurableContext commoncfg.SourceRef `yaml:"configurableContext"`
	ContextModels       ContextModels       // Loaded with ConfigurableContext

	ClientData  ClientData  `yaml:"clientData"`
	CryptoLayer CryptoLayer `yaml:"cryptoLayer"`

	TenantManager  TenantManager  `yaml:"tenantManager"`
	EventProcessor EventProcessor `yaml:"eventProcessor"`

	KeystorePool KeystorePool `yaml:"keystorePool"`
	Landscape    Landscape    `yaml:"landscape"`
	Workflow     Workflow     `yaml:"workflow"`
	Keys         Keys         `yaml:"keys"`
	Tenant       Tenant       `yaml:"tenant"`
	Notification Notification `yaml:"notification"`
}

// AsyncSigning configures signing of async task payloads. When enabled, CMK signs
// each task payload with SigningKey and verifies incoming payloads against
// TrustedKeys.
type AsyncSigning struct {
	Enabled     bool         `yaml:"enabled"`
	SigningKey  MessageKey   `yaml:"signingKey"`
	TrustedKeys []MessageKey `yaml:"trustedKeys"`
}

type ContextModels struct {
	System System `yaml:"system"`
}

func (c *Config) Validate() error {
	err := c.Scheduler.Validate()
	if err != nil {
		return errs.Wrap(ErrConfigurationValuesError, err)
	}

	err = c.Certificates.Validate()
	if err != nil {
		return errs.Wrap(ErrConfigurationValuesError, err)
	}

	err = c.CryptoLayer.Validate()
	if err != nil {
		return errs.Wrap(ErrConfigurationValuesError, err)
	}

	err = c.Tenant.Validate()
	if err != nil {
		return errs.Wrap(ErrConfigurationValuesError, err)
	}

	if len(c.KeystorePool.SupportedRegions) > 0 || c.KeystorePool.DefaultRegion != "" {
		err = c.KeystorePool.Validate()
		if err != nil {
			return errs.Wrap(ErrConfigurationValuesError, err)
		}
	}

	err = c.Landscape.Validate()
	if err != nil {
		return errs.Wrap(ErrConfigurationValuesError, err)
	}

	return nil
}

type CryptoLayer struct {
	CertX509Trusts commoncfg.SourceRef `yaml:"certX509Trusts"`
}

// Certificates holds certificates config
type Certificates struct {
	RootCertURL             string
	ValidityDays            int
	RotationThresholdDays   int
	DefaultTenantCertPrefix string
	DisableHYOKCertAuth     bool `yaml:"disableHYOKCertAuth"` //nolint:tagliatelle
}

const (
	MinCertificateValidityDays = 7
	MaxCertificateValidityDays = 30
	MaxCryptoCNPrefix          = 24
)

type CryptoCertSubject struct {
	Locality           []string `yaml:"locality"`
	OrganizationalUnit []string `yaml:"organizationUnit"` //nolint:tagliatelle
	Organization       []string `yaml:"organization"`
	Country            []string `yaml:"country"`
	CommonNamePrefix   string   `yaml:"commonNamePrefix"`
}

type CryptoCert struct {
	Name    string            `yaml:"name"`
	RootCA  string            `yaml:"rootCA"` //nolint:tagliatelle
	Subject CryptoCertSubject `yaml:"subject"`
}

func (c *CryptoLayer) Validate() error {
	bytes, err := commoncfg.LoadValueFromSourceRef(c.CertX509Trusts)
	if err != nil {
		return err
	}

	var certs []*CryptoCert

	err = yaml.Unmarshal(bytes, &certs)
	if err != nil {
		return err
	}

	for _, c := range certs {
		if len(c.Subject.CommonNamePrefix) > MaxCryptoCNPrefix {
			return ErrCNPrefixLength
		}
	}

	return nil
}

func (c *Certificates) Validate() error {
	if c.ValidityDays < MinCertificateValidityDays ||
		c.ValidityDays > MaxCertificateValidityDays {
		return ErrCertificateValidityOutsideRange
	}

	if c.RotationThresholdDays >= c.ValidityDays {
		return ErrRotationThresholdNotBelowValidity
	}

	return nil
}

// Scheduler holds a scheduler config
type Scheduler struct {
	TaskQueue    Redis
	AsyncSigning AsyncSigning `yaml:"asyncSigning"`
	Tasks        []Task
	taskMap      map[string]Task
}

func (s *Scheduler) Validate() error {
	if err := s.TaskQueue.Sentinel.validate(); err != nil {
		return err
	}

	checkedTasks := make(map[string]struct{}, len(s.Tasks))
	for _, task := range s.Tasks {
		_, found := PeriodicTasks[task.TaskType]
		if !found {
			return ErrNonDefinedTaskType
		}

		_, found = checkedTasks[task.TaskType]
		if found {
			return ErrRepeatedTaskType
		}

		checkedTasks[task.TaskType] = struct{}{}
	}

	return nil
}

func (s *Scheduler) GetTasks() map[string]Task {
	return s.taskMap
}

// Task holds a task config
type Task struct {
	Enabled    *bool         `yaml:"enabled"`
	Cronspec   string        `yaml:"cronspec"`
	TaskType   string        `yaml:"taskType"`
	Retries    *int          `yaml:"retries"`
	TimeOut    time.Duration `yaml:"timeOut"`
	FanOutTask *FanOutTask   `yaml:"fanOutTask"`
}

type FanOutTask struct {
	Enabled bool          `yaml:"enabled"`
	Retries *int          `yaml:"retries"`
	TimeOut time.Duration `yaml:"timeOut"`
}

// Redis holds Redis client config
type Redis struct {
	Host      commoncfg.SourceRef `yaml:"host"`
	Port      string              `yaml:"port"`
	ACL       RedisACL            `yaml:"acl"`
	Sentinel  Sentinel            `yaml:"sentinel"`
	SecretRef commoncfg.SecretRef
}

// Sentinel holds Redis Sentinel client config for high-availability connections.
type Sentinel struct {
	Enabled    bool     `yaml:"enabled"`
	MasterName string   `yaml:"masterName"`
	Addresses  []string `yaml:"addresses"`
}

func (s Sentinel) validate() error {
	if !s.Enabled {
		return nil
	}

	if s.MasterName == "" {
		return ErrSentinelMasterNameEmpty
	}

	if len(s.Addresses) == 0 {
		return ErrSentinelNoAddresses
	}

	return nil
}

type RedisACL struct {
	Enabled  bool                `yaml:"enabled"`
	Password commoncfg.SourceRef `yaml:"password"`
	Username commoncfg.SourceRef `yaml:"username"`
}

// Database holds database config
type Database struct {
	Name       string              `yaml:"name"`
	Port       string              `yaml:"port"`
	Host       commoncfg.SourceRef `yaml:"host"`
	User       commoncfg.SourceRef `yaml:"user"`
	Secret     commoncfg.SourceRef `yaml:"secret"`
	Migrator   Migrator            `yaml:"migrator"`
	Parameters DBParameters        `yaml:"parameters"`
}

type DBParameters struct {
	SSL DBSSL `yaml:"ssl"`
}

type DBSSL struct {
	Mode     string `yaml:"mode"`
	RootCert string `yaml:"rootCert"`
	Cert     string `yaml:"cert"`
	Key      string `yaml:"key"`
}

type Migrator struct {
	Shared MigrationPath `yaml:"shared"`
	Tenant MigrationPath `yaml:"tenant"`
}

type MigrationPath struct {
	Schema string `yaml:"schema"`
	Data   string `yaml:"data"`
}

type System struct {
	Identifier         SystemProperty            `yaml:"identifier" mapstructure:"identifier"`
	Region             SystemProperty            `yaml:"region"  mapstructure:"region"`
	Type               SystemProperty            `yaml:"type" mapstructure:"type"`
	OptionalProperties map[string]SystemProperty `yaml:",inline" mapstructure:",remain"`
}

func (s System) SearchableOptions() map[string]SystemProperty {
	options := map[string]SystemProperty{}

	for key, property := range map[string]SystemProperty{
		"identifier": s.Identifier,
		"region":     s.Region,
		"type":       s.Type,
	} {
		if property.Searchable {
			options[key] = property
		}
	}

	for key, property := range s.OptionalProperties {
		if property.Searchable {
			options[key] = property
		}
	}

	return options
}

func (s System) AllowsType(systemType string) bool {
	if systemType == "" {
		return false
	}
	types := s.Type.Enum
	for _, allowed := range types {
		if strings.EqualFold(systemType, allowed) {
			return true
		}
	}
	return false
}

type SystemProperty struct {
	DisplayName string   `yaml:"displayName" mapstructure:"displayName"`
	Internal    bool     `yaml:"internal" mapstructure:"internal"`
	Searchable  bool     `yaml:"searchable" mapstructure:"searchable"`
	Optional    bool     `yaml:"optional" mapstructure:"optional"`
	Default     any      `yaml:"default" mapstructure:"default"`
	Enum        []string `yaml:"enum,omitempty" mapstructure:"enum"`
}

// Services holds services config
type Services struct {
	Registry       *commoncfg.GRPCClient `yaml:"registry" mapstructure:"registry"`
	SessionManager *commoncfg.GRPCClient `yaml:"sessionManager" mapstructure:"sessionManager"`
}

// HTTPServer holds http server config
type HTTPServer struct {
	Address           string        `yaml:"address" default:":8080"`
	ShutdownTimeout   time.Duration `yaml:"shutdownTimeout" default:"5s"`
	ReadHeaderTimeout time.Duration `yaml:"readHeaderTimeout" default:"5s"`
	ReadTimeout       time.Duration `yaml:"readTimeout" default:"10s"`
	WriteTimeout      time.Duration `yaml:"writeTimeout" default:"20s"`
	IdleTimeout       time.Duration `yaml:"idleTimeout" default:"120s"`
	SwaggerEnabled    bool          `yaml:"swaggerEnabled" default:"false"`
}

type TenantManager struct {
	Signing            TenantManagerSigning `yaml:"signing"`
	SecretRef          commoncfg.SecretRef  `yaml:"secretRef"`
	AMQP               AMQP                 `yaml:"amqp"`
	TerminationTimeout time.Duration        `yaml:"terminationTimeout" default:"48h"`
}

// Validate checks the TenantManager configuration values
func (t *TenantManager) Validate() error {
	if t.SecretRef.Type != commoncfg.MTLSSecretType && t.SecretRef.Type != commoncfg.InsecureSecretType {
		return errs.Wrapf(ErrConfigurationValuesError, "only insecure or mtls secrets are supported for tenant manager")
	}

	err := t.AMQP.validate()
	if err != nil {
		return errs.Wrap(ErrConfigurationValuesError, err)
	}

	return nil
}

type EventProcessor struct {
	Signing           EventProcessorSigning `yaml:"signing"`
	SecretRef         commoncfg.SecretRef   `yaml:"secretRef"`
	Targets           []Target              `yaml:"targets"`
	MaxReconcileCount uint64                `yaml:"maxReconcileCount"`
}

// Validate checks the EventProcessor configuration values
func (e *EventProcessor) Validate() error {
	if e.SecretRef.Type != commoncfg.MTLSSecretType && e.SecretRef.Type != commoncfg.InsecureSecretType {
		return errs.Wrapf(
			ErrConfigurationValuesError, "only insecure or mtls secrets are supported for event processor",
		)
	}

	for _, target := range e.Targets {
		err := target.validate()
		if err != nil {
			return errs.Wrap(ErrConfigurationValuesError, err)
		}
	}

	return nil
}

type Target struct {
	TrustedKeys []MessageKey `yaml:"trustedKeys"`
	Region      string       `yaml:"region"`
	AMQP        AMQP         `yaml:"amqp"`
}

func (t *Target) validate() error {
	if t.Region == "" {
		return ErrTargetEmptyRegion
	}

	return t.AMQP.validate()
}

type AMQP struct {
	URL    string `yaml:"url"`
	Target string `yaml:"target"`
	Source string `yaml:"source"`
}

type MessageKey struct {
	Issuer string              `yaml:"issuer"`
	KeyID  string              `yaml:"keyId"`
	Key    commoncfg.SourceRef `yaml:"key"`
}

type TenantManagerSigning struct {
	Enabled     bool         `yaml:"enabled"`
	SigningKey  MessageKey   `yaml:"signingKey"`
	TrustedKeys []MessageKey `yaml:"trustedKeys"`
}

type EventProcessorSigning struct {
	Enabled    bool       `yaml:"enabled"`
	SigningKey MessageKey `yaml:"signingKey"`
}

func (a *AMQP) validate() error {
	if a.URL == "" {
		return ErrAMQPEmptyURL
	}

	if a.Target == "" {
		return ErrAMQPEmptyTarget
	}

	if a.Source == "" {
		return ErrAMQPEmptySource
	}

	return nil
}

// Provisioning config of application
type Provisioning struct {
	InitKeystoreConfig InitKeystoreConfig
}

// ClientData holds signing keys path for client data signature verification
// and other client data fields
type ClientData struct {
	// SigningKeysPath is the path where signing keys are mounted
	SigningKeysPath   string   `yaml:"signingKeysPath"`
	AuthContextFields []string `yaml:"authContextFields"`
}

type InitKeystoreConfig struct {
	Enabled  bool
	Provider string              `yaml:"provider"`
	Value    KeystoreConfigValue `yaml:"value"`
}

type KeystoreConfigValue struct {
	LocalityID           string   `yaml:"localityId" json:"localityId"` //nolint:tagliatelle
	CommonName           string   `yaml:"commonName" json:"commonName"`
	ManagementAccessData any      `yaml:"managementAccessData" json:"managementAccessData"`
	SupportedRegions     []Region `yaml:"supportedRegions" json:"supportedRegions"`
}

type Region struct {
	Name          string `json:"name" yaml:"name" flatten:"name"`
	TechnicalName string `json:"technicalName" yaml:"technicalName" flatten:"technicalName"`
}

type KeystorePool struct {
	Size             int           `yaml:"size" default:"5"`
	Interval         time.Duration `yaml:"interval" default:"1h"`
	FinalizeTimeout  time.Duration `yaml:"finalizeTimeout" default:"48h"`
	SupportedRegions []Region      `yaml:"supportedRegions" json:"supportedRegions"`
	DefaultRegion    string        `yaml:"defaultRegion" json:"defaultRegion"`
}

func (ks *KeystorePool) Validate() error {
	for _, region := range ks.SupportedRegions {
		if region.TechnicalName == ks.DefaultRegion {
			return nil
		}
	}
	return ErrKeystoreInvalidDefaultRegion
}

type Landscape struct {
	Name                   string         `yaml:"name"`
	UIBaseUrl              string         `yaml:"uiBaseUrl"`
	Region                 string         `yaml:"region"`
	DefaultMaxKeyVersions  *int           `yaml:"defaultMaxKeyVersions"`
	ProviderMaxKeyVersions map[string]int `yaml:"providerMaxKeyVersions"`
}

const (
	DefaultMaxKeyVersions = 5
	UnlimitedKeyVersions  = -1
)

// GetMaxVersionsForProvider returns the retained-version limit for the given provider.
// Resolution order: provider-specific entry → landscape default → built-in default (5).
func (l *Landscape) GetMaxVersionsForProvider(provider string) int {
	if limit, ok := l.ProviderMaxKeyVersions[provider]; ok {
		return limit
	}

	if l.DefaultMaxKeyVersions != nil {
		return *l.DefaultMaxKeyVersions
	}

	return DefaultMaxKeyVersions
}

// Validate rejects any limit value that is neither UnlimitedKeyVersions nor a positive integer.
func (l *Landscape) Validate() error {
	for _, limit := range l.ProviderMaxKeyVersions {
		if limit != UnlimitedKeyVersions && limit < 1 {
			return ErrInvalidMaxKeyVersions
		}
	}

	if l.DefaultMaxKeyVersions != nil && *l.DefaultMaxKeyVersions != UnlimitedKeyVersions && *l.DefaultMaxKeyVersions < 1 {
		return ErrInvalidMaxKeyVersions
	}

	return nil
}

// Notification holds configurable branding and text for email notifications.
// deployments override them via Helm values.
type Notification struct {
	// ServiceName is the display name of the service, e.g. "Key Management Service".
	ServiceName string `yaml:"serviceName" default:"Key Management Service"`
	// PortalName is the name of the management UI, e.g. "CMK Portal".
	PortalName string `yaml:"portalName" default:"CMK Portal"`
	// SignOff is the signature used in the email footer, e.g. "Your Key Management Service Team".
	SignOff string `yaml:"signOff" default:"Your Key Management Service Team"`
	// SecurityText is an optional HTML snippet rendered as a security warning block.
	// Leave empty to omit the block. Use HTML formatting for emphasis (bold, underline, colour).
	SecurityText string `yaml:"securityText"`
}

type Workflow struct {
	DefaultRequiredApprovals   int `yaml:"defaultRequiredApprovals"`
	DefaultRetentionPeriodDays int `yaml:"defaultRetentionPeriodDays"`
	DefaultExpiryPeriodDays    int `yaml:"defaultExpiryPeriodDays"`
}

type Keys struct {
	PendingRegistrationTimeout time.Duration `yaml:"pendingRegistrationTimeout" default:"15m"`
	PendingCreationTimeout     time.Duration `yaml:"pendingCreationTimeout"     default:"15m"`
}

const MinTenantLimit = 1

// Tenant holds per-tenant resource limits.
type Tenant struct {
	SystemLimit    int `yaml:"systemLimit" default:"50"`
	KeyLimit       int `yaml:"keyLimit" default:"10"`
	KeyConfigLimit int `yaml:"keyConfigLimit" default:"5"`
}

// Validate checks that tenant limits are within acceptable bounds.
func (tl *Tenant) Validate() error {
	if tl.SystemLimit < MinTenantLimit {
		return ErrTenantLimitsSystemsBelowMinimum
	}
	if tl.KeyLimit < MinTenantLimit {
		return ErrTenantLimitsKeyBelowMinimum
	}
	if tl.KeyConfigLimit < MinTenantLimit {
		return ErrTenantLimitsKeyConfigBelowMinimum
	}

	return nil
}
