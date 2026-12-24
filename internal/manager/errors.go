package manager

import (
	"errors"
)

var (
	ErrIncompatibleQueryField = errors.New("incompatible query field")

	ErrLoadCryptoCerts           = errors.New("failed to load crypto certs")
	ErrUnmarshalCryptoCerts      = errors.New("failed to unmarshal crypto certs")
	ErrSetCryptoCerts            = errors.New("failed to set crypto certs")
	ErrPluginNotFound            = errors.New("plugin not found")
	ErrConfigNotFound            = errors.New("config not found")
	ErrKeyCreationFailed         = errors.New("failed to create key in provider")
	ErrKeyRegistration           = errors.New("failed to register key from provider")
	ErrKeyRegistrationAuthFailed = errors.New(
		"HYOK key registration failed: authentication error, pending async retry",
	)
	ErrUnsupportedKeyAlgorithm = errors.New("unsupported key algorithm")
	ErrInvalidKeyState         = errors.New("invalid key state")
	ErrHYOKKeyActionNotAllowed = errors.New("HYOK key action not allowed")
	ErrBYOKNotAllowed          = errors.New("BYOK is not enabled for this provider")
	ErrHYOKNotAllowed          = errors.New("HYOK is not enabled for this provider")
	ErrNameCannotBeEmpty       = errors.New("name field cannot be empty")
	ErrEventSendingFailed      = errors.New("failed to send event")
	ErrConvertAccessData       = errors.New("failed to convert access data")

	ErrGetTags      = errors.New("failed to get tags")
	ErrDeletingTags = errors.New("failed to delete tags")
	ErrCreateTag    = errors.New("failed to create tag")

	ErrQueryLabelList        = errors.New("failed to query label list")
	ErrFetchLabel            = errors.New("failed to fetch label")
	ErrInsertLabel           = errors.New("failed to insert label")
	ErrUpdateLabelDB         = errors.New("failed to update label")
	ErrDeleteLabelDB         = errors.New("failed to delete label")
	ErrEmptyInputLabelDB     = errors.New("label key must not be empty")
	ErrSystemTagKeyForbidden = errors.New("system.tag is a reserved label key")

	ErrCreateKeyConfiguration       = errors.New("failed to create key configuration")
	ErrConnectedSystemToKeyConfig   = errors.New("system is connected to keyconfig")
	ErrConnectedKeysToKeyConfig     = errors.New("keys are connected to keyconfig")
	ErrInvalidKeyAdminGroup         = errors.New("invalid keyconfig admin group")
	ErrDeleteKeyConfiguration       = errors.New("failed to delete key configuration")
	ErrQueryKeyConfigurationList    = errors.New("failed to query key configuration list")
	ErrGettingKeyConfigByID         = errors.New("failed to get key configuration by ID")
	ErrKeyConfigurationNotFound     = errors.New("KeyConfiguration not found")
	ErrKeyConfigurationIDNotFound   = errors.New("KeyConfigurationID not found")
	ErrFailedToInitProvider         = errors.New("failed to init provider")
	ErrFailedToEnableProviderKey    = errors.New("failed to enable provider key")
	ErrFailedToDisableProviderKey   = errors.New("failed to disable provider key")
	ErrFailedToDeleteProvider       = errors.New("failed to delete provider")
	ErrGetProviderKey               = errors.New("failed to get provider key")
	ErrGetProviderKeyVersions       = errors.New("failed to get provider key versions")
	ErrGetImportParamsFromProvider  = errors.New("failed to get import parameters from provider")
	ErrImportKeyMaterialsToProvider = errors.New("failed to import key materials to provider")
	ErrKeyIsNotEnabled              = errors.New("key is not enabled")
	ErrKeyIsDeleted                 = errors.New("key is deleted")
	ErrKeyInPendingState            = errors.New(
		"operation not allowed: key is in a pending state",
	)
	ErrProvisioningTimeout           = errors.New("provisioning timeout")
	ErrPendingImportStateNotEditable = errors.New(
		"key state cannot be changed while pending import",
	)
	ErrKeyStateNotDeletable = errors.New("key state does not allow deletion")

	ErrGetKeyDB                      = errors.New("failed to get key from database")
	ErrGettingKeyByID                = errors.New("failed to get key by ID")
	ErrListKeysDB                    = errors.New("failed to list keys from database")
	ErrManagementDetailsUpdate       = errors.New("management credentials cannot be updated")
	ErrCryptoDetailsUpdate           = errors.New("crypto access data cannot be updated")
	ErrCryptoRegionNotExists         = errors.New("crypto region does not exist")
	ErrNonEditableCryptoRegionUpdate = errors.New(
		"crypto region cant be updated as it's not editable",
	)
	ErrEditableCryptoRegionField = errors.New(
		"editable crypto region field has to be boolean",
	)
	ErrUpdateKeyDB          = errors.New("failed to update key in database")
	ErrCreateKeyDB          = errors.New("failed to create key in database")
	ErrDeleteKeyDB          = errors.New("failed to delete key from database")
	ErrSetImportParamsDB    = errors.New("failed to set import parameters in database")
	ErrDeleteImportParamsDB = errors.New(
		"failed to delete import parameters from database",
	)
	ErrUpdateKeyConfiguration   = errors.New("failed to update key configuration")
	ErrUpdateKeyConfigurationDB = errors.New(
		"failed to update key configuration in database",
	)
	ErrGetConfiguration                 = errors.New("failed to get configuration")
	ErrUpdatePrimary                    = errors.New("failed to update key primary state")
	ErrGetHYOKKeyInfoDB                 = errors.New("failed to get HYOK key info from database")
	ErrInvalidKeyTypeForHYOKSync        = errors.New("invalid key type for hyok sync")
	ErrListHYOKKeysDB                   = errors.New("failed to list hyok keys")
	ErrDeleteKey                        = errors.New("failed to delete key")
	ErrUpdatingTotalKeys                = errors.New("failed to update total keys")
	ErrUpdatingTotalSystems             = errors.New("failed to update total systems")
	ErrUnsupportedSystemAction          = errors.New("system action not supported")
	ErrKeyNotAssignedToKeyConfiguration = errors.New("key not assigned to key configuration")
	ErrUpdateKeyVersionDisabled         = errors.New(
		"cannot update key version when key is disabled",
	)
	ErrUpdateSystemNoRegClient = errors.New(
		"system cannot be updated since no registry client",
	)
	ErrLinkSystemProcessingOrFailed = errors.New(
		"system cannot be linked in PROCESSING/FAILED state",
	)
	ErrUnlinkSystemProcessing = errors.New(
		"system cannot be unlinked in PROCESSING state",
	)
	ErrRetryNonFailedSystem = errors.New(
		"system can action only be retried on failed state",
	)

	ErrRotateBYOKKey                       = errors.New("byok key must not be rotated")
	ErrUnsupportedBYOKProvider             = errors.New("unsupported BYOK provider")
	ErrBuildImportParams                   = errors.New("error building import parameters")
	ErrMarshalProviderParams               = errors.New("error marshaling provider parameters")
	ErrExtractCommonImportFields           = errors.New("error extracting common import fields")
	ErrInvalidKeyTypeForImportParams       = errors.New("invalid key type for import parameters")
	ErrInvalidKeyStateForImportParams      = errors.New("invalid key state for import parameters")
	ErrInvalidKeyTypeForImportKeyMaterial  = errors.New("invalid key type for import key materials")
	ErrInvalidKeyStateForImportKeyMaterial = errors.New(
		"invalid key state for import key materials",
	)
	ErrInvalidBYOKAction            = errors.New("invalid BYOK action")
	ErrEmptyKeyMaterial             = errors.New("key material cannot be empty")
	ErrInvalidBase64KeyMaterial     = errors.New("key material must be base64 encoded")
	ErrMissingOrExpiredImportParams = errors.New("import parameters missing or expired")

	ErrGetKeyVersionDB         = errors.New("failed to get key version from database")
	ErrGetPrimaryKeyVersionDB  = errors.New("failed to get primary key version from database")
	ErrListKeyVersionsDB       = errors.New("failed to list key versions from database")
	ErrUpdateKeyVersionDB      = errors.New("failed to update key version in database")
	ErrCreateKeyVersionDB      = errors.New("failed to create key version in database")
	ErrInvalidKeyVersionNumber = errors.New("invalid key version number")
	ErrNoKeyVersionsFound      = errors.New("no key versions found")
	ErrInvalidRotationTime     = errors.New("invalid rotation time format")

	ErrListTenants      = errors.New("failed to list tenants from database")
	ErrGetTenantInfo    = errors.New("failed to get tenant info")
	ErrTenantNotAllowed = errors.New("user has no permission to access tenant")

	ErrListGroups            = errors.New("failed to list groups from database")
	ErrGetGroups             = errors.New("failed to get group from database")
	ErrCreateGroups          = errors.New("failed to create group from database")
	ErrUpdateGroups          = errors.New("failed to update group from database")
	ErrDeleteGroups          = errors.New("failed to delete group from database")
	ErrInvalidGroupUpdate    = errors.New("group cannot be updated")
	ErrInvalidGroupDelete    = errors.New("group cannot be deleted")
	ErrMultipleRolesInGroups = errors.New("users with multiple roles are not allowed")
	ErrZeroRolesInGroups     = errors.New("users without any roles are not allowed")

	ErrCheckIAMExistenceOfGroups = errors.New("failed to check IAM existence of groups")
	ErrCheckTenantHasIAMGroups   = errors.New("failed to check tenant has IAM groups")

	ErrNoBodyForCustomerHeldDB = errors.New(
		"body must be provided for customer held key rotation",
	)
	ErrBodyForNoCustomerHeldDB = errors.New(
		"body must be provided only for customer held key rotation",
	)

	ErrInvalidSystemGroupSize = errors.New(
		"cannot create a system group with less than two members",
	)

	ErrQuerySystemList           = errors.New("failed to query system list")
	ErrGettingSystem             = errors.New("failed to get system")
	ErrCreatingSystem            = errors.New("failed to create system")
	ErrGettingSystemByID         = errors.New("failed to get system by ID")
	ErrGettingSystemLinkByID     = errors.New("failed to get system link by ID")
	ErrConnectSystemNoPrimaryKey = errors.New(
		"system cannot be connect without an enabled primary key",
	)
	ErrPrimaryKeyDisabled = errors.New(
		"primary key must be enabled to perform switch action",
	)
	ErrUnlinkSystemNoPrimaryKey = errors.New("failed to unlink system without primary key")
	ErrUpdateSystem             = errors.New("failed to update system")
	ErrSystemNotLinked          = errors.New("system is not linked to a key configuration")
	ErrFailedToReencryptSystem  = errors.New("system reencrypt failed on new key")
	ErrNotAllSystemsConnected   = errors.New("keyconfig contains systems not connected")
	ErrUnsuportedWorkflow       = errors.New(
		"workflow artifact type and action type set is not supported",
	)
	ErrSystemLimitExceeded    = errors.New("system limit exceeded for key configuration")
	ErrKeyLimitExceeded       = errors.New("key limit exceeded for key configuration")
	ErrKeyConfigLimitExceeded = errors.New("key configuration limit exceeded for tenant")

	ErrUpdateNonBYOKKeyStatus = errors.New("key status update is only supported for byok")
	ErrAlreadyPrimaryKey      = errors.New("key is already primary key")
	ErrGetWorkflowDB          = errors.New("failed to get workflow")
	ErrOngoingWorkflowExist   = errors.New("ongoing workflow for artifact already exists")
	ErrCreateWorkflowDB       = errors.New("failed to create workflow")
	ErrCheckWorkflow          = errors.New("failed to check workflow")
	ErrCheckOngoingWorkflow   = errors.New("failed to check ongoing workflow for artifact")
	ErrValidateActor          = errors.New("failed to validate actor for workflow transition")
	ErrAddApproversDB         = errors.New("failed to add approvers to workflow")
	ErrAddApproverGroupsDB    = errors.New("failed to add approver groups to workflow")
	ErrApplyTransition        = errors.New("failed to apply transition to workflow")
	ErrInDBTransaction        = errors.New(
		"error when executing sequence of operations in a transaction",
	)
	ErrWorkflowCannotTransitionDB = errors.New("workflow cannot transition to specified state")
	ErrUpdateApproverDecision     = errors.New("failed to update approver decision")
	ErrGetKeyConfigFromArtifact   = errors.New("failed to get key configuration from artifact")
	ErrAutoAssignApprover         = errors.New("failed to auto assign approver")
	ErrCreateApproverAssignTask   = errors.New("failed to create auto approver assignment task")
	ErrCheckWorkflowEligibility   = errors.New("failed to check workflow eligibility")

	ErrLoadIdentityManagementPlugin = errors.New("failed to load identity management plugin")

	ErrEmptyTenantID = errors.New("tenantID cannot be empty")

	ErrPoolIsDrained             = errors.New("pool is drained")
	ErrCouldNotSaveConfiguration = errors.New("could not save configuration")
	ErrOnboardingInProgress      = errors.New("another onboarding is already in progress")
	ErrCreatingGroups            = errors.New("creating user groups for existing tenant")
	ErrInvalidGroupType          = errors.New("invalid group type")

	ErrSchemaNameLength = errors.New("schema name length must be between 3 and 63 characters")
	ErrCreatingTenant   = errors.New("creating tenant failed")
	ErrValidatingTenant = errors.New("tenant validation failed")
	ErrInvalidSchema    = errors.New("invalid schema name pattern")

	ErrGroupRole = errors.New("unsupported role for group creation")

	ErrInternalRoleNotSupported = errors.New("operation not supported for this internal role")
)
