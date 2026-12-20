package proxy_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/translate"
)

type historyProvider struct {
	fakeProvider
	attempts []string
}

func (p *historyProvider) Proxy(ctx context.Context, d router.Decision, prep providers.PreparedRequest, w http.ResponseWriter, req *http.Request) error {
	p.attempts = append(p.attempts, d.Model)
	if err := p.fakeProvider.Proxy(ctx, d, prep, w, req); err != nil {
		return err
	}
	if len(p.attempts) <= 10 {
		return &providers.UpstreamErrorResponse{Status: 400, Body: []byte(`{"error":{"code":"context_length_exceeded","message":"context length exceeded"}}`)}
	}
	if providers.IsOpenAICompat(d.Provider) {
		writeOpenAISuccess(w, d.Model)
	} else {
		writeAnthropicSuccess(w)
	}
	return nil
}

func TestAutoPreservesOriginalAcrossTenFailovers(t *testing.T) {
	for _, tc := range []struct {
		path   string
		family providers.TranslationFamily
		body   string
	}{
		{"/v1/chat/completions", providers.FamilyOpenAICompat, `{"stream":true,"model":"auto","messages":[{"role":"system","content":"instructions"},{"role":"user","content":"goal"},{"role":"assistant","content":"past step"},{"role":"user","content":"continue"}],"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}]}`},
		{"/v1/messages", providers.FamilyAnthropic, `{"stream":true,"model":"auto","max_tokens":128,"system":"instructions","messages":[{"role":"user","content":"goal"},{"role":"assistant","content":"past step"},{"role":"user","content":"continue"}],"tools":[{"name":"lookup","input_schema":{"type":"object"}}]}`},
	} {
		t.Run(tc.path, func(t *testing.T) {
			var provider string
			for _, p := range providers.AllProviders() {
				if !providers.IsGateway(p) && providers.FamilyFor(p) == tc.family {
					provider = p
					break
				}
			}
			require.NotEmpty(t, provider)
			md := &router.RoutingMetadata{CandidateProviders: map[string]string{}}
			for range 11 {
				model := uuid.NewString()
				md.CandidateModels = append(md.CandidateModels, model)
				md.CandidateProviders[model] = provider
			}
			client := &historyProvider{}
			decision := router.Decision{Provider: provider, Model: md.CandidateModels[0], Reason: "auto", Metadata: md}
			svc := makeProxyService(decision, map[string]providers.Client{provider: client}).WithDeploymentKeyedProviders(map[string]struct{}{provider: {}})
			ctx := context.WithValue(authedCtx(uuid.NewString()), requestcontext.ExternalIDContextKey{}, uuid.NewString())
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, tc.path, nil)
			rec := httptest.NewRecorder()
			body, expected := []byte(tc.body), tc.body
			serve, answer := svc.ProxyOpenAIChatCompletion, `"content":"hi"`
			if tc.family == providers.FamilyAnthropic {
				serve, answer = svc.ProxyMessages, `"text":"answer"`
				original, err := translate.ParseAnthropic(body)
				require.NoError(t, err)
				prepared, err := original.PrepareAnthropic(nil, translate.EmitOptions{TargetModel: decision.Model, TargetProvider: provider})
				require.NoError(t, err)
				expected = string(prepared.Body)
			}
			require.NoError(t, serve(ctx, body, rec, req))
			require.Equal(t, md.CandidateModels, client.attempts)
			require.Equal(t, tc.body, string(body))
			require.Contains(t, rec.Body.String(), answer)
			for _, sent := range client.proxyBodies {
				for _, field := range []string{"messages", "system", "tools"} {
					require.Equal(t, gjson.Get(expected, field).Raw, gjson.GetBytes(sent, field).Raw)
				}
			}
		})
	}
}
