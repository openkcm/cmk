package manager_test

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/openkcm/plugin-sdk/api"
	"github.com/stretchr/testify/assert"

	"github.com/openkcm/cmk/internal/config"
	"github.com/openkcm/cmk/internal/manager"
	"github.com/openkcm/cmk/internal/model"
	"github.com/openkcm/cmk/internal/multitenancy"
	"github.com/openkcm/cmk/internal/pluginregistry/service/api/certificateissuer"
	"github.com/openkcm/cmk/internal/repo"
	"github.com/openkcm/cmk/internal/repo/sql"
	"github.com/openkcm/cmk/internal/testutils"
	cmkcontext "github.com/openkcm/cmk/utils/context"
	"github.com/openkcm/cmk/utils/crypto"
)

type CertificateIssuerMock struct {
	NewCertificateChain func() string
}

func (c CertificateIssuerMock) ServiceInfo() api.Info {
	panic("implement me")
}

func (c CertificateIssuerMock) IssueCertificate(
	_ context.Context,
	_ *certificateissuer.IssueCertificateRequest,
) (*certificateissuer.IssueCertificateResponse, error) {
	return &certificateissuer.IssueCertificateResponse{
		ChainPem: c.NewCertificateChain(),
	}, nil
}

func SetupCertificateManager(
	t *testing.T,
) (*manager.CertificateManager, *multitenancy.DB, string) {
	t.Helper()

	db, tenants, _ := testutils.NewTestDB(t, testutils.TestDBConfig{
		CreateDatabase: true,
	})

	dbRepository := sql.NewRepository(db)

	svcRegistry := testutils.NewTestPlugins()
	cfg := &config.Config{}

	m := manager.NewCertificateManager(
		t.Context(),
		dbRepository,
		svcRegistry,
		cfg,
	)

	return m, db, tenants[0]
}

func TestCertificate_UpdateCertificate(t *testing.T) {
	t.Parallel()

	m, db, tenant := SetupCertificateManager(t)
	assert.NotNil(t, db)
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	r := sql.NewRepository(db)

	now := time.Now()

	expected := []*model.Certificate{
		{
			ID:             uuid.New(),
			Fingerprint:    "Fingerprint1",
			CommonName:     "TestCommonName1",
			State:          model.CertificateStateActive,
			Purpose:        model.CertificatePurposeGeneric,
			CreationDate:   now,
			ExpirationDate: now.AddDate(0, 0, 3),
		},
		{
			ID:             uuid.New(),
			Fingerprint:    "Fingerprint2",
			CommonName:     "TestCommonName2",
			State:          model.CertificateStateActive,
			Purpose:        model.CertificatePurposeGeneric,
			CreationDate:   now,
			ExpirationDate: now.AddDate(0, 0, 3),
		},
	}

	testutils.CreateTestEntities(ctx, t, r, expected[0], expected[1])

	t.Run("Should update certificate", func(t *testing.T) {
		result, err := m.UpdateCertificate(testutils.CreateCtxWithTenant(tenant), &expected[0].ID, false)
		assert.NoError(t, err)
		assert.NotNil(t, result.AutoRotate)

		res, err := m.GetCertificate(testutils.CreateCtxWithTenant(tenant), &expected[0].ID)
		assert.NoError(t, err)
		assert.False(t, res.AutoRotate)

		res, err = m.GetCertificate(testutils.CreateCtxWithTenant(tenant), &expected[1].ID)
		assert.NoError(t, err)
		assert.True(t, res.AutoRotate)
	})
}

func TestCertificateManager_RequestNewCertificate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name                string
		commonName          string
		validationDateUnit  certificateissuer.ValidityType
		validationDateValue int
		purpose             model.CertificatePurpose
		request2time        bool
		statusCode          int
		expectedErr         bool
	}{
		{
			name:                "RequestNewCertificate Purpose Generic Success",
			validationDateUnit:  certificateissuer.Days,
			validationDateValue: 6,
			purpose:             model.CertificatePurposeGeneric,
			request2time:        false,
			statusCode:          http.StatusOK,
			expectedErr:         false,
		},
		{
			name:                "RequestNewCertificate Purpose Generic Error on duplicate",
			validationDateUnit:  certificateissuer.Days,
			validationDateValue: 6,
			purpose:             model.CertificatePurposeGeneric,
			request2time:        true,
			statusCode:          http.StatusOK,
			expectedErr:         true,
		},
		{
			name:                "RequestNewCertificate Purpose HYOKManagement Success",
			validationDateUnit:  certificateissuer.Days,
			validationDateValue: 6,
			purpose:             model.CertificatePurposeHYOKManagement,
			request2time:        false,
			statusCode:          http.StatusOK,
			expectedErr:         false,
		},
		{
			name:                "RequestNewCertificate Purpose HYOKManagement Error not available",
			validationDateUnit:  certificateissuer.Days,
			validationDateValue: 6,
			purpose:             model.CertificatePurposeHYOKManagement,
			request2time:        true,
			statusCode:          http.StatusOK,
			expectedErr:         true,
		},
		{
			name:                "RequestNewCertificate Purpose RoleManagement Success",
			validationDateUnit:  certificateissuer.Days,
			validationDateValue: 6,
			purpose:             model.CertificatePurposeRoleManagement,
			request2time:        false,
			statusCode:          http.StatusOK,
			expectedErr:         false,
		},
		{
			name:                "RequestNewCertificate Purpose RoleManagement Error on duplicate",
			validationDateUnit:  certificateissuer.Days,
			validationDateValue: 6,
			purpose:             model.CertificatePurposeRoleManagement,
			request2time:        true,
			statusCode:          http.StatusOK,
			expectedErr:         true,
		},
		{
			name:                "RequestNewCertificate Purpose KeyManagement Success",
			validationDateUnit:  certificateissuer.Days,
			validationDateValue: 6,
			purpose:             model.CertificatePurposeKeyManagement,
			request2time:        false,
			statusCode:          http.StatusOK,
			expectedErr:         false,
		},
		{
			name:                "RequestNewCertificate Purpose KeyManagement Error on duplicate",
			validationDateUnit:  certificateissuer.Days,
			validationDateValue: 6,
			purpose:             model.CertificatePurposeKeyManagement,
			request2time:        true,
			statusCode:          http.StatusOK,
			expectedErr:         true,
		},
	}

	privateKey, err := crypto.GeneratePrivateKey(manager.DefaultKeyBitSize)
	assert.NoError(t, err)
	m, _, tenant := SetupCertificateManager(t)

	m.SetCertIssuerService(CertificateIssuerMock{NewCertificateChain: func() string {
		return testutils.CreateCertificateChain(t, pkix.Name{
			Country:            []string{"test"},
			Organization:       []string{"test"},
			OrganizationalUnit: []string{"test"},
			Locality:           []string{"test"},
			CommonName:         "test",
		}, privateKey)
	}})

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cert, privateKey, err := m.RequestNewCertificate(
				testutils.CreateCtxWithTenant(tenant),
				privateKey,
				model.RequestCertArgs{
					CertPurpose: tt.purpose,
					Supersedes:  nil,
					CommonName:  "MyCert",
					Locality:    []string{"locality"},
				})

			if tt.request2time {
				cert, privateKey, err = m.RequestNewCertificate(
					testutils.CreateCtxWithTenant(tenant),
					privateKey,
					model.RequestCertArgs{
						CertPurpose: tt.purpose,
						Supersedes:  nil,
						CommonName:  "MyCert",
						Locality:    []string{"locality"},
					})
			}

			if tt.expectedErr {
				assert.Error(t, err)
				assert.Nil(t, cert)
				assert.Nil(t, privateKey)
			} else {
				assert.NoError(t, err)
				assert.NotNil(t, cert)
				assert.NotNil(t, privateKey)
			}
		})
	}
}

func TestRotateExpiredCertificates(t *testing.T) {
	t.Parallel()

	t.Run("Should rotate expired certs", func(t *testing.T) {
		m, db, tenant := SetupCertificateManager(t)
		ctx := testutils.CreateCtxWithTenant(tenant)
		r := sql.NewRepository(db)

		privateKey, err := crypto.GeneratePrivateKey(manager.DefaultKeyBitSize)
		assert.NoError(t, err)

		m.SetPrivateKeyGenerator(func() (*rsa.PrivateKey, error) {
			return privateKey, nil
		})

		m.SetCertIssuerService(CertificateIssuerMock{NewCertificateChain: func() string {
			return testutils.CreateCertificateChain(t, pkix.Name{
				Country:            []string{"test"},
				Organization:       []string{"test"},
				OrganizationalUnit: []string{"test"},
				Locality:           []string{"test"},
				CommonName:         "test",
			}, privateKey)
		}})

		input, _, err := m.RequestNewCertificate(ctx, privateKey,
			model.RequestCertArgs{
				CertPurpose: model.CertificatePurposeHYOKManagement,
				Supersedes:  nil,
				CommonName:  "MyCert",
				Locality:    []string{"locality"},
			})
		assert.NoError(t, err)

		input.ExpirationDate = time.Now().AddDate(-1, 0, 0)
		_, err = r.Patch(ctx, input, *repo.NewQuery())
		assert.NoError(t, err)

		err = m.RotateExpiredCertificates(ctx)
		assert.NoError(t, err)

		cert := &model.Certificate{ID: input.ID}
		_, err = r.First(ctx, cert, *repo.NewQuery())
		assert.NoError(t, err)

		assert.NotEqual(t, input, cert)
	})

	t.Run("Should not rotate expired GENERIC certs", func(t *testing.T) {
		m, db, tenant := SetupCertificateManager(t)
		ctx := testutils.CreateCtxWithTenant(tenant)
		r := sql.NewRepository(db)

		privateKey, err := crypto.GeneratePrivateKey(manager.DefaultKeyBitSize)
		assert.NoError(t, err)

		m.SetPrivateKeyGenerator(func() (*rsa.PrivateKey, error) {
			return privateKey, nil
		})

		m.SetCertIssuerService(CertificateIssuerMock{NewCertificateChain: func() string {
			return testutils.CreateCertificateChain(t, pkix.Name{
				Locality:   []string{"test"},
				CommonName: "test",
			}, privateKey)
		}})

		genericCert, _, err := m.RequestNewCertificate(ctx, privateKey,
			model.RequestCertArgs{
				CertPurpose: model.CertificatePurposeGeneric,
				CommonName:  "GenericCert",
				Locality:    []string{"locality"},
			})
		assert.NoError(t, err)

		genericCert.ExpirationDate = time.Now().AddDate(-1, 0, 0)
		_, err = r.Patch(ctx, genericCert, *repo.NewQuery())
		assert.NoError(t, err)

		err = m.RotateExpiredCertificates(ctx)
		assert.NoError(t, err)

		// GENERIC cert should be unchanged — no new cert created in its place
		count, err := r.Count(ctx, &model.Certificate{}, *repo.NewQuery())
		assert.NoError(t, err)
		assert.Equal(t, 1, count)
	})
}

func TestCertificateManager_RotateCertificate(t *testing.T) {
	t.Parallel()

	privateKey, err := crypto.GeneratePrivateKey(manager.DefaultKeyBitSize)
	assert.NoError(t, err)
	m, _, tenant := SetupCertificateManager(t)

	m.SetPrivateKeyGenerator(func() (*rsa.PrivateKey, error) {
		return privateKey, nil
	})

	m.SetCertIssuerService(CertificateIssuerMock{NewCertificateChain: func() string {
		return testutils.CreateCertificateChain(t, pkix.Name{
			Country:            []string{"test"},
			Organization:       []string{"test"},
			OrganizationalUnit: []string{"test"},
			Locality:           []string{"test"},
			CommonName:         "test",
		}, privateKey)
	}})

	ctx := testutils.CreateCtxWithTenant(tenant)

	origCert, _, err := m.RequestNewCertificate(ctx, privateKey,
		model.RequestCertArgs{
			CertPurpose: model.CertificatePurposeHYOKManagement,
			Supersedes:  nil,
			CommonName:  "MyCert",
			Locality:    []string{"locality"},
		})
	assert.NoError(t, err)

	gotOrigCert, err := m.GetCertificate(ctx, new(origCert.ID))
	assert.NoError(t, err)
	assert.True(t, gotOrigCert.AutoRotate)

	m.SetRotationThreshold(9999) // Want to catch all for testing auto rotate

	// Do first rotation
	rot1Cert, _, err := m.RotateCertificate(ctx,
		model.RequestCertArgs{
			CertPurpose: model.CertificatePurposeHYOKManagement,
			Supersedes:  new(origCert.ID),
			CommonName:  "MyCert",
			Locality:    []string{"locality"},
		})
	assert.NoError(t, err)

	gotOrigCert2, err := m.GetCertificate(ctx, new(origCert.ID))
	assert.NoError(t, err)
	assert.False(t, gotOrigCert2.AutoRotate)

	gotRot1Cert, err := m.GetCertificate(ctx, new(rot1Cert.ID))
	assert.NoError(t, err)
	assert.True(t, gotRot1Cert.AutoRotate)

	// Do second rotation
	rot2Cert, _, err := m.RotateCertificate(ctx,
		model.RequestCertArgs{
			CertPurpose: model.CertificatePurposeHYOKManagement,
			Supersedes:  new(rot1Cert.ID),
			CommonName:  "MyCert",
			Locality:    []string{"locality"},
		})
	assert.NoError(t, err)

	gotOrigCert3, err := m.GetCertificate(ctx, new(origCert.ID))
	assert.NoError(t, err)
	assert.False(t, gotOrigCert3.AutoRotate)

	gotRot1Cert2, err := m.GetCertificate(ctx, new(rot1Cert.ID))
	assert.NoError(t, err)
	assert.False(t, gotRot1Cert2.AutoRotate)

	gotRot2Cert, err := m.GetCertificate(ctx, new(rot2Cert.ID))
	assert.NoError(t, err)
	assert.True(t, gotRot2Cert.AutoRotate)
}

// RequestCapturingIssuerMock issues a real certificate that reflects the CommonName and
// Locality from each request, allowing tests to assert those values on the stored cert.
type RequestCapturingIssuerMock struct {
	t          *testing.T
	privateKey *rsa.PrivateKey
}

func (c RequestCapturingIssuerMock) ServiceInfo() api.Info {
	panic("implement me")
}

func (c RequestCapturingIssuerMock) IssueCertificate(
	_ context.Context,
	req *certificateissuer.IssueCertificateRequest,
) (*certificateissuer.IssueCertificateResponse, error) {
	chain := testutils.CreateCertificateChain(c.t, pkix.Name{
		CommonName: req.CommonName,
		Locality:   req.Localities,
	}, c.privateKey)
	return &certificateissuer.IssueCertificateResponse{
		ChainPem: chain,
	}, nil
}

func setupCertificateManagerWithCapturingMock(
	t *testing.T,
) (*manager.CertificateManager, *multitenancy.DB, string, *rsa.PrivateKey) {
	t.Helper()

	m, db, tenant := SetupCertificateManager(t)

	privateKey, err := crypto.GeneratePrivateKey(manager.DefaultKeyBitSize)
	assert.NoError(t, err)

	m.SetPrivateKeyGenerator(func() (*rsa.PrivateKey, error) { return privateKey, nil })
	m.SetCertIssuerService(RequestCapturingIssuerMock{t: t, privateKey: privateKey})

	return m, db, tenant, privateKey
}

// parseCertLocality decodes the first PEM block from certPEM and returns the cert's
// Subject.Locality so tests can assert on what was actually stored.
func parseCertLocality(t *testing.T, certPEM string) []string {
	t.Helper()

	block, _ := pem.Decode([]byte(certPEM))
	assert.NotNil(t, block, "certPEM should contain a valid PEM block")

	parsed, err := x509.ParseCertificate(block.Bytes)
	assert.NoError(t, err)

	return parsed.Subject.Locality
}

func TestResolveRotationLocality(t *testing.T) {
	t.Parallel()

	m, _, _, privateKey := setupCertificateManagerWithCapturingMock(t)

	const region = "eu-west-1"
	m.SetRegion(region)

	tenantLocality := []string{"tenant-abc-123"}
	regionLocality := []string{region}

	makePEM := func(locality []string) string {
		csr := &x509.CertificateRequest{Subject: pkix.Name{Locality: locality}}
		return string(testutils.CreateCertificatePEM(t, csr, privateKey))
	}

	tests := []struct {
		name             string
		locality         []string
		expectedLocality []string
	}{
		{
			name:             "old cert with tenantID locality is preserved",
			locality:         tenantLocality,
			expectedLocality: tenantLocality,
		},
		{
			name:             "new cert with region locality stays on region",
			locality:         regionLocality,
			expectedLocality: regionLocality,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			certPEM := makePEM(tt.locality)
			got := m.ResolveRotationLocality(certPEM)
			assert.Equal(t, tt.expectedLocality, got)
		})
	}

	t.Run("falls back to region when PEM is empty", func(t *testing.T) {
		got := m.ResolveRotationLocality("")
		assert.Equal(t, regionLocality, got)
	})

	t.Run("falls back to region when cert has no locality", func(t *testing.T) {
		certPEM := makePEM(nil)
		got := m.ResolveRotationLocality(certPEM)
		assert.Equal(t, regionLocality, got)
	})
}

func TestRotateExpiredCertificates_LocalityAndCommonName(t *testing.T) {
	t.Parallel()

	const region = "eu-west-1"
	const tenantLocality = "tenant-abc-123"
	const commonName = "my-cert"

	tests := []struct {
		name             string
		originalLocality string
		expectedLocality string
	}{
		{
			name:             "old cert with tenantID locality rotates with tenantID",
			originalLocality: tenantLocality,
			expectedLocality: tenantLocality,
		},
		{
			name:             "new cert with region locality rotates with region",
			originalLocality: region,
			expectedLocality: region,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, db, tenant, privateKey := setupCertificateManagerWithCapturingMock(t)
			m.SetRegion(region)
			ctx := testutils.CreateCtxWithTenant(tenant)
			r := sql.NewRepository(db)

			// Issue original cert with the test-specific locality.
			origCert, _, err := m.RequestNewCertificate(ctx, privateKey,
				model.RequestCertArgs{
					CertPurpose: model.CertificatePurposeHYOKManagement,
					CommonName:  commonName,
					Locality:    []string{tt.originalLocality},
				})
			assert.NoError(t, err)

			// Back-date it so RotateExpiredCertificates picks it up.
			origCert.CreationDate = time.Now().AddDate(-2, 0, 0)
			origCert.ExpirationDate = time.Now().AddDate(-1, 0, 0)
			_, err = r.Patch(ctx, origCert, *repo.NewQuery())
			assert.NoError(t, err)

			err = m.RotateExpiredCertificates(ctx)
			assert.NoError(t, err)

			// Fetch the newly created rotated cert (latest by creation date).
			rotatedCert, exists, err := m.GetCertificateByPurpose(ctx, model.CertificatePurposeHYOKManagement)
			assert.NoError(t, err)
			assert.True(t, exists)
			assert.NotEqual(t, origCert.ID, rotatedCert.ID)

			// Assert common name is preserved.
			assert.Equal(t, commonName, rotatedCert.CommonName)

			// Assert locality is preserved correctly.
			assert.Equal(t, []string{tt.expectedLocality}, parseCertLocality(t, rotatedCert.CertPEM))
		})
	}
}

func TestGetDefaultHYOKClientCert_RotationLocality(t *testing.T) {
	t.Parallel()

	const region = "eu-west-1"

	tests := []struct {
		name             string
		originalLocality string
		expectedLocality string
	}{
		{
			name:             "old cert with tenantID locality rotates with tenantID",
			originalLocality: "tenant-abc-123",
			expectedLocality: "tenant-abc-123",
		},
		{
			name:             "new cert with region locality rotates with region",
			originalLocality: region,
			expectedLocality: region,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, db, tenant, privateKey := setupCertificateManagerWithCapturingMock(t)
			m.SetRegion(region)
			ctx := testutils.CreateCtxWithTenant(tenant)
			r := sql.NewRepository(db)

			// Issue an original cert with the test-specific locality.
			origCert, _, err := m.RequestNewCertificate(ctx, privateKey,
				model.RequestCertArgs{
					CertPurpose: model.CertificatePurposeHYOKManagement,
					CommonName:  "prefix-" + tenant,
					Locality:    []string{tt.originalLocality},
				})
			assert.NoError(t, err)

			// Back-date it so getDefaultHYOKClientCert treats it as expired.
			origCert.ExpirationDate = time.Now().Add(-1 * time.Hour)
			_, err = r.Patch(ctx, origCert, *repo.NewQuery())
			assert.NoError(t, err)

			rotatedCert, err := m.GetDefaultHYOKClientCert(ctx)
			assert.NoError(t, err)
			assert.NotNil(t, rotatedCert)
			assert.NotEqual(t, origCert.ID, rotatedCert.ID)

			// Assert common name is preserved from the original cert.
			assert.Equal(t, origCert.CommonName, rotatedCert.CommonName)

			// Assert locality is preserved correctly.
			assert.Equal(t, []string{tt.expectedLocality}, parseCertLocality(t, rotatedCert.CertPEM))
		})
	}
}

func TestGetCertificateByPurpose(t *testing.T) {
	t.Parallel()

	m, db, tenant := SetupCertificateManager(t)
	ctx := cmkcontext.CreateTenantContext(t.Context(), tenant)
	r := sql.NewRepository(db)

	t.Run("Should return false on cert not exist", func(t *testing.T) {
		_, exist, err := m.GetCertificateByPurpose(ctx, model.CertificatePurposeHYOKManagement)
		assert.NoError(t, err)
		assert.False(t, exist)
	})

	t.Run("Should return true if cert exists", func(t *testing.T) {
		cert := testutils.NewCertificate(func(c *model.Certificate) {
			c.Purpose = model.CertificatePurposeHYOKManagement
		})
		testutils.CreateTestEntities(ctx, t, r, cert)
		res, exist, err := m.GetCertificateByPurpose(ctx, model.CertificatePurposeHYOKManagement)
		assert.NoError(t, err)
		assert.Equal(t, cert.ID, res.ID)
		assert.True(t, exist)
	})
}

func TestCertificateManager_GetDefaultClientCert(t *testing.T) {
	t.Parallel()

	m, db, tenant := SetupCertificateManager(t)
	r := sql.NewRepository(db)

	privateKey, err := crypto.GeneratePrivateKey(manager.DefaultKeyBitSize)
	assert.NoError(t, err)

	m.SetPrivateKeyGenerator(func() (*rsa.PrivateKey, error) {
		return privateKey, nil
	})
	m.SetCertIssuerService(CertificateIssuerMock{NewCertificateChain: func() string {
		return testutils.CreateCertificateChain(t, pkix.Name{
			Country:            []string{"test"},
			Organization:       []string{"test"},
			OrganizationalUnit: []string{"test"},
			Locality:           []string{"test"},
			CommonName:         "test",
		}, privateKey)
	}})

	ctx := testutils.CreateCtxWithTenant(tenant)

	t.Run("Should get default keystore certificate", func(t *testing.T) {
		// Act
		cert, err := m.GetDefaultKeystoreClientCert(ctx, "locality", "commonName", model.CertificatePurposeRoleManagement)
		// Assert
		assert.NoError(t, err)
		assert.NotNil(t, cert)
	})

	t.Run("Should get default keystore certificate with KeyManagement purpose", func(t *testing.T) {
		// Act
		cert, err := m.GetDefaultKeystoreClientCert(ctx, "locality", "commonName", model.CertificatePurposeKeyManagement)
		// Assert
		assert.NoError(t, err)
		assert.NotNil(t, cert)
	})

	t.Run("Failed to get default keystore certificate with out tenant ID", func(t *testing.T) {
		// Act
		cert, err := m.GetDefaultKeystoreClientCert(t.Context(), "locality", "commonName", model.CertificatePurposeRoleManagement)
		// Assert
		assert.Error(t, err)
		assert.ErrorIs(t, err, manager.ErrGetDefaultKeystoreCertificate)
		assert.Nil(t, cert)
	})

	t.Run("Failed to get default keystore certificate with unsupported purpose", func(t *testing.T) {
		// Act
		cert, err := m.GetDefaultKeystoreClientCert(ctx, "locality", "commonName", model.CertificatePurposeGeneric)
		// Assert
		assert.Error(t, err)
		assert.ErrorIs(t, err, manager.ErrGetDefaultKeystoreCertificate)
		assert.Nil(t, cert)
	})

	t.Run("Failed to get default keystore certificate with DB error", func(t *testing.T) {
		forced := testutils.NewDBErrorForced(db, ErrForced)

		forced.Register()
		defer forced.Unregister()
		// Act
		cert, err := m.GetDefaultKeystoreClientCert(ctx, "locality", "commonName", model.CertificatePurposeRoleManagement)
		// Assert
		assert.Error(t, err)
		assert.Nil(t, cert)
	})

	t.Run("Should get default HYOK certificate", func(t *testing.T) {
		// Act
		cert, err := m.GetDefaultHYOKClientCert(ctx)
		// Assert
		assert.NoError(t, err)
		assert.NotNil(t, cert)
	})

	t.Run("Should rotate default HYOK certificate if invalid", func(t *testing.T) {
		certTime := time.Now().Add(-1 * time.Hour)
		oldCert := testutils.NewCertificate(func(c *model.Certificate) {
			c.Purpose = model.CertificatePurposeHYOKManagement
			c.CreationDate = certTime
			c.ExpirationDate = certTime
		})
		testutils.CreateTestEntities(
			ctx,
			t,
			r,
			oldCert,
		)
		cert, err := m.GetDefaultHYOKClientCert(ctx)
		assert.NoError(t, err)
		assert.LessOrEqual(t, oldCert.ExpirationDate, cert.ExpirationDate)
	})

	t.Run("Failed to get default HYOK certificate with DB error", func(t *testing.T) {
		forced := testutils.NewDBErrorForced(db, ErrForced)

		forced.Register()
		defer forced.Unregister()
		// Act
		cert, err := m.GetDefaultHYOKClientCert(ctx)
		// Assert
		assert.Error(t, err)
		assert.Nil(t, cert)
	})
}
