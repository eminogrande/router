package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/billing"
	"weave-os/router/internal/credentials"
	"weave-os/router/internal/refusal"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type dryRunCapRepo struct {
	billing.Repo
	balanceMicros       int64
	apiKeySpendMicros   int64
	apiKeyCapMicros     *int64
	orgMonthSpendMicros int64
	orgMonthLimitMicros *int64
}

func (r *dryRunCapRepo) HasActiveOverride(context.Context, string) (bool, error) {
	return false, nil
}

func (r *dryRunCapRepo) GetBalance(context.Context, string) (int64, error) {
	return r.balanceMicros, nil
}

func (r *dryRunCapRepo) GetAPIKeySpend(context.Context, string) (int64, *int64, bool, error) {
	return r.apiKeySpendMicros, r.apiKeyCapMicros, true, nil
}

func (r *dryRunCapRepo) GetOrgMonthlySpendAndLimit(context.Context, string) (int64, *int64, error) {
	return r.orgMonthSpendMicros, r.orgMonthLimitMicros, nil
}

type dryRunDelegatedReader struct {
	sessionSpentMicros int64
	taskSpentMicros    int64
}

func (r dryRunDelegatedReader) GetDelegatedTokenSpend(context.Context, string, string, string) (int64, int64, error) {
	return r.sessionSpentMicros, r.taskSpentMicros, nil
}

func dryRunCap(v int64) *int64 { return &v }

func serveFundingDryRun(t *testing.T, surface string, repo *dryRunCapRepo, session *auth.DelegatedSession, reader *dryRunDelegatedReader) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	svc := billing.NewService(repo)
	if reader != nil {
		svc = svc.WithDelegatedSpend(*reader)
	}
	engine := gin.New()
	group := engine.Group("", func(c *gin.Context) {
		c.Set("router_installation", &auth.Installation{
			ID:                          "00000000-0000-0000-0000-000000000001",
			ExternalID:                  "org_synthetic",
			WeaveCreditInferenceEnabled: true,
		})
		c.Set("router_api_key", &auth.APIKey{ID: "key_synthetic"})
		if session != nil {
			c.Request = c.Request.WithContext(auth.WithDelegatedSession(c.Request.Context(), session))
		}
		c.Next()
	})
	registerValidate(group, nil, svc, Features{CustomerFunding: credentials.RequestHasCustomerFunding})
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/validate/funding/"+surface, nil))
	return w
}

// The real serving routes apply the API key, delegated session and org monthly
// spend-cap gates. A dry run that omits them reports servable for a key that
// the inference route then refuses with 402.
func TestFundingDryRunAppliesServingSpendCapGates(t *testing.T) {
	for _, surface := range []string{"messages", "responses", "chat"} {
		for name, tc := range map[string]struct {
			repo    func() *dryRunCapRepo
			session *auth.DelegatedSession
			reader  *dryRunDelegatedReader
			code    string
		}{
			"api key cap reached": {
				repo: func() *dryRunCapRepo {
					return &dryRunCapRepo{balanceMicros: 1_000_000_000, apiKeySpendMicros: 1_000_000, apiKeyCapMicros: dryRunCap(1_000_000)}
				},
				code: refusal.KeySpendCapReached.Contract().Code,
			},
			"delegated session cap reached": {
				repo: func() *dryRunCapRepo {
					return &dryRunCapRepo{balanceMicros: 1_000_000_000}
				},
				session: &auth.DelegatedSession{IssuerKeyID: "issuer", SessionID: "s1", TaskID: "t1", SessionCapMicros: dryRunCap(1_000_000)},
				reader:  &dryRunDelegatedReader{sessionSpentMicros: 1_000_000},
				code:    refusal.DelegatedSpendCapReached.Contract().Code,
			},
			"org monthly cap reached": {
				repo: func() *dryRunCapRepo {
					return &dryRunCapRepo{balanceMicros: 1_000_000_000, orgMonthSpendMicros: 1_000_000, orgMonthLimitMicros: dryRunCap(1_000_000)}
				},
				code: refusal.OrgMonthlySpendLimitReached.Contract().Code,
			},
			"under every cap": {
				repo: func() *dryRunCapRepo {
					return &dryRunCapRepo{balanceMicros: 1_000_000_000}
				},
			},
		} {
			t.Run(surface+"/"+name, func(t *testing.T) {
				w := serveFundingDryRun(t, surface, tc.repo(), tc.session, tc.reader)
				if tc.code == "" {
					require.Equal(t, http.StatusOK, w.Code, w.Body.String())
					assert.JSONEq(t, `{"servable": true}`, w.Body.String())
					return
				}
				require.Equal(t, http.StatusPaymentRequired, w.Code, w.Body.String())
				var body map[string]any
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
				assert.Equal(t, tc.code, body["error"])
			})
		}
	}
}
