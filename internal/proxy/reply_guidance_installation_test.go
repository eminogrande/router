package proxy_test

import (
	"context"
	"testing"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/flags"
	"weave-os/router/internal/translate"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type replyGuidanceInstallationRepo struct {
	auth.InstallationRepository
	byID map[string]*auth.Installation
}

func (r *replyGuidanceInstallationRepo) UpdateBoolFlagOverride(_ context.Context, externalID, id string, key flags.Key, value *bool) error {
	installation := r.byID[id]
	if installation == nil || installation.ExternalID != externalID {
		return auth.ErrInstallationNotFound
	}
	bools := make(map[flags.Key]bool, len(installation.FlagOverrides.Bools)+1)
	for k, v := range installation.FlagOverrides.Bools {
		bools[k] = v
	}
	if value == nil {
		delete(bools, key)
	} else {
		bools[key] = *value
	}
	installation.FlagOverrides = flags.Overrides{
		Bools:   bools,
		Ints:    installation.FlagOverrides.Ints,
		Floats:  installation.FlagOverrides.Floats,
		Strings: installation.FlagOverrides.Strings,
	}
	return nil
}

func TestReplyGuidanceInstallationToggleAffectsEveryAutoSurface(t *testing.T) {
	surfaceFormats := map[string]translate.Format{
		"anthropic messages":      translate.FormatAnthropic,
		"openai chat":             translate.FormatOpenAI,
		"openai responses":        translate.FormatOpenAIResponses,
		"gemini generate content": translate.FormatGemini,
	}
	admin := &auth.Installation{ID: "admin-installation", ExternalID: auth.AdminInstallationExternalID}
	other := &auth.Installation{
		ID:         "other-installation",
		ExternalID: "other-external",
		FlagOverrides: flags.Overrides{Bools: map[flags.Key]bool{
			flags.KeyReplyGuidanceActionFirst: true,
		}},
	}
	svc := auth.NewService(&replyGuidanceInstallationRepo{byID: map[string]*auth.Installation{
		"admin-installation": admin,
		"other-installation": other,
	}}, nil, nil, nil, auth.NoOpAPIKeyCache{}, nil, nil)

	boolPtr := func(v bool) *bool { return &v }
	for _, surface := range guidanceSurfaces() {
		t.Run(surface.name, func(t *testing.T) {
			body := []byte(guidanceSurfaceBody(surface.name))
			format, known := surfaceFormats[surface.name]
			require.True(t, known, "every guidance surface names its outbound format")

			baseline, _ := surface.run(t, context.Background(), body)
			baselineOff := string(baseline)
			expectedGuided, err := translate.AppendReplyGuidance(baseline, format, []string{translate.ReplyGuidanceActionFirst})
			require.NoError(t, err)
			expectedGuidedOff := string(expectedGuided)

			step := func(value *bool) {
				t.Helper()
				require.NoError(t, svc.SetInstallationReplyGuidanceActionFirst(context.Background(), admin.ExternalID, admin.ID, value))
				ctx := flags.WithOverrides(context.Background(), admin.FlagOverrides)
				out, _ := surface.run(t, ctx, body)
				if value == nil || !*value {
					assert.Equal(t, baselineOff, string(out), "inherit/off must be byte-identical to the deployment-off turn")
				} else {
					assert.Equal(t, expectedGuidedOff, string(out), "on must change the outbound body only by the guidance fragment")
					assert.Contains(t, string(out), "hi", "the protocol user content stays in the guided request")
				}

				otherOut, _ := surface.run(t, flags.WithOverrides(context.Background(), other.FlagOverrides), body)
				assert.Equal(t, expectedGuidedOff, string(otherOut), "another installation keeps its own stored override")
			}

			t.Run("on", func(t *testing.T) { step(boolPtr(true)) })
			t.Run("off", func(t *testing.T) { step(boolPtr(false)) })
			t.Run("inherit", func(t *testing.T) { step(nil) })
		})
	}
}
