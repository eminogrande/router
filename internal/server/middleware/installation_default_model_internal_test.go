package middleware

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"weave-os/router/internal/flags"
	"weave-os/router/internal/policyregistry"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// installationDefaultModelFlag is the per-installation override key the control
// plane writes into an installation's flag overrides.
const installationDefaultModelFlag = flags.Key("installation_default_model")

func TestInstallationDefaultModelFlagIsAnOrgOverridableString(t *testing.T) {
	definition, ok := flags.Lookup(installationDefaultModelFlag)
	require.True(t, ok, "the installation default model must be a registered flag")
	require.Equal(t, flags.KindString, definition.Kind)
	require.True(t, definition.OrgOverridable)
	require.NoError(t, flags.ValidateOverrides(flags.Overrides{Strings: map[flags.Key]string{
		installationDefaultModelFlag: string(router.ModelAutomatic),
	}}))
}

// The installation default model is configured through the per-installation
// flag overrides that the auth middleware puts into the request context.
func withInstallationDefaultModel(ctx context.Context, model string) context.Context {
	return flags.WithOverrides(ctx, flags.Overrides{Strings: map[flags.Key]string{
		installationDefaultModelFlag: model,
	}})
}

type installationDefaultModelSurface struct {
	name string
	path string
	body func(modelField string) string
}

func installationDefaultModelSurfaces() []installationDefaultModelSurface {
	return []installationDefaultModelSurface{
		{
			name: "chat",
			path: "/v1/chat/completions",
			body: func(modelField string) string {
				return `{` + modelField + `"messages":[{"role":"user","content":"hello"}]}`
			},
		},
		{
			name: "messages",
			path: "/v1/messages",
			body: func(modelField string) string {
				return `{` + modelField + `"max_tokens":16,"messages":[{"role":"user","content":"hello"}]}`
			},
		},
		{
			name: "responses",
			path: "/v1/responses",
			body: func(modelField string) string {
				return `{` + modelField + `"input":"hello"}`
			},
		},
	}
}

func installationDefaultModelRequest(ctx context.Context, path, body string) *http.Request {
	return httptest.NewRequestWithContext(ctx, http.MethodPost, path, strings.NewReader(body))
}

// serveInstallationDefaultModel runs one request through the routing model
// middleware and reports the recorded response, the strategy selection the
// handler saw and the body the handler received.
func serveInstallationDefaultModel(t *testing.T, request *http.Request, available func(router.Strategy) bool) (*httptest.ResponseRecorder, router.StrategySelection, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	var selection router.StrategySelection
	var retained string
	engine.POST(request.URL.Path, WithClassifierThread(&proxy.Service{}, available), func(c *gin.Context) {
		selection = router.StrategySelectionFromContext(c.Request.Context())
		raw, err := io.ReadAll(c.Request.Body)
		require.NoError(t, err)
		retained = string(raw)
		c.Status(http.StatusOK)
	})
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	return recorder, selection, retained
}

func TestInstallationDefaultModelServesOmittedClientModel(t *testing.T) {
	const configuration = string(router.ModelHMM)
	for _, surface := range installationDefaultModelSurfaces() {
		for _, tc := range []struct {
			name, modelField string
		}{
			{name: "omitted", modelField: ""},
			{name: "empty", modelField: `"model":"",`},
		} {
			t.Run(surface.name+"/"+tc.name, func(t *testing.T) {
				body := surface.body(tc.modelField)
				ctx := withInstallationDefaultModel(router.WithStrategy(context.Background(), router.StrategyHMMEmbedding), configuration)
				require.Equal(t, router.ModelHMM, mustInstallationDefaultAdmissionModel(t, installationDefaultModelRequest(ctx, surface.path, body), body))
				recorder, selection, retained := serveInstallationDefaultModel(t, installationDefaultModelRequest(ctx, surface.path, body), func(router.Strategy) bool { return true })
				require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
				require.Equal(t, body, retained, "an omitted model must not rewrite the client body")
				require.Equal(t, router.ModelHMM, selection.RoutingModel)
				require.True(t, selection.RoutingModelSelected())
				require.Equal(t, router.StrategyHMM, selection.Effective())
			})
		}
	}
}

func TestInstallationDefaultModelAppliesAssignedProfileRoutingModel(t *testing.T) {
	for _, surface := range installationDefaultModelSurfaces() {
		t.Run(surface.name, func(t *testing.T) {
			body := surface.body("")
			ctx := withInstallationDefaultModel(context.Background(), string(router.ModelAutoEfficient))
			ctx = requestcontext.WithServingIdentity(ctx, requestcontext.ServingIdentity{
				Target:             string(policyregistry.TargetStable),
				ReleaseID:          "reviewed-release",
				BindingID:          "reviewed-binding",
				CredentialIdentity: "test-principal",
			})
			require.Equal(t, router.ModelAutoEfficient, mustInstallationDefaultAdmissionModel(t, installationDefaultModelRequest(ctx, surface.path, body), body))
			recorder, selection, retained := serveInstallationDefaultModel(t, installationDefaultModelRequest(ctx, surface.path, body), func(router.Strategy) bool { return true })
			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			require.Equal(t, body, retained)
			require.Equal(t, router.ModelAutoEfficient, selection.RoutingModel)
			require.Equal(t, router.StrategyHMMEmbedding, selection.Effective())
		})
	}
}

func TestExplicitClientModelOverridesInstallationDefaultModel(t *testing.T) {
	for _, surface := range installationDefaultModelSurfaces() {
		for _, tc := range []struct {
			name           string
			model          string
			wantRouting    router.RoutingModel
			wantSelected   bool
			admissionModel router.RoutingModel
		}{
			{name: "routing model", model: string(router.ModelAutomatic), wantRouting: router.ModelAutomatic, wantSelected: true, admissionModel: router.ModelAutomatic},
			{name: "concrete model", model: "gpt-6.1-sol"},
		} {
			t.Run(surface.name+"/"+tc.name, func(t *testing.T) {
				body := surface.body(`"model":"` + tc.model + `",`)
				ctx := withInstallationDefaultModel(router.WithStrategy(context.Background(), router.StrategyHMMEmbedding), string(router.ModelHMM))
				admissionModel, selectsRouter := directRoutingModel(installationDefaultModelRequest(ctx, surface.path, body), []byte(body))
				require.Equal(t, tc.admissionModel != "", selectsRouter)
				require.Equal(t, tc.admissionModel, admissionModel)
				recorder, selection, retained := serveInstallationDefaultModel(t, installationDefaultModelRequest(ctx, surface.path, body), func(router.Strategy) bool { return true })
				require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
				require.Equal(t, body, retained, "an explicit client model must pass through unchanged")
				require.Equal(t, tc.wantRouting, selection.RoutingModel)
				require.Equal(t, tc.wantSelected, selection.RoutingModelSelected())
				require.Equal(t, router.StrategyHMMEmbedding, selection.Effective())
			})
		}
	}
}

func TestInstallationDefaultModelIsIsolatedPerInstallation(t *testing.T) {
	for _, surface := range installationDefaultModelSurfaces() {
		t.Run(surface.name, func(t *testing.T) {
			body := surface.body("")
			configuredContext := withInstallationDefaultModel(context.Background(), string(router.ModelHMM))
			unconfiguredContext := context.Background()
			otherInstallationContext := withInstallationDefaultModel(context.Background(), string(router.ModelAutomatic))

			require.Equal(t, router.ModelHMM, mustInstallationDefaultAdmissionModel(t, installationDefaultModelRequest(configuredContext, surface.path, body), body))
			require.Equal(t, router.ModelAutomatic, mustInstallationDefaultAdmissionModel(t, installationDefaultModelRequest(unconfiguredContext, surface.path, body), body))
			require.Equal(t, router.ModelAutomatic, mustInstallationDefaultAdmissionModel(t, installationDefaultModelRequest(otherInstallationContext, surface.path, body), body))

			_, configuredSelection, _ := serveInstallationDefaultModel(t, installationDefaultModelRequest(configuredContext, surface.path, body), func(router.Strategy) bool { return true })
			require.Equal(t, router.ModelHMM, configuredSelection.RoutingModel)

			_, unconfiguredSelection, _ := serveInstallationDefaultModel(t, installationDefaultModelRequest(unconfiguredContext, surface.path, body), func(router.Strategy) bool { return true })
			require.False(t, unconfiguredSelection.RoutingModelSelected(), "an installation without a default keeps the legacy automatic selection")
			require.Equal(t, router.StrategyHMMEmbedding, unconfiguredSelection.Effective())

			_, otherSelection, _ := serveInstallationDefaultModel(t, installationDefaultModelRequest(otherInstallationContext, surface.path, body), func(router.Strategy) bool { return true })
			require.Equal(t, router.ModelAutomatic, otherSelection.RoutingModel)
		})
	}
}

func TestInstallationDefaultModelKeepsLegacyBehaviorWhenUnsetOrUnusable(t *testing.T) {
	for _, surface := range installationDefaultModelSurfaces() {
		for _, configured := range []string{"", "weave-missing", "gpt-6.1-sol"} {
			name := surface.name
			if configured != "" {
				name += "/" + configured
			}
			t.Run(name, func(t *testing.T) {
				body := surface.body("")
				ctx := router.WithStrategy(context.Background(), router.StrategyHMMEmbedding)
				if configured != "" {
					ctx = withInstallationDefaultModel(ctx, configured)
				}
				require.Equal(t, router.ModelAutomatic, mustInstallationDefaultAdmissionModel(t, installationDefaultModelRequest(ctx, surface.path, body), body))
				recorder, selection, retained := serveInstallationDefaultModel(t, installationDefaultModelRequest(ctx, surface.path, body), func(router.Strategy) bool { return true })
				require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
				require.Equal(t, body, retained)
				require.False(t, selection.RoutingModelSelected(), "unset or unusable defaults keep today's automatic routing")
				require.Equal(t, router.StrategyHMMEmbedding, selection.Effective())
			})
		}
	}
}

func TestInstallationDefaultModelDoesNotConflictWithForceModelHeader(t *testing.T) {
	for _, surface := range installationDefaultModelSurfaces() {
		t.Run(surface.name, func(t *testing.T) {
			body := surface.body("")
			ctx := withInstallationDefaultModel(router.WithStrategy(context.Background(), router.StrategyHMMEmbedding), string(router.ModelHMM))
			gin.SetMode(gin.TestMode)
			engine := gin.New()
			engine.POST(surface.path, WithClassifierThread(&proxy.Service{}, func(router.Strategy) bool { return true }), func(c *gin.Context) {
				selection := router.StrategySelectionFromContext(c.Request.Context())
				require.False(t, selection.RoutingModelSelected(), "a force-model pin keeps precedence over the installation default")
				c.Status(http.StatusOK)
			})
			request := installationDefaultModelRequest(ctx, surface.path, body)
			request.Header.Set(requestcontext.ForceModelHeader, "gpt-6.1-sol")
			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, request)
			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		})
	}
}

func TestInstallationDefaultModelKeepsEnrolledClassifierThread(t *testing.T) {
	for _, surface := range installationDefaultModelSurfaces() {
		t.Run(surface.name, func(t *testing.T) {
			body := surface.body("")
			ctx := withInstallationDefaultModel(router.WithStrategy(context.Background(), router.StrategyLLMClassifier), string(router.ModelHMM))
			recorder, selection, _ := serveInstallationDefaultModel(t, installationDefaultModelRequest(ctx, surface.path, body), func(router.Strategy) bool { return true })
			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			require.Equal(t, router.StrategyLLMClassifier, selection.Effective())
			require.False(t, selection.RoutingModelSelected(), "an installation default must not replace an enrolled classifier thread")
		})
	}
}

func TestInstallationDefaultModelIgnoresRequestOverlay(t *testing.T) {
	for _, surface := range installationDefaultModelSurfaces() {
		t.Run(surface.name, func(t *testing.T) {
			body := surface.body("")
			stored := flags.Overrides{Strings: map[flags.Key]string{installationDefaultModelFlag: string(router.ModelHMM)}}
			overlay := flags.Overrides{Strings: map[flags.Key]string{installationDefaultModelFlag: string(router.ModelAutomatic)}}
			ctx := flags.WithRequestOverlay(router.WithStrategy(context.Background(), router.StrategyHMMEmbedding), stored, overlay)
			require.Equal(t, router.ModelHMM, mustInstallationDefaultAdmissionModel(t, installationDefaultModelRequest(ctx, surface.path, body), body))
			recorder, selection, _ := serveInstallationDefaultModel(t, installationDefaultModelRequest(ctx, surface.path, body), func(router.Strategy) bool { return true })
			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			require.Equal(t, router.ModelHMM, selection.RoutingModel, "a request header overlay must not replace the stored installation default")
		})
	}
}

// A force-model pin keeps precedence over the installation default at
// admission too, using the same recognition rule as routing-model selection:
// any non-empty header value counts, and validating the value stays with the
// serving path. An empty header value is treated as absent.
func TestForceModelHeaderKeepsAdmissionPrecedenceOverInstallationDefault(t *testing.T) {
	for _, surface := range installationDefaultModelSurfaces() {
		for _, tc := range []struct {
			name        string
			header      string
			wantDefault bool
		}{
			{name: "valid pin", header: "gpt-6.1-sol"},
			{name: "invalid pin stays for the serving path to reject", header: "not-a-real-model"},
			{name: "whitespace-only pin is still recognized", header: " "},
			{name: "empty pin is absent", header: "", wantDefault: true},
		} {
			t.Run(surface.name+"/"+tc.name, func(t *testing.T) {
				body := surface.body("")
				ctx := withInstallationDefaultModel(router.WithStrategy(context.Background(), router.StrategyHMMEmbedding), string(router.ModelHMM))
				request := installationDefaultModelRequest(ctx, surface.path, body)
				request.Header.Set(requestcontext.ForceModelHeader, tc.header)
				wantAdmission := router.ModelAutomatic
				if tc.wantDefault {
					wantAdmission = router.ModelHMM
				}
				admissionModel, selectsRouter := directRoutingModel(request, []byte(body))
				require.True(t, selectsRouter)
				require.Equal(t, wantAdmission, admissionModel, "admission must recognize the force-model header exactly like routing-model selection")
				recorder, selection, _ := serveInstallationDefaultModel(t, request, func(router.Strategy) bool { return true })
				require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
				require.Equal(t, tc.wantDefault, selection.RoutingModelSelected(), "selection and admission must agree on the force-model header")
			})
		}
	}
}

// A forced request with an omitted model must not be admitted as the non-Auto
// installation default: conversation/session strategy rules would reject the
// pin (experimental models require a session and forbid mid-session switches)
// or bind the session to a routing model the request never asked for.
func TestForcedRequestIsNotRejectedBySessionRoutingModelRules(t *testing.T) {
	decide := func(context.Context, policyregistry.SerializedAdmission) (policyregistry.SessionReleaseBinding, error) {
		return policyregistry.SessionReleaseBinding{Target: policyregistry.TargetInternal}, nil
	}
	for _, tc := range []struct {
		name        string
		session     string
		previous    *policyregistry.SessionReleaseBinding
		wantBinding router.RoutingModel
	}{
		{name: "experimental default requires a session", session: "", wantBinding: ""},
		{name: "session already bound to automatic routing", session: "conversation", previous: &policyregistry.SessionReleaseBinding{Target: policyregistry.TargetInternal, RoutingModel: router.ModelAutomatic}, wantBinding: router.ModelAutomatic},
	} {
		t.Run(tc.name, func(t *testing.T) {
			primary := routingModelAdmissionFunc(func(ctx context.Context, installation, credential, _ string, decide policyregistry.AdmissionDecision) (policyregistry.AdmissionScope, policyregistry.SessionReleaseBinding, error) {
				binding, err := decide(ctx, policyregistry.SerializedAdmission{Projection: policyregistry.AdmissionProjection{Target: policyregistry.TargetInternal}, Previous: tc.previous})
				return policyregistry.AdmissionScope{InstallationID: installation, CredentialIdentity: credential, Persistent: true}, binding, err
			})
			cache, err := policyregistry.NewAdmissionDecisionCache(primary, 10, time.Minute, time.Now)
			require.NoError(t, err)
			body := `{"messages":[{"role":"user","content":"hello"}]}`
			ctx := withInstallationDefaultModel(context.Background(), string(router.ModelHMM))
			request := installationDefaultModelRequest(ctx, "/v1/chat/completions", body)
			request.Header.Set(requestcontext.ForceModelHeader, "gpt-6.1-sol")
			model, selectsRouter := directRoutingModel(request, []byte(body))
			require.True(t, selectsRouter)
			_, binding, err := cache.AdmitRoutingModel(context.Background(), "installation", "credential", tc.session, model, decide)
			require.NoError(t, err, "a force-model pin must not be rejected by the installation default's session rules")
			require.Equal(t, tc.wantBinding, binding.RoutingModel, "a forced request must not bind the session to the installation default")
		})
	}
}

func mustInstallationDefaultAdmissionModel(t *testing.T, request *http.Request, body string) router.RoutingModel {
	t.Helper()
	model, selectsRouter := directRoutingModel(request, []byte(body))
	require.True(t, selectsRouter, "an omitted client model must be admitted as a routing model")
	return model
}
