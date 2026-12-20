package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/api/admin"
	"weave-os/router/internal/auth"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
)

func TestProviderKeyWithoutAliasesSkipsRoster(t *testing.T) {
	t.Setenv(providers.APIKeyEnvVar(providers.ProviderOpenAI), "")
	repo := &fakeExternalAPIKeyRepo{}
	models := &fakeHMMRoster{err: errors.New("offline")}
	rec := postProviderKey(t.Context(), upsertKeyEngineWithModels(newUpsertKeyService(repo), models), providers.ProviderOpenAI)
	require.Equal(t, http.StatusCreated, rec.Code)
	require.Zero(t, models.calls)
}

func TestCustomEndpointsKeepIndependentIDs(t *testing.T) {
	repo := &fakeExternalAPIKeyRepo{}
	roster := &fakeHMMRoster{err: errors.New("offline")}
	engine := upsertKeyEngineWithModels(newUpsertKeyService(repo), roster)
	ids := map[string]bool{}
	for _, protocol := range []string{"openai", "openai", "anthropic"} {
		req, err := json.Marshal(map[string]any{"provider": "custom", "protocol": protocol, "name": "edge", "key": "synthetic-new-key", "base_url": "https://edge.example/v1/", "model_aliases": map[string]string{"lab/new:1": "lab/new:1"}})
		require.NoError(t, err)
		rec := postProviderKeyBody(t.Context(), engine, req)
		require.Equal(t, http.StatusCreated, rec.Code)
		require.NotContains(t, rec.Body.String(), "synthetic-new-key")
		var saved struct{ Provider, Protocol string }
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &saved))
		require.Equal(t, protocol, saved.Protocol)
		require.Equal(t, protocol, providers.CustomProtocol(saved.Provider))
		require.False(t, ids[saved.Provider])
		ids[saved.Provider] = true
		require.Equal(t, "lab/new:1", repo.createdAliases["lab/new:1"])
	}
	require.Zero(t, roster.calls)
	require.Zero(t, repo.softDeletedByProvider)
}

func TestCustomEndpointRejectsInvalidSettings(t *testing.T) {
	repo := &fakeExternalAPIKeyRepo{}
	engine := upsertKeyEngine(newUpsertKeyService(repo))
	for k, values := range map[string][]any{
		"provider":                 {"custom_oai", "custom_ant_untrusted"},
		"protocol":                 {"unsupported", ""},
		"name":                     {"", strings.Repeat("x", 256)},
		"base_url":                 {"", "http://edge.example", "https://user:secret@edge.example", "https://edge.example?token=secret"},
		"identity_header":          {"X-Caller"},
		"forwarded_client_headers": {[]string{"X-Caller"}},
		"model_aliases":            {map[string]string{"auto": "x"}, map[string]string{"x": "weave-auto"}, map[string]string{"x": "auto"}, map[string]string{"x": "bad\nname"}, map[string]string{strings.Repeat("x", 256): "m"}},
	} {
		for _, v := range values {
			payload := map[string]any{"provider": "custom", "protocol": "openai", "name": "test", "key": "synthetic-new-key", "base_url": "https://edge.example"}
			payload[k] = v
			req, err := json.Marshal(payload)
			require.NoError(t, err)
			rec := postProviderKeyBody(t.Context(), engine, req)
			require.Equal(t, http.StatusBadRequest, rec.Code, k)
			require.NotContains(t, rec.Body.String(), "secret")
		}
	}
	require.Zero(t, repo.created)
}

type endpointMetadataRepo struct{ *fakeExternalAPIKeyRepo }

func (repo endpointMetadataRepo) GetForInstallation(context.Context, string) ([]*auth.ExternalAPIKey, error) {
	return nil, errors.New("management must not decrypt keys")
}

func (repo endpointMetadataRepo) GetMetadataForInstallation(ctx context.Context, installationID string) ([]*auth.ExternalAPIKey, error) {
	return repo.fakeExternalAPIKeyRepo.GetForInstallation(ctx, installationID)
}

func TestCustomEndpointUpdateRequiresOwnedIDAndSameURL(t *testing.T) {
	id, err := providers.NewCustomID("openai")
	require.NoError(t, err)
	key := &auth.ExternalAPIKey{ID: "ext-1", Provider: id, InstallationID: "other", BaseURL: "https://edge.example/v1", ModelAliases: map[string]string{"local/provider": "local/provider"}}
	repo := &fakeExternalAPIKeyRepo{keys: []*auth.ExternalAPIKey{key}}
	svc := newUpsertKeyService(endpointMetadataRepo{repo})
	roster := &fakeHMMRoster{err: errors.New("offline")}
	engine := upsertKeyEngineWithModels(svc, roster)
	replace := func(url string) int {
		payload, err := json.Marshal(map[string]string{"provider": id, "key": "synthetic-replacement", "base_url": url})
		require.NoError(t, err)
		return postProviderKeyBody(t.Context(), engine, payload).Code
	}
	require.Equal(t, http.StatusNotFound, replace(key.BaseURL))
	key.InstallationID = testInstallationID
	require.Equal(t, http.StatusBadRequest, replace("https://other.example"))
	require.Zero(t, repo.created)
	require.Equal(t, http.StatusCreated, replace(key.BaseURL))
	require.Equal(t, key.ModelAliases, repo.createdAliases)
	require.Zero(t, repo.softDeletedByProvider)
	update := aliasUpdateEngine(svc, roster)
	require.Equal(t, http.StatusBadRequest, putModelAliases(t.Context(), update, map[string]string{"auto": "new"}).Code)
	require.Equal(t, http.StatusOK, putModelAliases(t.Context(), update, map[string]string{"new:1": "new:1"}).Code)
	require.Equal(t, "new:1", key.ModelAliases["new:1"])
	require.Zero(t, roster.calls)
}

type customDiscovery struct {
	provider string
	creds    *requestcontext.Credentials
}

func (l *customDiscovery) ListUpstreamModels(_ context.Context, provider string, creds *requestcontext.Credentials) ([]string, error) {
	l.provider = provider
	l.creds = creds
	return []string{"edge-model"}, nil
}

func TestCustomEndpointDiscovery(t *testing.T) {
	lister := &customDiscovery{}
	engine := gin.New()
	engine.POST("/", admin.DiscoverModelsHandler(lister))
	discover := func(base string) int {
		body, err := json.Marshal(map[string]string{"provider": "custom", "protocol": "anthropic", "base_url": base, "key": "synthetic-new-key"})
		require.NoError(t, err)
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", bytes.NewReader(body)))
		return rec.Code
	}
	require.Equal(t, http.StatusBadRequest, discover("http://edge.example"))
	require.Nil(t, lister.creds)
	require.Equal(t, http.StatusOK, discover("https://edge.example"))
	require.Equal(t, "anthropic", providers.CustomProtocol(lister.provider))
	require.Equal(t, lister.provider, lister.creds.Provider)
	require.Equal(t, "https://edge.example", lister.creds.BaseURL)
	require.Equal(t, requestcontext.SourceBYOK, lister.creds.Source)
}
