package proxy_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/policy"
)

func TestAutoMessagesUpstreamRequestFailed(t *testing.T) {
	const body = `{"model":"auto","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"Find an oak."}],"tools":[{"name":"lookup","description":"Look up a tree","input_schema":{"type":"object","properties":{"tree":{"type":"string"}},"required":["tree"]}}]}`
	const strategy router.Strategy = "test-auto"
	ranking := shortRanking{choices: newBackupScorer(t).choices[:2]}
	a, b := ranking.choices[0], ranking.choices[1]
	for _, tc := range []struct {
		name, message string
		status        int
		recover       bool
	}{
		{"upstream failure", "upstream request failed", http.StatusBadRequest, true},
		{"invalid tool schema", "tools.0.input_schema: expected a JSON object", http.StatusBadRequest, false},
		{"policy denial", "request blocked by content policy", http.StatusBadRequest, false},
		{"eligible backup", "temporarily unavailable", http.StatusServiceUnavailable, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failure := fmt.Sprintf(`{"type":"error","error":{"type":"invalid_request_error","message":%q}}`, tc.message)
			primary := &fakeProvider{proxyErr: &providers.UpstreamErrorResponse{Status: tc.status, Body: []byte(failure)}}
			backup := scriptedStream([]string{openAIChatSSE(b.Model)})
			svc := makeProxyService(router.Decision{}, map[string]providers.Client{a.Provider: primary, b.Provider: backup}).
				WithDeploymentKeyedProviders(map[string]struct{}{a.Provider: {}, b.Provider: {}}).
				WithPolicyStrategy(policy.StrategySpec{Strategy: strategy, Router: ranking})
			ctx := router.WithStrategy(authedCtx(uuid.NewString()), strategy)
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", nil)
			rec := httptest.NewRecorder()
			err := svc.ProxyMessages(ctx, []byte(body), rec, req)
			require.NotEmpty(t, primary.proxyBodies)
			if !tc.recover {
				require.Error(t, err)
				require.Len(t, primary.proxyBodies, 1)
				require.Empty(t, backup.proxyBodies)
				return
			}
			require.NoError(t, err)
			require.Len(t, backup.proxyBodies, 1)
			require.Equal(t, b.Provider, rec.Result().Header.Get(requestcontext.HeaderRouterProvider))
			require.Equal(t, 1, strings.Count(rec.Body.String(), "event: message_stop"))
			require.NotContains(t, rec.Body.String(), tc.message)
			sent := backup.proxyBodies[0]
			require.Contains(t, gjson.GetBytes(sent, "messages").Raw, "Find an oak.")
			require.Equal(t, "lookup", gjson.GetBytes(sent, "tools.0.function.name").Str)
			require.JSONEq(t, gjson.Get(body, "tools.0.input_schema").Raw, gjson.GetBytes(sent, "tools.0.function.parameters").Raw)
		})
	}
}
