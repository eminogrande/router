package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// The binary default for the transient rate-limit flag is on: a rescued 429
// used to kill the model for the session, until the operator enabled the
// timed-cooldown path by hand. The default must now favour a timed cooldown,
// while an explicit "false" must still win.
func TestTransientRateLimitDefaultIsOn(t *testing.T) {
	t.Setenv("ROUTER_TRANSIENT_RATE_LIMIT", "")
	assert.True(t, transientRateLimitFromEnv(), "unset must default to on")

	t.Setenv("ROUTER_TRANSIENT_RATE_LIMIT", "true")
	assert.True(t, transientRateLimitFromEnv(), "explicit true stays on")

	t.Setenv("ROUTER_TRANSIENT_RATE_LIMIT", "false")
	assert.False(t, transientRateLimitFromEnv(), "explicit false must still win")
}
