package dispatch_test

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/observability"
	"weave-os/router/internal/providers"
)

func TestEntitlementCooldownLifecycleAndIsolation(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	cooldown := dispatch.NewEntitlementCooldown(func() time.Time { return now }, 5*time.Minute)

	var logs bytes.Buffer
	ctx := observability.WithLogger(t.Context(), slog.New(slog.NewTextHandler(&logs, nil)))

	primary := dispatch.EntitlementBinding{
		Provider:            providers.ProviderCodeFastUnlimitedOpenAI,
		DeploymentPrincipal: "principal-key-1",
	}
	sibling := dispatch.EntitlementBinding{
		Provider:            providers.ProviderCodeFastUnlimitedOpenAI2,
		DeploymentPrincipal: "principal-key-2",
	}
	byokA := dispatch.EntitlementBinding{
		Provider:      providers.ProviderCodeFastUnlimitedOpenAI,
		Source:        "byok",
		ExternalKeyID: "ext-key-a",
		Secret:        []byte("sk-byok-secret-a"),
	}
	byokB := dispatch.EntitlementBinding{
		Provider:      providers.ProviderCodeFastUnlimitedOpenAI,
		Source:        "byok",
		ExternalKeyID: "ext-key-b",
		Secret:        []byte("sk-byok-secret-b"),
	}

	entitlementErr := &providers.UpstreamErrorResponse{
		Status: http.StatusForbidden,
		Body:   []byte(`{"error":{"type":"permission_error","code":"PACKAGE_NOT_ACTIVE","message":"An active package is required."}}`),
	}

	// Non-entitlement or committed errors must not trigger cooldown.
	cooldown.RecordOutcome(ctx, primary, true, entitlementErr)
	assert.False(t, cooldown.IsCooling(ctx, primary))
	cooldown.RecordOutcome(ctx, primary, false, &providers.UpstreamErrorResponse{
		Status: http.StatusForbidden,
		Body:   []byte(`{"error":{"type":"permission_error","code":"MODEL_NOT_INCLUDED","message":"The model is not included in this package."}}`),
	})
	assert.False(t, cooldown.IsCooling(ctx, primary))
	cooldown.RecordOutcome(ctx, primary, false, context.Canceled)
	assert.False(t, cooldown.IsCooling(ctx, primary))

	// Real entitlement 403 cools only the failing binding.
	assert.False(t, cooldown.HasEntryForProvider(providers.ProviderCodeFastUnlimitedOpenAI))
	cooldown.RecordOutcome(ctx, primary, false, entitlementErr)
	assert.True(t, cooldown.HasEntryForProvider(providers.ProviderCodeFastUnlimitedOpenAI))
	assert.False(t, cooldown.HasEntryForProvider(providers.ProviderCodeFastUnlimitedOpenAI2))
	assert.True(t, cooldown.IsCooling(ctx, primary))
	assert.False(t, cooldown.IsCooling(ctx, sibling))
	assert.False(t, cooldown.IsCooling(ctx, byokA))
	assert.False(t, cooldown.IsCooling(ctx, byokB))
	assert.Contains(t, logs.String(), "entering entitlement cooldown")
	assert.Contains(t, logs.String(), "level=WARN")
	assert.Contains(t, logs.String(), "credential_source=deployment")
	assert.NotContains(t, logs.String(), "sk-byok-secret")
	assert.NotContains(t, logs.String(), "principal-key-1")

	// Cooling BYOK A isolates from BYOK B and deployment.
	cooldown.RecordOutcome(ctx, byokA, false, entitlementErr)
	assert.True(t, cooldown.IsCooling(ctx, byokA))
	assert.False(t, cooldown.IsCooling(ctx, byokB))
	assert.Contains(t, logs.String(), "credential_source=byok")
	assert.NotContains(t, logs.String(), "sk-byok-secret-a")
	assert.NotContains(t, logs.String(), "ext-key-a")

	// Healthy response clears cooldown immediately.
	cooldown.RecordOutcome(ctx, byokA, false, nil)
	assert.False(t, cooldown.IsCooling(ctx, byokA))
	assert.Contains(t, logs.String(), "reason=healthy_response")

	// TTL expiry clears cooldown cleanly.
	now = now.Add(5 * time.Minute)
	assert.False(t, cooldown.IsCooling(ctx, primary))
	assert.Contains(t, logs.String(), "reason=expired")
}

func TestEntitlementCooldownConcurrentAccess(t *testing.T) {
	cooldown := &dispatch.EntitlementCooldown{}
	entitlementErr := &providers.UpstreamErrorResponse{
		Status: http.StatusForbidden,
		Body:   []byte(`{"error":{"code":"NO_ACTIVE_PACKAGE"}}`),
	}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			b := dispatch.EntitlementBinding{
				Provider:      providers.ProviderAnthropic,
				Source:        "byok",
				ExternalKeyID: string(rune('a' + idx)),
				Secret:        []byte{byte('k' + idx)},
			}
			for range 25 {
				cooldown.RecordOutcome(t.Context(), b, false, entitlementErr)
				_ = cooldown.IsCooling(t.Context(), b)
				cooldown.RecordOutcome(t.Context(), b, false, nil)
			}
		}(i)
	}
	wg.Wait()
}

// Issue #571: a failed model listing on a provider's surface is a discovery
// outcome, not a served attempt. It never enters the entitlement cooldown, so
// the provider keeps its place in later turns.
func TestEntitlementCooldown_IgnoresModelListingFailures(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	cooldown := dispatch.NewEntitlementCooldown(func() time.Time { return now }, 5*time.Minute)
	ctx := t.Context()

	listingErr := providers.NewModelListStatusErrorFromReader(http.StatusForbidden,
		strings.NewReader(`{"success":false,"error":{"code":"NO_ACTIVE_PACKAGE","details":{"payg_excluded":true}}}`))
	require.False(t, providers.IsUpstreamEntitlementBlocked(listingErr), "a listing status error is not an entitlement refusal")

	cooldown.RecordOutcome(ctx, dispatch.EntitlementBinding{Provider: providers.ProviderCodeFastPAYGOpenAI, DeploymentPrincipal: "principal-key-1"}, false, listingErr)
	cooldown.RecordOutcome(ctx, dispatch.EntitlementBinding{Provider: providers.ProviderCodeFastPAYGAnthropic, DeploymentPrincipal: "principal-key-1"}, false, listingErr)
	assert.False(t, cooldown.HasEntryForProvider(providers.ProviderCodeFastPAYGOpenAI))
	assert.False(t, cooldown.HasEntryForProvider(providers.ProviderCodeFastPAYGAnthropic))
}
