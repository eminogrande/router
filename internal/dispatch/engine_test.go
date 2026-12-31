package dispatch

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// A remembered gateway-missing model fact is only evidence for a short window:
// after its TTL the gateway is tried again, so a transient gap (a restart, a
// partial outage, a model flip) is not stuck behind a stale "not served"
// record forever.
func TestGatewayLacksModel_ExpiresAfterTTL(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	e := NewEngine(nil)
	e.SetGatewayLacksModelClock(func() time.Time { return now })
	e.SetGatewayLacksModelTTL(2 * time.Minute)

	k := "https://gw.example.com|grok-4.6"
	e.RememberGatewayLacksModel(k)
	assert.True(t, e.GatewayLacksModel(k), "remembered for the TTL")

	now = now.Add(90 * time.Second)
	assert.True(t, e.GatewayLacksModel(k), "still remembered inside the window")

	now = now.Add(60 * time.Second)
	assert.False(t, e.GatewayLacksModel(k), "expired after the TTL")
	assert.False(t, e.GatewayLacksModel(k), "the expiry deletes the entry, not only hides it")
}

// A healthy gateway that serves the model again clears the record, so a
// gateway that briefly lacked a model is not locked out until the TTL runs dry.
func TestGatewayLacksModel_HealthyClear(t *testing.T) {
	e := NewEngine(nil)
	e.RememberGatewayLacksModel("https://gw.example.com|grok-4.6")
	assert.True(t, e.GatewayLacksModel("https://gw.example.com|grok-4.6"))

	e.ForgetGatewayLacksModel("https://gw.example.com|grok-4.6")
	assert.False(t, e.GatewayLacksModel("https://gw.example.com|grok-4.6"), "healthy clear removes the record")
}

// An empty key is never stored and never reported.
func TestGatewayLacksModel_EmptyKeyIgnored(t *testing.T) {
	e := NewEngine(nil)
	e.RememberGatewayLacksModel("")
	assert.False(t, e.GatewayLacksModel(""))
	e.ForgetGatewayLacksModel("")
	assert.False(t, e.GatewayLacksModel(""))
}

// Defaults keep the fact bounded even when nobody sets a TTL: a zero TTL is
// treated as "use the default", not as "never expire".
func TestGatewayLacksModel_DefaultTTLBoundsTheRecord(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	e := NewEngine(nil)
	e.SetGatewayLacksModelClock(func() time.Time { return now })

	k := "https://gw.example.com|grok-4.6"
	e.RememberGatewayLacksModel(k)
	assert.True(t, e.GatewayLacksModel(k))

	now = now.Add(defaultGatewayLacksModelTTL + time.Second)
	assert.False(t, e.GatewayLacksModel(k), "the default TTL expires the record")
}
