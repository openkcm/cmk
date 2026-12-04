package tenantconfigs_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	cmkapi "github.com/openkcm/cmk/internal/api/cmk/generated"
	"github.com/openkcm/cmk/internal/api/cmk/transform/tenantconfigs"
	"github.com/openkcm/cmk/internal/config"
	"github.com/openkcm/cmk/internal/manager"
	"github.com/openkcm/cmk/internal/model"
)

func TestToAPI(t *testing.T) {
	providers := []string{"AWS"}
	regionName := "Europe"
	regionTechnicalName := "eu-west-1"
	otherRegionName := "Europe (Frankfurt)"
	otherRegionTechnicalName := "eu-central-1"
	supportedRegions := []cmkapi.SupportedRegion{
		{Name: &regionName, TechnicalName: &regionTechnicalName},
		{Name: &otherRegionName, TechnicalName: &otherRegionTechnicalName},
	}
	testCases := []struct {
		name      string
		allowBYOK bool
	}{
		{
			name:      "maps allowBYOK as false",
			allowBYOK: false,
		},
		{
			name:      "maps allowBYOK as true",
			allowBYOK: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			expected := cmkapi.TenantKeystore{
				Byok: &cmkapi.BYOKKeystore{
					Allow:            new(tc.allowBYOK),
					DefaultRegion:    &supportedRegions[0],
					SupportedRegions: &supportedRegions,
				},
				Hyok: cmkapi.HYOKKeystore{
					Providers: &providers,
					Allow:     new(true),
				},
			}

			keyStore := manager.TenantKeystores{
				BYOK: model.KeystoreConfig{
					DefaultRegion: regionTechnicalName,
					SupportedRegions: map[string]config.Region{
						regionTechnicalName:      {Name: regionName, TechnicalName: regionTechnicalName},
						otherRegionTechnicalName: {Name: otherRegionName, TechnicalName: otherRegionTechnicalName},
					},
				},
				AllowBYOK: tc.allowBYOK,
				HYOK: manager.HYOKKeystore{
					Provider: providers,
					Allow:    true,
				},
			}

			res, err := tenantconfigs.ToAPI(keyStore)

			require.NoError(t, err)
			assert.ElementsMatch(t, supportedRegions, *res.Byok.SupportedRegions)
			expected.Byok.SupportedRegions = res.Byok.SupportedRegions
			assert.Equal(t, expected, *res)
		})
	}
}
