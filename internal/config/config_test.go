package config_test

import (
	"strings"
	"testing"

	"github.com/openkcm/common-sdk/pkg/commoncfg"
	"github.com/stretchr/testify/assert"
	"gopkg.in/yaml.v3"

	"github.com/openkcm/cmk/internal/config"
	"github.com/openkcm/cmk/internal/testutils"
)

func TestSystemSearchableOptions(t *testing.T) {
	s := config.System{
		Identifier: config.SystemProperty{DisplayName: "Identifier", Searchable: true},
		Region:     config.SystemProperty{DisplayName: "Region", Searchable: true},
		OptionalProperties: map[string]config.SystemProperty{
			"searchable": {DisplayName: "Searchable", Searchable: true},
			"hidden":     {DisplayName: "Hidden"},
		},
	}

	assert.Equal(t, map[string]config.SystemProperty{
		"identifier": s.Identifier,
		"region":     s.Region,
		"searchable": s.OptionalProperties["searchable"],
	}, s.SearchableOptions())
}

func TestSystemAllowsType(t *testing.T) {
	tests := []struct {
		name    string
		enum    []string
		value   string
		allowed bool
	}{
		{name: "should fail on value outside of enum", value: "ERROR", allowed: false, enum: []string{"SYSTEM"}},
		{name: "should pass", value: "SYSTEM", allowed: true, enum: []string{"SYSTEM"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := config.System{Type: config.SystemProperty{Enum: tt.enum}}
			assert.Equal(t, tt.allowed, s.AllowsType(tt.value))
		})
	}
}

func TestValidateCertificate(t *testing.T) {
	tests := map[string]struct {
		certs   config.Certificates
		wantErr error
	}{
		"valid: threshold below validity": {
			certs:   config.Certificates{ValidityDays: 7, RotationThresholdDays: 3, DefaultTenantCertPrefix: "prefix"},
			wantErr: nil,
		},
		"validity too short": {
			certs:   config.Certificates{ValidityDays: 6, RotationThresholdDays: 3},
			wantErr: config.ErrCertificateValidityOutsideRange,
		},
		"validity too long": {
			certs:   config.Certificates{ValidityDays: 31, RotationThresholdDays: 3},
			wantErr: config.ErrCertificateValidityOutsideRange,
		},
		"threshold equals validity": {
			certs:   config.Certificates{ValidityDays: 7, RotationThresholdDays: 7},
			wantErr: config.ErrRotationThresholdNotBelowValidity,
		},
		"threshold exceeds validity": {
			certs:   config.Certificates{ValidityDays: 7, RotationThresholdDays: 8},
			wantErr: config.ErrRotationThresholdNotBelowValidity,
		},
		"threshold just below validity": {
			certs:   config.Certificates{ValidityDays: 7, RotationThresholdDays: 6},
			wantErr: nil,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			err := tc.certs.Validate()
			if tc.wantErr != nil {
				assert.ErrorIs(t, err, tc.wantErr)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestValidateCryptoLayer(t *testing.T) {
	t.Run("Should success", func(t *testing.T) {
		cryptoCerts := []config.CryptoCert{
			{
				Name: "crypto-1",
				Subject: config.CryptoCertSubject{
					CommonNamePrefix: "test_",
				},
				RootCA: "test",
			},
		}

		bytes, err := yaml.Marshal(cryptoCerts)
		assert.NoError(t, err)

		certs := config.CryptoLayer{CertX509Trusts: commoncfg.SourceRef{
			Source: commoncfg.EmbeddedSourceValue,
			Value:  string(bytes),
		}}
		assert.NoError(t, certs.Validate())
	})

	t.Run("Should fail on prefix bigger than limit", func(t *testing.T) {
		cryptoCerts := []config.CryptoCert{
			{
				Name: "crypto-1",
				Subject: config.CryptoCertSubject{
					CommonNamePrefix: strings.Repeat("t", config.MaxCryptoCNPrefix+1),
				},
				RootCA: "test",
			},
		}

		bytes, err := yaml.Marshal(cryptoCerts)
		assert.NoError(t, err)

		certs := config.CryptoLayer{CertX509Trusts: commoncfg.SourceRef{
			Source: commoncfg.EmbeddedSourceValue,
			Value:  string(bytes),
		}}
		assert.Error(t, certs.Validate())
	})
}

func TestValidateScheduler(t *testing.T) {
	t.Run("Should successfully validate", func(t *testing.T) {
		scheduler := config.Scheduler{
			Tasks: []config.Task{
				{
					TaskType: config.TypeCertificateTask,
					Cronspec: "@daily",
				},
			},
		}
		assert.NoError(t, scheduler.Validate())
	})

	t.Run("Should fail validation", func(t *testing.T) {
		scheduler := config.Scheduler{
			Tasks: []config.Task{
				{
					TaskType: "UnknownTask",
					Cronspec: "@daily",
				},
			},
		}
		assert.Error(t, scheduler.Validate())
	})

	t.Run("Should validate when sentinel is disabled", func(t *testing.T) {
		scheduler := config.Scheduler{
			TaskQueue: config.Redis{
				Sentinel: config.Sentinel{Enabled: false},
			},
		}
		assert.NoError(t, scheduler.Validate())
	})

	t.Run("Should validate when sentinel is enabled and complete", func(t *testing.T) {
		scheduler := config.Scheduler{
			TaskQueue: config.Redis{
				Sentinel: config.Sentinel{
					Enabled:    true,
					MasterName: "mymaster",
					Addresses:  []string{"sentinel-0:26379"},
				},
			},
		}
		assert.NoError(t, scheduler.Validate())
	})

	t.Run("Should fail when sentinel is enabled without master name", func(t *testing.T) {
		scheduler := config.Scheduler{
			TaskQueue: config.Redis{
				Sentinel: config.Sentinel{
					Enabled:   true,
					Addresses: []string{"sentinel-0:26379"},
				},
			},
		}
		assert.ErrorIs(t, scheduler.Validate(), config.ErrSentinelMasterNameEmpty)
	})

	t.Run("Should fail when sentinel is enabled without addresses", func(t *testing.T) {
		scheduler := config.Scheduler{
			TaskQueue: config.Redis{
				Sentinel: config.Sentinel{
					Enabled:    true,
					MasterName: "mymaster",
				},
			},
		}
		assert.ErrorIs(t, scheduler.Validate(), config.ErrSentinelNoAddresses)
	})
}

func TestValidateTenantLimits(t *testing.T) {
	t.Run("Should successfully validate minimum", func(t *testing.T) {
		tl := config.Tenant{SystemLimit: config.MinTenantLimit, KeyLimit: config.MinTenantLimit, KeyConfigLimit: config.MinTenantLimit}
		assert.NoError(t, tl.Validate())
	})

	t.Run("Should fail validation for Systems below minimum", func(t *testing.T) {
		tl := config.Tenant{SystemLimit: 0, KeyLimit: config.MinTenantLimit}
		err := tl.Validate()
		assert.Error(t, err)
		assert.ErrorIs(t, err, config.ErrTenantLimitsSystemsBelowMinimum)
	})

	t.Run("Should fail validation for Keys below minimum", func(t *testing.T) {
		tl := config.Tenant{SystemLimit: config.MinTenantLimit, KeyLimit: 0}
		err := tl.Validate()
		assert.Error(t, err)
		assert.ErrorIs(t, err, config.ErrTenantLimitsKeyBelowMinimum)
	})

	t.Run("Should fail validation for Key Configs below minimum", func(t *testing.T) {
		tl := config.Tenant{SystemLimit: config.MinTenantLimit, KeyLimit: config.MinTenantLimit, KeyConfigLimit: 0}
		err := tl.Validate()
		assert.Error(t, err)
		assert.ErrorIs(t, err, config.ErrTenantLimitsKeyConfigBelowMinimum)
	})
}

func TestValidateKeystorePool(t *testing.T) {
	pool := config.KeystorePool{
		DefaultRegion: "eu-west-1",
		SupportedRegions: []config.Region{
			{Name: "Europe (Frankfurt)", TechnicalName: "eu-central-1"},
		},
	}

	assert.ErrorIs(t, pool.Validate(), config.ErrKeystoreInvalidDefaultRegion)
}

func TestValidateConfig(t *testing.T) {
	cryptoCerts := []config.CryptoCert{
		{
			Name: "crypto-1",
			Subject: config.CryptoCertSubject{
				CommonNamePrefix: "test_",
			},
			RootCA: "test",
		},
	}

	bytes, err := yaml.Marshal(cryptoCerts)
	assert.NoError(t, err)

	t.Run("Should validate", func(t *testing.T) {
		cfg := config.Config{
			Certificates: config.Certificates{
				ValidityDays: config.MinCertificateValidityDays,
			},
			CryptoLayer: config.CryptoLayer{CertX509Trusts: commoncfg.SourceRef{
				Source: commoncfg.EmbeddedSourceValue,
				Value:  string(bytes),
			}},
			Tenant: config.Tenant{
				SystemLimit:    config.MinTenantLimit,
				KeyLimit:       config.MinTenantLimit,
				KeyConfigLimit: config.MinTenantLimit,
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

		err = cfg.Validate()
		assert.NoError(t, err)

		t.Run("configured pool requires a matching default", func(t *testing.T) {
			cfg := cfg
			cfg.KeystorePool = config.KeystorePool{
				SupportedRegions: []config.Region{{Name: "Europe", TechnicalName: "eu-west-1"}},
			}
			assert.ErrorIs(t, cfg.Validate(), config.ErrKeystoreInvalidDefaultRegion)
			cfg.KeystorePool.DefaultRegion = "eu-central-1"
			assert.ErrorIs(t, cfg.Validate(), config.ErrKeystoreInvalidDefaultRegion)
		})

		t.Run("invalid landscape providerMaxKeyVersions is rejected", func(t *testing.T) {
			cfg := cfg
			cfg.Landscape = config.Landscape{ProviderMaxKeyVersions: map[string]int{"AWS": 0}}
			assert.ErrorIs(t, cfg.Validate(), config.ErrInvalidMaxKeyVersions)
		})

		t.Run("invalid landscape defaultMaxKeyVersions is rejected", func(t *testing.T) {
			cfg := cfg
			zero := 0
			cfg.Landscape = config.Landscape{DefaultMaxKeyVersions: &zero}
			assert.ErrorIs(t, cfg.Validate(), config.ErrInvalidMaxKeyVersions)
		})
	})

	t.Run("Should error on invalid tenant config", func(t *testing.T) {
		cfg := config.Config{
			Certificates: config.Certificates{
				ValidityDays: config.MinCertificateValidityDays,
			},
			CryptoLayer: config.CryptoLayer{CertX509Trusts: commoncfg.SourceRef{
				Source: commoncfg.EmbeddedSourceValue,
				Value:  string(bytes),
			}},
			Tenant: config.Tenant{
				SystemLimit: 0,
			},
		}

		err = cfg.Validate()
		assert.ErrorIs(t, err, config.ErrTenantLimitsSystemsBelowMinimum)
	})
}

func TestValidateTenantManager(t *testing.T) {
	mutator := testutils.NewMutator(func() config.TenantManager {
		return config.TenantManager{
			SecretRef: commoncfg.SecretRef{
				Type: commoncfg.MTLSSecretType,
			},
			AMQP: config.AMQP{ //nolint:gosec // well-known RabbitMQ default credentials used only in tests
				URL:    "amqp://guest:guest@localhost:5672",
				Target: "target",
				Source: "source",
			},
		}
	})

	tests := []struct {
		name   string
		config config.TenantManager
		expErr error
	}{
		{
			name:   "Valid configuration",
			config: mutator(),
		},
		{
			name: "Invalid Secret Type",
			config: mutator(func(tm *config.TenantManager) {
				tm.SecretRef.Type = "unknown"
			}),
			expErr: config.ErrConfigurationValuesError,
		},
		{
			name: "Invalid AMQP URL",
			config: mutator(func(tm *config.TenantManager) {
				tm.AMQP.URL = ""
			}),
			expErr: config.ErrAMQPEmptyURL,
		},
		{
			name: "Invalid AMQP Target",
			config: mutator(func(tm *config.TenantManager) {
				tm.AMQP.Target = ""
			}),
			expErr: config.ErrAMQPEmptyTarget,
		},
		{
			name: "Invalid AMQP Source",
			config: mutator(func(tm *config.TenantManager) {
				tm.AMQP.Source = ""
			}),
			expErr: config.ErrAMQPEmptySource,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.config.Validate()
			if tt.expErr != nil {
				assert.Error(t, err)
				assert.ErrorIs(t, err, tt.expErr)

				return
			}

			assert.NoError(t, err)
		})
	}
}

func TestLandscapeGetMaxVersionsForProvider(t *testing.T) {
	tests := []struct {
		name         string
		versions     map[string]int
		defaultLimit *int
		provider     string
		want         int
	}{
		// ProviderMaxKeyVersions behaviour
		{"nil map falls back to built-in default", nil, nil, "AWS", config.DefaultMaxKeyVersions},
		{"unconfigured provider falls back to built-in default", map[string]int{"AWS": 10}, nil, "GCP", config.DefaultMaxKeyVersions},
		{"configured provider is returned", map[string]int{"AWS": 10, "GCP": 3}, nil, "GCP", 3},
		{"unlimited is returned as-is", map[string]int{"FORTANIX": config.UnlimitedKeyVersions}, nil, "FORTANIX", config.UnlimitedKeyVersions},
		{"lookup is case-sensitive", map[string]int{"AWS": 10}, nil, "aws", config.DefaultMaxKeyVersions},
		// DefaultMaxKeyVersions field behaviour
		{"landscape default is used when provider not in map", nil, new(10), "GCP", 10},
		{"provider-specific value overrides landscape default", map[string]int{"AWS": 3}, new(10), "AWS", 3},
		{"landscape default unlimited", nil, new(config.UnlimitedKeyVersions), "GCP", config.UnlimitedKeyVersions},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := config.Landscape{ProviderMaxKeyVersions: tt.versions, DefaultMaxKeyVersions: tt.defaultLimit}
			assert.Equal(t, tt.want, l.GetMaxVersionsForProvider(tt.provider))
		})
	}
}

func TestLandscapeValidate(t *testing.T) {
	tests := []struct {
		name         string
		versions     map[string]int
		defaultLimit *int
		wantErr      bool
	}{
		// ProviderMaxKeyVersions validation
		{"nil map is valid", nil, nil, false},
		{"positive limits are valid", map[string]int{"AWS": 10, "GCP": 1}, nil, false},
		{"unlimited is valid", map[string]int{"FORTANIX": config.UnlimitedKeyVersions}, nil, false},
		{"zero is rejected", map[string]int{"AWS": 0}, nil, true},
		{"negative other than unlimited is rejected", map[string]int{"AWS": -2}, nil, true},
		// DefaultMaxKeyVersions validation
		{"default limit positive is valid", nil, new(10), false},
		{"default limit unlimited is valid", nil, new(config.UnlimitedKeyVersions), false},
		{"default limit zero is rejected", nil, new(0), true},
		{"default limit negative non-unlimited is rejected", nil, new(-2), true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := config.Landscape{ProviderMaxKeyVersions: tt.versions, DefaultMaxKeyVersions: tt.defaultLimit}
			err := l.Validate()
			if tt.wantErr {
				assert.ErrorIs(t, err, config.ErrInvalidMaxKeyVersions)
				return
			}
			assert.NoError(t, err)
		})
	}
}
