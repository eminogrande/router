package dispatch_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/flags"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/turntype"
	"weave-os/router/internal/translate"
)

func TestRescueConfigEarlyStopRedoFallsBackToOffOnInvalidMode(t *testing.T) {
	ctx := context.Background()

	assert.Equal(t, flags.EarlyStopRedoOff, dispatch.RescueConfig{EarlyStopRedo: "bogus"}.EarlyStopRedoMode(ctx))
	assert.Equal(t, flags.EarlyStopRedoOff, dispatch.RescueConfig{EarlyStopRedo: flags.EarlyStopRedoOff}.EarlyStopRedoMode(ctx))
}

func TestRescueConfigSiblingFailoverFallsBackToDeploymentDefault(t *testing.T) {
	assert.False(t, dispatch.RescueConfig{}.SiblingFailoverEnabled(context.Background()))

	ctx := flags.WithOverrides(context.Background(), flags.Overrides{Bools: map[flags.Key]bool{flags.KeySiblingFailover: true}})
	assert.True(t, dispatch.RescueConfig{}.SiblingFailoverEnabled(ctx), "org override should turn a default-off flag on")
}

func TestRescueConfigCyberRefusalFallbackModelStringOverride(t *testing.T) {
	cfg := dispatch.RescueConfig{CyberRefusalRepin: true, CyberRefusalFallbackModel: "claude-sonnet-5"}
	assert.Equal(t, "claude-sonnet-5", cfg.CyberRefusalFallbackModelFor(context.Background()))

	ctx := flags.WithOverrides(context.Background(), flags.Overrides{Strings: map[flags.Key]string{flags.KeyCyberRefusalFallback: "claude-opus-5"}})
	assert.Equal(t, "claude-opus-5", cfg.CyberRefusalFallbackModelFor(ctx))
}

func TestEarlyStopRedoModeForRequiredToolCall(t *testing.T) {
	on := dispatch.RescueConfig{EarlyStopRedo: flags.EarlyStopRedoOn}
	pi := requestcontext.WithClientIdentity(context.Background(), requestcontext.ClientIdentity{ClientApp: requestcontext.ClientAppPi})
	claudeCode := requestcontext.WithClientIdentity(context.Background(), requestcontext.ClientIdentity{ClientApp: requestcontext.ClientAppClaudeCode})

	tests := []struct {
		name      string
		cfg       dispatch.RescueConfig
		ctx       context.Context
		turn      dispatch.RescueTurn
		reason    string
		streaming bool
		shadow    bool
		want      flags.EarlyStopRedoMode
	}{
		{"required tool arms for any client and turn", on, pi, dispatch.RescueTurn{ToolCallRequired: true, TurnType: turntype.MainLoop}, "", true, false, flags.EarlyStopRedoOn},
		{"required tool arms on a Claude Code tool-result turn", on, claudeCode, dispatch.RescueTurn{ToolCallRequired: true, TurnType: turntype.ToolResult}, "", true, false, flags.EarlyStopRedoOn},
		{"required tool does not arm a hard pin", on, pi, dispatch.RescueTurn{ToolCallRequired: true, HardPinned: true}, "", true, false, flags.EarlyStopRedoOff},
		{"required tool does not arm a passthrough", on, pi, dispatch.RescueTurn{ToolCallRequired: true, CallerModelPassthrough: true}, "", true, false, flags.EarlyStopRedoOff},
		{"required tool does not arm a usage bypass", on, pi, dispatch.RescueTurn{ToolCallRequired: true, UsageBypass: true}, "", true, false, flags.EarlyStopRedoOff},
		{"required tool does not arm a user-forced model", on, pi, dispatch.RescueTurn{ToolCallRequired: true}, translate.ReasonUserForceModel, true, false, flags.EarlyStopRedoOff},
		{"required tool does not arm a non-streaming turn", on, pi, dispatch.RescueTurn{ToolCallRequired: true}, "", false, false, flags.EarlyStopRedoOff},
		{"required tool does not arm a shadow turn", on, pi, dispatch.RescueTurn{ToolCallRequired: true}, "", true, true, flags.EarlyStopRedoOff},
		{"required tool does not arm when the flag is off", dispatch.RescueConfig{EarlyStopRedo: flags.EarlyStopRedoOff}, pi, dispatch.RescueTurn{ToolCallRequired: true}, "", true, false, flags.EarlyStopRedoOff},
		{"without a demand the Claude Code tool-result heuristic still applies", on, claudeCode, dispatch.RescueTurn{TurnType: turntype.ToolResult}, "", true, false, flags.EarlyStopRedoOn},
		{"without a demand another client is not armed", on, pi, dispatch.RescueTurn{TurnType: turntype.ToolResult}, "", true, false, flags.EarlyStopRedoOff},
		{"without a demand a Claude Code prompt turn is not armed", on, claudeCode, dispatch.RescueTurn{TurnType: turntype.MainLoop}, "", true, false, flags.EarlyStopRedoOff},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.cfg.EarlyStopRedoModeFor(tt.ctx, tt.turn, router.Decision{Reason: tt.reason}, tt.streaming, tt.shadow)
			assert.Equal(t, tt.want, got)
		})
	}
}
