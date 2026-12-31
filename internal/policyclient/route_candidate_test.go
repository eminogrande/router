package policyclient

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/router/policy"
)

// The sidecar reads endpoint_plan verbatim; a missing plan keeps the previous
// tie-break behavior, so the field stays omitempty for hand-built candidates.
func TestRouteCandidatesSerializeEndpointPlan(t *testing.T) {
	wire := routeCandidates([]policy.Candidate{
		{RosterID: "model", CatalogID: "model", Provider: "included", EndpointPlan: "included_subscription"},
		{RosterID: "model", CatalogID: "model", Provider: "gateway", EndpointPlan: "metered"},
		{RosterID: "model", CatalogID: "model", Provider: "legacy"},
	})
	require.Len(t, wire, 3)

	encoded := make([]map[string]json.RawMessage, 0, len(wire))
	for _, candidate := range wire {
		body, err := json.Marshal(candidate)
		require.NoError(t, err)
		var fields map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(body, &fields))
		encoded = append(encoded, fields)
	}

	assert.JSONEq(t, `"included_subscription"`, string(encoded[0]["endpoint_plan"]))
	assert.JSONEq(t, `"metered"`, string(encoded[1]["endpoint_plan"]))
	assert.NotContains(t, encoded[2], "endpoint_plan")
	assert.Equal(t, "included", wire[0].Provider)
	assert.Equal(t, "gateway", wire[1].Provider)
}
