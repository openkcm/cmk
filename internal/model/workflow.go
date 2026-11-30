package model

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/openkcm/cmk/internal/authz"
	"github.com/openkcm/cmk/internal/constants"
	"github.com/openkcm/cmk/internal/pluginregistry/service/api/identitymanagement"
	"github.com/openkcm/cmk/utils/enums"
	"github.com/openkcm/cmk/utils/identity"
)

const WorkflowID = "workflow_id"

// Workflow is an action on a data model (artifact) and can be read as <Artifact><ActionType>
// Artifact type is the type of item, identified by ArtifactID and ActionType the executed action
// Parameters will have different values depending on the ActionType.
// Check API Yaml for possible Parameters
//
// e.g. of a workflow
// System Link
//
//nolint:recvcheck
type Workflow struct {
	AutoTimeModel

	ID               uuid.UUID            `gorm:"type:uuid;primaryKey"`
	State            WorkflowState        `gorm:"type:varchar(50);not null"`
	InitiatorID      string               `gorm:"type:varchar(255);not null"`
	initiatorName    string               `gorm:"-:all"`
	Tasks            []WorkflowTask       `gorm:"foreignKey:WorkflowID"`
	ApproverGroupIDs json.RawMessage      `gorm:"type:jsonb"`
	ArtifactType     WorkflowArtifactType `gorm:"type:varchar(50);not null"`
	ArtifactID       uuid.UUID            `gorm:"type:uuid;not null"`
	// ArtifactName is currently a snapshot at time of creation
	ArtifactName           *string                         `gorm:"type:varchar(255)"`
	ActionType             WorkflowActionType              `gorm:"type:varchar(50);not null"`
	Parameters             string                          `gorm:"type:text"`
	ParametersResourceName *string                         `gorm:"type:varchar(255)"`
	ParametersResourceType *WorkflowParametersResourceType `gorm:"type:varchar(50)"`
	FailureReason          string                          `gorm:"type:text"`
	ExpiryDate             *time.Time
	MinimumApprovalCount   int `gorm:"type:integer;default:2"` // Snapshot of minimum approvals at creation time
}

// TableResourceType return the authz resource type
func (m Workflow) TableResourceType() authz.RepoResourceType {
	return authz.RepoResourceTypeWorkflow
}

func (m Workflow) TableName() string {
	return string(m.TableResourceType())
}

func (Workflow) IsSharedModel() bool { return false }

func (m Workflow) CheckAuthz(ctx context.Context,
	authzHandler *authz.Handler[authz.RepoResourceType, authz.RepoAction],
	action authz.RepoAction,
) (bool, error) {
	return authz.CheckAuthz(ctx, authzHandler, m.TableResourceType(), action)
}

func (m Workflow) BeforeDelete(tx *gorm.DB) error {
	// Delete all associated workflow tasks
	return tx.Where(WorkflowID+" = ?", m.ID).Delete(&WorkflowTask{}).Error
}

func (m *Workflow) BeforeSave(tx *gorm.DB) error {
	if m.ExpiryDate == nil {
		m.ExpiryDate = new(time.Now().AddDate(0, 0, constants.DefaultExpiryPeriodDays))
	}
	return nil
}

// Description generates a human-readable description of the workflow based on its action type
func (m Workflow) Description(
	ctx context.Context,
	idm identitymanagement.IdentityManagement,
) (string, error) {
	initiatorName, err := m.GetInitiatorName(ctx, idm)
	if err != nil {
		return "", err
	}
	return m.DescriptionWith(initiatorName), nil
}

// DescriptionWith returns the request description; pass raw InitiatorID when IDM is unavailable.
func (m Workflow) DescriptionWith(initiatorName string) string {
	var description string
	if m.ArtifactType == WorkflowArtifactTypeSystem {
		description = m.buildSystemDescription(initiatorName)
	} else {
		description = m.buildDefaultDescription(initiatorName)
	}
	return description + "."
}

// GetArtifactName returns the artifact name or a default value if nil
func (m Workflow) GetArtifactName() string {
	if m.ArtifactName != nil {
		return *m.ArtifactName
	}
	return ""
}

func (w *Workflow) GetInitiatorName(
	ctx context.Context,
	identityManager identitymanagement.IdentityManagement,
) (string, error) {
	if w.initiatorName != "" {
		return w.initiatorName, nil
	}

	name, err := identity.GetUserName(ctx, identityManager, w.InitiatorID)
	if err != nil {
		return "", err
	}
	w.initiatorName = name
	return name, nil
}

func (t WorkflowActionType) DisplayName() string {
	if name, ok := actionTypeDisplayNames[t]; ok {
		return name
	}
	return string(t)
}

func (t WorkflowArtifactType) DisplayName() string {
	if name, ok := artifactTypeDisplayNames[t]; ok {
		return name
	}
	return string(t)
}

// buildSystemDescription generates a description for SYSTEM artifact workflows
func (m Workflow) buildSystemDescription(initiatorName string) string {
	artifactName := m.GetArtifactName()

	description := fmt.Sprintf(
		"%s requested approval to %s %s",
		initiatorName,
		m.ActionType.DisplayName(),
		m.ArtifactType.DisplayName(),
	)

	if artifactName != "" {
		description += fmt.Sprintf(": '%s'", artifactName)
	}

	if m.Parameters != "" {
		resourceType := m.getParametersResourceType()
		resourceName := m.getParametersResourceName()
		if resourceType != "" && resourceName != "" {
			description += fmt.Sprintf(" to %s: '%s'", resourceType, resourceName)
		}
	}

	return description
}

// getParametersResourceType returns the parameters resource type or empty string if nil
func (m Workflow) getParametersResourceType() string {
	if m.ParametersResourceType != nil {
		return string(*m.ParametersResourceType)
	}
	return ""
}

// getParametersResourceName returns the parameters resource name or empty string if nil
func (m Workflow) getParametersResourceName() string {
	if m.ParametersResourceName != nil {
		return *m.ParametersResourceName
	}
	return ""
}

// buildDefaultDescription generates a default description for workflows
func (m Workflow) buildDefaultDescription(initiatorName string) string {
	artifactName := m.GetArtifactName()

	description := fmt.Sprintf(
		"%s requested approval to %s %s",
		initiatorName,
		m.ActionType.DisplayName(),
		m.ArtifactType.DisplayName(),
	)

	if artifactName != "" {
		description += fmt.Sprintf(": '%s'", artifactName)
	}

	if m.Parameters != "" {
		description += " with parameters: " + m.Parameters
	}

	return description
}

type AssigneeRole string

const (
	AssigneeRoleApprover  AssigneeRole = "APPROVER"
	AssigneeRoleInitiator AssigneeRole = "INITIATOR"
)

var assigneeRoleDisplayNames = map[AssigneeRole]string{
	AssigneeRoleApprover:  "Approve",
	AssigneeRoleInitiator: "Confirm",
}

// DisplayName returns the human-readable action label for the role (e.g. "Approve", "Confirm").
func (r AssigneeRole) DisplayName() string {
	if name, ok := assigneeRoleDisplayNames[r]; ok {
		return name
	}
	return string(r)
}

//nolint:recvcheck
type WorkflowTask struct {
	ID           uuid.UUID    `gorm:"type:uuid;primaryKey"`
	WorkflowID   uuid.UUID    `gorm:"type:uuid;not null"`
	UserID       string       `gorm:"type:varchar(255);not null"`
	userName     string       `gorm:"-:all"`
	AssigneeRole AssigneeRole `gorm:"type:varchar(50);not null;default:'APPROVER'"`
	CreatedAt    time.Time    `gorm:"not null"`
	CompletedAt  *time.Time

	Workflow Workflow     `gorm:"foreignKey:WorkflowID"`
	Approved sql.NullBool `gorm:"default:null"`
}

// TableResourceType return the authz resource type
func (m WorkflowTask) TableResourceType() authz.RepoResourceType {
	return authz.RepoResourceTypeWorkflowTask
}

func (m WorkflowTask) TableName() string {
	return constants.WorkflowTaskTable
}

func (WorkflowTask) IsSharedModel() bool { return false }

func (m WorkflowTask) CheckAuthz(ctx context.Context,
	authzHandler *authz.Handler[authz.RepoResourceType, authz.RepoAction],
	action authz.RepoAction,
) (bool, error) {
	return authz.CheckAuthz(ctx, authzHandler, m.TableResourceType(), action)
}

func (m *WorkflowTask) GetUserName(
	ctx context.Context,
	identityManager identitymanagement.IdentityManagement,
) (string, error) {
	if m.userName != "" {
		return m.userName, nil
	}

	name, err := identity.GetUserName(ctx, identityManager, m.UserID)
	if err != nil {
		return "", err
	}
	m.userName = name
	return name, nil
}

// WorkflowApprover is a deprecated alias; use WorkflowTask.
type WorkflowApprover = WorkflowTask

// WorkflowTaskView is a read-only GORM model backed by the workflow_task_view DB view.
type WorkflowTaskView struct {
	ID            uuid.UUID `gorm:"type:uuid;primaryKey"`
	WorkflowID    uuid.UUID `gorm:"type:uuid"`
	UserID        string    `gorm:"type:varchar(255)"`
	Approved      sql.NullBool
	AssigneeRole  AssigneeRole `gorm:"type:varchar(50)"`
	CreatedAt     time.Time
	CompletedAt   *time.Time
	WorkflowState WorkflowState        `gorm:"type:varchar(50)"`
	ArtifactType  WorkflowArtifactType `gorm:"type:varchar(50)"`
	ArtifactID    uuid.UUID            `gorm:"type:uuid"`
	ArtifactName  *string              `gorm:"type:varchar(255)"`
	ActionType    WorkflowActionType   `gorm:"type:varchar(50)"`
	InitiatorID   string               `gorm:"type:varchar(255)"`
	ExpiryDate    *time.Time
	UpdatedAt     time.Time
}

func (WorkflowTaskView) TableName() string   { return constants.WorkflowTaskViewTable }
func (WorkflowTaskView) IsSharedModel() bool { return false }
func (m WorkflowTaskView) CheckAuthz(ctx context.Context,
	authzHandler *authz.Handler[authz.RepoResourceType, authz.RepoAction],
	action authz.RepoAction,
) (bool, error) {
	return authz.CheckAuthz(ctx, authzHandler, authz.RepoResourceTypeWorkflowTask, action)
}

var (
	ErrInvalidWorkflowState                  = fmt.Errorf("%w: invalid workflow state", ErrValidation)
	ErrInvalidWorkflowArtifactType           = fmt.Errorf("%w: invalid workflow artifact type", ErrValidation)
	ErrInvalidWorkflowActionType             = fmt.Errorf("%w: invalid workflow action type", ErrValidation)
	ErrInvalidWorkflowParametersResourceType = fmt.Errorf("%w: invalid workflow parameters resource type", ErrValidation)
)

//nolint:recvcheck
type WorkflowState string

//nolint:recvcheck
type WorkflowArtifactType string

//nolint:recvcheck
type WorkflowActionType string

//nolint:recvcheck
type WorkflowParametersResourceType string

const (
	WorkflowStateInitial          WorkflowState = "INITIAL"
	WorkflowStateRevoked          WorkflowState = "REVOKED"
	WorkflowStateRejected         WorkflowState = "REJECTED"
	WorkflowStateExpired          WorkflowState = "EXPIRED"
	WorkflowStateWaitApproval     WorkflowState = "WAIT_APPROVAL"
	WorkflowStateWaitConfirmation WorkflowState = "WAIT_CONFIRMATION"
	WorkflowStateExecuting        WorkflowState = "EXECUTING"
	WorkflowStateSuccessful       WorkflowState = "SUCCESSFUL"
	WorkflowStateFailed           WorkflowState = "FAILED"

	WorkflowArtifactTypeKey              WorkflowArtifactType = "KEY"
	WorkflowArtifactTypeKeyConfiguration WorkflowArtifactType = "KEY_CONFIGURATION"
	WorkflowArtifactTypeSystem           WorkflowArtifactType = "SYSTEM"

	WorkflowActionTypeUpdateState   WorkflowActionType = "UPDATE_STATE"
	WorkflowActionTypeUpdatePrimary WorkflowActionType = "UPDATE_PRIMARY"
	WorkflowActionTypeLink          WorkflowActionType = "LINK"
	WorkflowActionTypeUnlink        WorkflowActionType = "UNLINK"
	WorkflowActionTypeSwitch        WorkflowActionType = "SWITCH"
	WorkflowActionTypeDelete        WorkflowActionType = "DELETE"

	WorkflowParametersResourceTypeKey              WorkflowParametersResourceType = "KEY"
	WorkflowParametersResourceTypeKeyConfiguration WorkflowParametersResourceType = "KEY_CONFIGURATION"
)

// actionTypeDisplayNames maps internal action type values to human-readable labels used in notifications.
var actionTypeDisplayNames = map[WorkflowActionType]string{
	WorkflowActionTypeLink:          "Connect",
	WorkflowActionTypeUnlink:        "Disconnect",
	WorkflowActionTypeSwitch:        "Switch",
	WorkflowActionTypeDelete:        "Delete",
	WorkflowActionTypeUpdateState:   "Update State",
	WorkflowActionTypeUpdatePrimary: "Update Primary",
}

// artifactTypeDisplayNames maps internal artifact type values to human-readable labels used in notifications.
var artifactTypeDisplayNames = map[WorkflowArtifactType]string{
	WorkflowArtifactTypeSystem:           "System",
	WorkflowArtifactTypeKey:              "Key",
	WorkflowArtifactTypeKeyConfiguration: "Key Configuration",
}

var WorkflowNonTerminalStates = []WorkflowState{
	WorkflowStateInitial, WorkflowStateWaitApproval, WorkflowStateWaitConfirmation, WorkflowStateExecuting,
}

var WorkflowTerminalStates = []WorkflowState{
	WorkflowStateRevoked, WorkflowStateRejected, WorkflowStateExpired, WorkflowStateSuccessful, WorkflowStateFailed,
}

func (s WorkflowState) String() string                  { return string(s) }
func (t WorkflowArtifactType) String() string           { return string(t) }
func (t WorkflowActionType) String() string             { return string(t) }
func (t WorkflowParametersResourceType) String() string { return string(t) }

func (s WorkflowState) Valid() bool {
	switch s {
	case WorkflowStateInitial, WorkflowStateRevoked, WorkflowStateRejected, WorkflowStateExpired,
		WorkflowStateWaitApproval, WorkflowStateWaitConfirmation, WorkflowStateExecuting,
		WorkflowStateSuccessful, WorkflowStateFailed:
		return true
	}
	return false
}

func (s WorkflowState) Value() (driver.Value, error) {
	return enums.Value(s, ErrInvalidWorkflowState)
}

func (s *WorkflowState) Scan(src any) error {
	return enums.Scan(src, s, ErrInvalidWorkflowState)
}

func (t WorkflowArtifactType) Valid() bool {
	switch t {
	case WorkflowArtifactTypeKey, WorkflowArtifactTypeKeyConfiguration, WorkflowArtifactTypeSystem:
		return true
	}
	return false
}

func (t WorkflowArtifactType) Value() (driver.Value, error) {
	return enums.Value(t, ErrInvalidWorkflowArtifactType)
}

func (t *WorkflowArtifactType) Scan(src any) error {
	return enums.Scan(src, t, ErrInvalidWorkflowArtifactType)
}

func (t WorkflowActionType) Valid() bool {
	switch t {
	case WorkflowActionTypeUpdateState, WorkflowActionTypeUpdatePrimary,
		WorkflowActionTypeLink, WorkflowActionTypeUnlink, WorkflowActionTypeSwitch, WorkflowActionTypeDelete:
		return true
	}
	return false
}

func (t WorkflowActionType) Value() (driver.Value, error) {
	return enums.Value(t, ErrInvalidWorkflowActionType)
}

func (t *WorkflowActionType) Scan(src any) error {
	return enums.Scan(src, t, ErrInvalidWorkflowActionType)
}

func (t WorkflowParametersResourceType) Valid() bool {
	switch t {
	case WorkflowParametersResourceTypeKey, WorkflowParametersResourceTypeKeyConfiguration:
		return true
	}
	return false
}

func (t WorkflowParametersResourceType) Value() (driver.Value, error) {
	return enums.Value(t, ErrInvalidWorkflowParametersResourceType)
}

func (t *WorkflowParametersResourceType) Scan(src any) error {
	return enums.Scan(src, t, ErrInvalidWorkflowParametersResourceType)
}
