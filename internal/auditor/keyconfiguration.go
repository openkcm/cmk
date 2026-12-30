package auditor

import (
	"context"

	otlpaudit "github.com/openkcm/common-sdk/pkg/otlp/audit"
	"go.opentelemetry.io/collector/pdata/plog"
)

const keyConfigurationObjectType = "key_configuration"

func (a *Auditor) SendKeyConfigurationCreateAuditLog(ctx context.Context, id, creatorID string) error {
	return a.sendEvent(ctx, func(metadata otlpaudit.EventMetadata) (plog.Logs, error) {
		return otlpaudit.NewDataCreateEvent(
			metadata,
			id,
			keyConfigurationObjectType,
			map[string]string{"creator_id": creatorID},
		)
	})
}

func (a *Auditor) SendKeyConfigurationDeleteAuditLog(ctx context.Context, id, name, adminGroupID string) error {
	return a.sendEvent(ctx, func(metadata otlpaudit.EventMetadata) (plog.Logs, error) {
		return otlpaudit.NewDataDeleteEvent(
			metadata,
			id,
			keyConfigurationObjectType,
			map[string]string{"name": name, "admin_group_id": adminGroupID},
		)
	})
}
