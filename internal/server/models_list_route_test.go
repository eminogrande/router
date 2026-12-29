package server_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/server"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRoutingKeyModelListComesFromTheRouter(t *testing.T) {
	gin.SetMode(gin.TestMode)
	installation := &auth.Installation{ID: "installation-1"}
	repo := readKeyRepo{installation: installation, scopes: map[string]auth.APIKeyScope{"rk_models": auth.ScopeRouting}}
	authSvc := auth.NewService(nil, repo, nil, nil, auth.NoOpAPIKeyCache{}, nil, time.Now)
	engine := gin.New()
	server.RegisterWithFeatures(engine, authSvc, server.Services{}, nil, server.DeploymentModeManaged, nil, nil, nil, nil, server.Features{})

	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/models", nil)
	request.Header.Set(auth.RouterKeyHeader, "rk_models")
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, request)

	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var listing struct {
		Object string `json:"object"`
		Data   []struct {
			ID     string `json:"id"`
			Object string `json:"object"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &listing))
	assert.Equal(t, "list", listing.Object)
	require.NotEmpty(t, listing.Data)
	assert.Equal(t, "auto", listing.Data[0].ID, "the auto model comes first")
	for _, entry := range listing.Data {
		assert.Equal(t, "model", entry.Object)
	}
}
