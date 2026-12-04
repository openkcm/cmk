package tenantconfigs

import (
	cmkapi "github.com/openkcm/cmk/internal/api/cmk/generated"
	"github.com/openkcm/cmk/internal/manager"
	"github.com/openkcm/cmk/utils/sanitise"
)

// ToAPI transforms a system model to an API system.
func ToAPI(keystore manager.TenantKeystores) (*cmkapi.TenantKeystore, error) {
	err := sanitise.Sanitize(&keystore)
	if err != nil {
		return nil, err
	}

	supportedRegions := make([]cmkapi.SupportedRegion, 0, len(keystore.BYOK.SupportedRegions))
	defaultRegion := &cmkapi.SupportedRegion{
		TechnicalName: &keystore.BYOK.DefaultRegion,
	}
	for _, r := range keystore.BYOK.SupportedRegions {
		supportedRegions = append(supportedRegions, cmkapi.SupportedRegion{
			Name:          &r.Name,
			TechnicalName: &r.TechnicalName,
		})
		if r.TechnicalName == keystore.BYOK.DefaultRegion {
			defaultRegion.Name = &r.Name
		}
	}

	apiTenant := &cmkapi.TenantKeystore{
		Byok: &cmkapi.BYOKKeystore{
			Allow:            new(keystore.AllowBYOK),
			SupportedRegions: &supportedRegions,
			DefaultRegion:    defaultRegion,
		},
		Hyok: cmkapi.HYOKKeystore{
			Providers: &keystore.HYOK.Provider,
			Allow:     &keystore.HYOK.Allow,
		},
	}

	return apiTenant, nil
}
