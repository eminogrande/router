package main

import (
	"testing"
	"time"

	"weave-os/router/internal/ingress"

	"github.com/stretchr/testify/assert"
)

func TestIngressFormatsForKeepsDecayDefaultForNonPositiveTurns(t *testing.T) {
	assert.Equal(t, ingress.DefaultSearchRequirementDecayTurns, ingressFormatsFor(false, true, 0, nil).SearchRequirementDecayTurns)
	assert.Equal(t, ingress.DefaultSearchRequirementDecayTurns, ingressFormatsFor(false, true, -2, nil).SearchRequirementDecayTurns)
	assert.Equal(t, 5, ingressFormatsFor(false, true, 5, nil).SearchRequirementDecayTurns)
}

func TestIngressFormatsForCarriesSearchAndHeaderSettings(t *testing.T) {
	formats := ingressFormatsFor(true, true, 3, nil)
	assert.True(t, formats.AllowedModelsHeader)
	assert.True(t, formats.ScopedSearchRequirement)
	assert.True(t, formats.OpenAIResponsesBroad)
	assert.True(t, formats.CCOrchToolsCrossVendor)
}

// Priming is what keeps a slow upstream from tripping the client's idle
// timeout, so it has to be on by default and stay well under a slow first byte.
func TestSSEPrimeDelayDefaultsOnAndIsKillSwitchable(t *testing.T) {
	t.Setenv("ROUTER_SSE_PRIME_DELAY_MS", "")
	assert.Equal(t, 2*time.Second, ssePrimeDelay())
	assert.Equal(t, 2*time.Second, ingressFormatsFor(false, false, 0, nil).PrimeDelay)

	t.Setenv("ROUTER_SSE_PRIME_DELAY_MS", "250")
	assert.Equal(t, 250*time.Millisecond, ssePrimeDelay())

	t.Setenv("ROUTER_SSE_PRIME_DELAY_MS", "0")
	assert.Equal(t, time.Duration(0), ssePrimeDelay(), "zero disables the early keepalive")

	for _, invalid := range []string{"-1", "soon"} {
		t.Setenv("ROUTER_SSE_PRIME_DELAY_MS", invalid)
		assert.Equal(t, 2*time.Second, ssePrimeDelay())
	}
}
