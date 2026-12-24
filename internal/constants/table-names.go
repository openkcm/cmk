package constants

const (
	publicTablePreFix = "public."

	CertificateTable              = "certificates"
	EventTable                    = "events"
	GroupTable                    = "groups"
	ImportparamTable              = "import_params"
	KeyTable                      = "keys"
	KeyconfigurationTable         = "key_configurations"
	KeystoreTable                 = publicTablePreFix + "keystore_pool"
	KeyVersionTable               = "key_versions"
	KeyLabelTable                 = "key_labels"
	ResourceLabelTable            = "resource_labels"
	SystemTable                   = "systems"
	SystemGroupTable              = "system_groups"
	SystemPropertyTable           = "systems_properties"
	TagTable                      = "tags"
	TenantTable                   = publicTablePreFix + "tenants"
	TenantconfigTable             = "tenant_configs"
	WorkflowTable                 = "workflows"
	WorkflowTaskTable             = "workflow_tasks"
	WorkflowTaskViewTable         = "workflow_task_view"
	WorkflowKeyConfigurationTable = "workflow_key_configurations"
)
