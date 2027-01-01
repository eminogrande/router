package admin_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/api/admin"
)

// A passing funding dry run reports admission only. It must not carry a field
// that reads as a no-overage proof: the router records no overage setting, no
// per-turn cost ceiling is enforced after admission, and the credential that
// pays is chosen per attempt during dispatch, not before the turn. A caller
// that requires any of those fields has to fail closed on this body, so the
// body is pinned to exactly servable.
func TestFundingDryRunPassedReportsServableOnly(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.GET("/validate/funding/:surface", admin.FundingDryRunPassedHandler)
	for _, surface := range []string{"messages", "responses", "chat"} {
		t.Run(surface, func(t *testing.T) {
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/validate/funding/"+surface, nil))

			require.Equal(t, http.StatusOK, response.Code)
			require.JSONEq(t, `{"servable": true}`, response.Body.String())
			var body map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body))
			for _, unproven := range []string{"overage_enabled", "max_turn_cost_usd", "funding_source"} {
				require.NotContains(t, body, unproven, "the dry run has no server-side fact for %q", unproven)
			}
		})
	}
}
