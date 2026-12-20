package proxy_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
)

func TestAutoBlankThenForbidden(t *testing.T) {
	const messages = `[{"role":"system","content":"Keep the goal."},{"role":"user","content":"Name a tree."}]`
	const answer = `{"choices":[{"message":{"role":"assistant","content":"Oak"},"finish_reason":"stop"}]}`
	primary := slowSiblingDecision()
	other := primary.Metadata.CandidateProviders[slowSiblingModel]
	var backup router.Decision
	for _, d := range newBackupScorer(t).choices {
		if _, bound := catalog.BindingFor(primary.Model, d.Provider); !bound {
			backup = d
			break
		}
	}
	require.NotEmpty(t, backup.Provider)
	primary.Metadata = &router.RoutingMetadata{
		CandidateModels:    []string{primary.Model, backup.Model},
		CandidateProviders: map[string]string{primary.Model: primary.Provider, backup.Model: backup.Provider},
	}
	reply := func(body string) *fakeProvider {
		return &fakeProvider{proxyResponse: func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, body)
		}}
	}
	for _, tc := range []struct {
		name, denial string
		recover      bool
	}{
		{"opaque", `{}`, true},
		{"policy", `{"error":{"code":"content_policy_violation"}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := reply(`{"choices":[{"message":{"role":"assistant","content":""},"finish_reason":"stop"}]}`)
			second := &fakeProvider{proxyErr: &providers.UpstreamErrorResponse{Status: http.StatusForbidden, Body: []byte(tc.denial)}}
			last := reply(answer)
			svc := makeProxyService(primary, map[string]providers.Client{primary.Provider: first, other: second, backup.Provider: last}).
				WithDeploymentKeyedProviders(map[string]struct{}{primary.Provider: {}, other: {}, backup.Provider: {}})
			ctx := proxyContextWithExternalID(t, "synthetic")
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
			rec := httptest.NewRecorder()
			body := []byte(`{"model":"auto","stream":false,"messages":` + messages + `}`)
			err := svc.ProxyOpenAIChatCompletion(ctx, body, rec, req)
			require.NotEmpty(t, first.proxyBodies)
			require.Len(t, second.proxyBodies, 1)
			if !tc.recover {
				require.Error(t, err)
				require.Empty(t, last.proxyBodies)
				return
			}
			require.NoError(t, err)
			require.Len(t, last.proxyBodies, 1)
			require.Equal(t, backup.Provider, rec.Header().Get(requestcontext.HeaderRouterProvider))
			require.JSONEq(t, answer, rec.Body.String())
			for _, p := range []*fakeProvider{first, second, last} {
				for _, sent := range p.proxyBodies {
					require.JSONEq(t, messages, gjson.GetBytes(sent, "messages").Raw)
				}
			}
		})
	}
}

func TestAutoUpstreamFailureUsesNextBinding(t *testing.T) {
	d := slowSiblingDecision()
	other := d.Metadata.CandidateProviders[slowSiblingModel]
	for _, tc := range []struct {
		name, body string
		status     int
		recover    bool
	}{
		{"gateway", `{"error":{"type":"invalid_request_error","message":"Upstream request failed"}}`, http.StatusBadRequest, true},
		{"upstream failed", `{"error":{"message":"synthetic upstream failure"}}`, http.StatusBadRequest, true},
		{"server code", `{"error":{"type":"server_error"}}`, http.StatusBadRequest, true},
		{"opaque", "Forbidden", http.StatusForbidden, true},
		{"access code", `{"error":{"code":"access_denied"}}`, http.StatusForbidden, false},
		{"permission message", `{"error":{"message":"Permission denied"}}`, http.StatusForbidden, false},
		{"field", `{"error":{"param":"tools","message":"upstream validation failed"}}`, http.StatusBadRequest, false},
		{"schema", `{"error":{"message":"upstream schema validation failed"}}`, http.StatusBadRequest, false},
		{"policy", `{"error":{"message":"request blocked by content policy"}}`, http.StatusForbidden, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := &fakeProvider{proxyErr: &providers.UpstreamErrorResponse{Status: tc.status, Body: []byte(tc.body)}}
			next := scriptedStream([]string{openAIChatSSE(d.Model)})
			svc := makeProxyService(d, map[string]providers.Client{d.Provider: first, other: next}).
				WithDeploymentKeyedProviders(map[string]struct{}{d.Provider: {}, other: {}})
			ctx := proxyContextWithExternalID(t, "synthetic")
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
			body := []byte(`{"model":"auto","stream":true,"messages":[{"role":"user","content":"What is a tree?"}]}`)
			err := svc.ProxyOpenAIChatCompletion(ctx, body, rec, req)
			require.Len(t, first.proxyBodies, 1)
			if !tc.recover {
				require.Error(t, err)
				require.Empty(t, next.proxyBodies)
				return
			}
			require.NoError(t, err)
			require.Len(t, next.proxyBodies, 1)
			require.Equal(t, other, rec.Header().Get(requestcontext.HeaderRouterProvider))
		})
	}
}
