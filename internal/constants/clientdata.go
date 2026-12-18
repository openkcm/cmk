package constants

// needed for using own type to avoid collisions
type internalUserDataKey string
type businessUserDataKey string
type technicalUserDataKey string
type userTypeKey string
type UserTypeValue string
type idmAuthContextKey string

const (
	UserType      userTypeKey   = "UserType"
	BusinessUser  UserTypeValue = "Business"
	InternalUser  UserTypeValue = "Internal"
	TechnicalUser UserTypeValue = "Technical"

	InternalUserData  internalUserDataKey  = "InternalData"
	BusinessUserData  businessUserDataKey  = "ClientData"
	TechnicalUserData technicalUserDataKey = "TechnicalData"

	// IDMAuthContext holds filtered auth context fields (issuer, client_id, app_tid, etc.)
	// for use by IDM plugin calls. Set for both business and technical user requests.
	IDMAuthContext idmAuthContextKey = "IDMAuthContext"

	// ClientDataTypeUser is the x-client-data "type" value for business users.
	ClientDataTypeUser = "user"

	// ClientDataTypeTechnicalUser is the x-client-data "type" value for service-to-service callers.
	// These have no IAM groups.
	ClientDataTypeTechnicalUser = "technical-user"
)
