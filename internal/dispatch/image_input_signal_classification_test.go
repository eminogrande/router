package dispatch_test

import (
	"net/http"
	"testing"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/translate"

	"github.com/stretchr/testify/assert"
)

// Synthetic upstream signals stay in separate classes: unsupported image input,
// a provider refusal, an outage, and a stream that ended after partial output.
func TestImageInputSignalsStayDistinct(t *testing.T) {
	capability := &providers.UpstreamErrorResponse{
		Status: http.StatusBadRequest,
		Body:   []byte(`{"error":{"message":"synthetic model is not a multimodal model"}}`),
	}
	refusal := providers.CyberPolicyRefusalError()
	outage := &providers.UpstreamErrorResponse{
		Status: http.StatusServiceUnavailable,
		Body:   []byte(`{"error":{"message":"synthetic upstream unavailable"}}`),
	}

	assert.True(t, providers.IsUpstreamCapabilityRejection(capability))
	assert.False(t, providers.IsUpstreamCyberPolicyRefusal(capability))

	assert.False(t, providers.IsUpstreamCapabilityRejection(refusal))
	assert.True(t, providers.IsUpstreamCyberPolicyRefusal(refusal))

	assert.False(t, providers.IsUpstreamCapabilityRejection(outage))
	assert.False(t, providers.IsUpstreamCyberPolicyRefusal(outage))

	assert.Equal(t, dispatch.StreamFailureUpstreamIncomplete,
		dispatch.ClassifyStreamFailure(translate.ErrStreamIncomplete, ""))
}
