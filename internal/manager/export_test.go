package manager

import (
	"context"
	"crypto/rsa"

	"github.com/openkcm/cmk/internal/async"
	"github.com/openkcm/cmk/internal/auditor"
	eventprocessor "github.com/openkcm/cmk/internal/event-processor"
	"github.com/openkcm/cmk/internal/model"
	"github.com/openkcm/cmk/internal/pluginregistry/service/api/certificateissuer"
	"github.com/openkcm/cmk/internal/pluginregistry/service/api/keymanagement"
	"github.com/openkcm/cmk/internal/pluginregistry/service/api/systeminformation"
	wf "github.com/openkcm/cmk/internal/workflow"
)

var GetPluginAlgorithm = getPluginAlgorithm

var ValidateWorkflowConfig = validateWorkflowConfig

func (m *TenantConfigManager) GetTenantConfigsHyokKeystore(ctx context.Context) HYOKKeystore {
	return m.getTenantConfigsHyokKeystore(ctx)
}

func (m *SystemInformation) SetClient(systemInformation systeminformation.SystemInformation) {
	m.svc = systemInformation
}

func (m *SystemManager) SelectEvent(
	ctx context.Context,
	system *model.System,
	newKeyConfig *model.KeyConfiguration,
) (eventprocessor.Event, error) {
	return m.selectEvent(ctx, system, newKeyConfig)
}

func (m *CertificateManager) SetCertIssuerService(certIssuer certificateissuer.CertificateIssuer) {
	m.certIssuer = certIssuer
}

func (m *CertificateManager) SetRotationThreshold(days int) {
	m.cfg.Certificates.RotationThresholdDays = days
}

func (m *CertificateManager) SetPrivateKeyGenerator(generator func() (*rsa.PrivateKey, error)) {
	m.privateKeyGenerator = generator
}

func (m *CertificateManager) GetDefaultKeystoreClientCert(
	ctx context.Context,
	localityID string,
	commonName string,
	purpose model.CertificatePurpose,
) (*model.Certificate, error) {
	return m.getDefaultKeystoreClientCert(ctx, localityID, commonName, purpose)
}

func (m *CertificateManager) GetDefaultHYOKClientCert(
	ctx context.Context,
) (*model.Certificate, error) {
	return m.getDefaultHYOKClientCert(ctx)
}

func (m *CertificateManager) ResolveRotationLocality(certPEM string) []string {
	return m.resolveRotationLocality(certPEM)
}

func (m *CertificateManager) SetRegion(region string) {
	m.cfg.Landscape.Region = region
}

func (m *CertificateManager) GetCertificateByPurpose(
	ctx context.Context,
	purpose model.CertificatePurpose,
) (*model.Certificate, bool, error) {
	return m.getCertificateByPurpose(ctx, purpose)
}

func (w *WorkflowManager) CreateWorkflowTransitionNotificationTask(
	ctx context.Context,
	workflow model.Workflow,
	transition wf.Transition,
	recipients []string,
) error {
	return w.createWorkflowTransitionNotificationTask(ctx, workflow, transition, recipients)
}

func (w *WorkflowManager) SetAsyncClient(client async.Client) {
	w.asyncClient = client
}

func (w *WorkflowManager) ValidateApproverCount(
	ctx context.Context,
	workflow *model.Workflow,
	requiredApprovals int,
) (bool, error) {
	keyConfigs, err := w.getKeyConfigurationsFromArtifact(ctx, workflow)
	if err != nil {
		return false, err
	}
	return w.validateApproverCount(ctx, workflow, requiredApprovals, keyConfigs)
}

func (m *TenantManager) UnmapSystemErrorCanContinue(ctx context.Context, err error) OffboardingStatus {
	return m.unmapSystemErrorCanContinue(ctx, err)
}

func (m *TenantManager) SetSystemForTests(sys System) {
	m.sys = sys
}

func (w *WorkflowManager) GetApproverGroupsFromLegacyField(
	ctx context.Context,
	workflow *model.Workflow,
) ([]*model.Group, error) {
	return w.getApproverGroupsFromLegacyField(ctx, workflow)
}

func (km *KeyManager) ExportedHandleNewKeyVersion(
	ctx context.Context,
	key *model.Key,
	keyResp *keymanagement.GetKeyVersionsResponse,
) error {
	return km.handleKeyVersions(ctx, key, keyResp)
}

func (km *KeyManager) IsNewKeyVersion(
	ctx context.Context,
	key *model.Key,
	keyResp *keymanagement.GetKeyVersionsResponse,
) (bool, error) {
	return km.isNewKeyVersion(ctx, key, keyResp)
}

func (km *KeyManager) SetAuditorForTest(a *auditor.Auditor) {
	km.cmkAuditor = a
}

// CreateKeyRetryDelay exposes the package-level retry delay so tests can set it to
// zero and avoid real waits.
var CreateKeyRetryDelay = &createKeyRetryDelay

// CreateKeyMaxDelay exposes the package-level max delay so tests can zero it alongside CreateKeyRetryDelay.
var CreateKeyMaxDelay = &createKeyMaxDelay

// PendingCreationTimeout exposes the package-level pending creation timeout so tests can override it.
var PendingCreationTimeout = &pendingCreationTimeout

// PendingRegistrationTimeout exposes the package-level pending registration timeout so tests can override it.
var PendingRegistrationTimeout = &pendingRegistrationTimeout

const DefaultKeystoreCertInfix = defaultKeystoreCertInfix

var ExtractErrorDetailMessage = extractErrorDetailMessage

func (km *KeyManager) UpdatePendingKeyErrorDetail(ctx context.Context, key *model.Key, code, reason, msg string) error {
	return km.updatePendingKeyErrorDetail(ctx, key, code, reason, msg)
}

func (km *KeyManager) SetAsyncClient(client async.Client) {
	km.asyncClient = client
}

func (km *KeyManager) EnqueuePendingStateSync(ctx context.Context, key *model.Key) {
	km.enqueuePendingStateSync(ctx, key)
}

func (w *WorkflowManager) CreateAutoAssignApproversAsyncTask(ctx context.Context, workflow model.Workflow) error {
	return w.createAutoAssignApproversAsyncTask(ctx, workflow)
}
