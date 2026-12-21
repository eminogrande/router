package proxy

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
)

// A cooling arm readmitted as the rescue's last resort must still honour the
// request's custom-tool exclusion; otherwise the rescue hands the projected
// tool to the model the scored pool kept away from it.
func TestRescueDecisions_CustomToolTurnStillTriesUnsupportedCoolingArm(t *testing.T) {
	s := siblingService(providers.ProviderAnthropic, providers.ProviderDeepInfra)
	failed := overloadedDecision(&router.RoutingMetadata{})
	cooling := []string{catalog.ModelMiMoV26Pro}
	ctx := context.WithValue(context.Background(), SessionDemotedModelsContextKey{}, cooling)
	ctx = context.WithValue(ctx, SessionCooldownModelsContextKey{}, map[string]time.Time{catalog.ModelMiMoV26Pro: rateLimitTestNow.Add(30 * time.Second)})

	functionOnly := context.WithValue(ctx, responsesRequirementsContextKey{}, router.TranslationRequirements{FunctionTools: true})
	assert.Equal(t, cooling, siblingModels(s.siblingFailoverDecisions(functionOnly, failed)))

	// The tool-incompatible arm is still tried (issue 3344): the rescue path
	// calls every route with a client, credentials and a binding, and the
	// upstream's refusal is what moves the loop on.
	customTools := context.WithValue(ctx, responsesRequirementsContextKey{}, router.TranslationRequirements{CustomTools: true})
	assert.Equal(t, cooling, siblingModels(s.siblingFailoverDecisions(customTools, failed)))
}
