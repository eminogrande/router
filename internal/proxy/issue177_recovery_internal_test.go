package proxy

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/router/hmm"
	"weave-os/router/internal/router/sessionpin"
	"weave-os/router/internal/routingpolicy"
)

// A cooling arm that the rescue walk readmitted and that then answered is
// recovered evidence: its temporary penalty must disappear immediately, not
// at the end of the cooldown window.
func TestIssue177ReadmittedCoolingArmSuccessClearsItsCooldown(t *testing.T) {
	until := rateLimitTestNow.Add(45 * time.Second)
	store := &recoveryLeaseStore{rolePinStore: rolePinStore{byRole: map[string]sessionpin.Pin{
		sessionpin.DefaultRole: {Strategy: "hmm", DemotionCooldowns: map[string]time.Time{recoveryOpusModel: until}},
	}}}
	svc, _ := cooldownTurnLoopService(store, true)
	res := routingpolicy.TurnRoute{
		SessionKey:            nonZeroSessionKey(),
		PinRole:               sessionpin.DefaultRole,
		SessionCooldownModels: map[string]time.Time{recoveryOpusModel: until},
	}

	clearRecoveredCooldown(context.Background(), svc, res, recoveryOpusModel, nil)

	require.Equal(t, []clearedCooldown{
		{role: sessionpin.DefaultRole, model: recoveryOpusModel, until: until},
		{role: hmm.HistoryRole(sessionpin.DefaultRole), model: recoveryOpusModel, until: until},
	}, store.cleared)
}

// A failed readmission proves nothing and must leave the penalty in place.
func TestIssue177FailedReadmittedCoolingArmKeepsItsCooldown(t *testing.T) {
	until := rateLimitTestNow.Add(45 * time.Second)
	store := &recoveryLeaseStore{rolePinStore: rolePinStore{byRole: map[string]sessionpin.Pin{}}}
	svc, _ := cooldownTurnLoopService(store, true)
	res := routingpolicy.TurnRoute{
		SessionKey:            nonZeroSessionKey(),
		PinRole:               sessionpin.DefaultRole,
		SessionCooldownModels: map[string]time.Time{recoveryOpusModel: until},
	}

	clearRecoveredCooldown(context.Background(), svc, res, recoveryOpusModel, assert.AnError)

	assert.Empty(t, store.cleared)
}
