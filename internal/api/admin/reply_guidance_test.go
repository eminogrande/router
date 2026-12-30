package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"weave-os/router/internal/api/admin"
	"weave-os/router/internal/auth"
	"weave-os/router/internal/flags"
	"weave-os/router/internal/server/middleware"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type replyGuidanceUpdate struct {
	externalID string
	id         string
	key        flags.Key
	value      *bool
}

type replyGuidanceInstallationRepo struct {
	*fastModeInstallationRepo
	installations []*auth.Installation
	createCalls   int
	updates       []replyGuidanceUpdate
	updateErr     error
}

func newReplyGuidanceRepo(installations ...*auth.Installation) *replyGuidanceInstallationRepo {
	return &replyGuidanceInstallationRepo{
		fastModeInstallationRepo: &fastModeInstallationRepo{},
		installations:            installations,
	}
}

func (r *replyGuidanceInstallationRepo) Create(_ context.Context, params auth.CreateInstallationParams) (*auth.Installation, error) {
	r.createCalls++
	created := &auth.Installation{ID: "created-installation", ExternalID: params.ExternalID, Name: params.Name}
	r.installations = append(r.installations, created)
	return created, nil
}

func (r *replyGuidanceInstallationRepo) ListForExternalID(_ context.Context, externalID string) ([]*auth.Installation, error) {
	var out []*auth.Installation
	for _, installation := range r.installations {
		if installation.ExternalID == externalID {
			out = append(out, installation)
		}
	}
	return out, nil
}

func (r *replyGuidanceInstallationRepo) UpdateBoolFlagOverride(_ context.Context, externalID, id string, key flags.Key, value *bool) error {
	r.updates = append(r.updates, replyGuidanceUpdate{externalID: externalID, id: id, key: key, value: value})
	if r.updateErr != nil {
		return r.updateErr
	}
	for _, installation := range r.installations {
		if installation.ID != id || installation.ExternalID != externalID {
			continue
		}
		bools := make(map[flags.Key]bool, len(installation.FlagOverrides.Bools)+1)
		for k, v := range installation.FlagOverrides.Bools {
			bools[k] = v
		}
		if value == nil {
			delete(bools, key)
		} else {
			bools[key] = *value
		}
		installation.FlagOverrides = flags.Overrides{
			Bools:   bools,
			Ints:    installation.FlagOverrides.Ints,
			Floats:  installation.FlagOverrides.Floats,
			Strings: installation.FlagOverrides.Strings,
		}
		return nil
	}
	return auth.ErrInstallationNotFound
}

func replyGuidanceTestClock() time.Time {
	return time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
}

func replyGuidanceEngine(t *testing.T, repo auth.InstallationRepository) (*gin.Engine, *auth.Service) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	svc := auth.NewService(repo, nil, nil, nil, auth.NoOpAPIKeyCache{}, nil, replyGuidanceTestClock).WithAdminPassword("operator-password")
	engine := gin.New()
	mgmt := engine.Group("/admin/v1", middleware.WithAdminOnly(svc))
	mgmt.GET("/reply-guidance/action-first", admin.GetReplyGuidanceActionFirstHandler(svc))
	mgmt.PUT("/reply-guidance/action-first", admin.UpdateReplyGuidanceActionFirstHandler(svc))
	return engine, svc
}

func adminSession(t *testing.T, svc *auth.Service) *http.Cookie {
	t.Helper()
	token, _, err := svc.IssueAdminSession()
	require.NoError(t, err)
	return &http.Cookie{
		Name:     auth.AdminSessionCookieName,
		Value:    token,
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	}
}

func serveReplyGuidance(t *testing.T, engine *gin.Engine, method, body string, cookie *http.Cookie, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body == "" {
		reader = bytes.NewReader(nil)
	} else {
		reader = bytes.NewReader([]byte(body))
	}
	req := httptest.NewRequestWithContext(t.Context(), method, "http://localhost:8080/admin/v1/reply-guidance/action-first", reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	return rec
}

func decodeReplyGuidanceResponse(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	return body
}

func TestReplyGuidanceActionFirstRequiresAdminOwnerSession(t *testing.T) {
	repo := newReplyGuidanceRepo()
	engine, svc := replyGuidanceEngine(t, repo)
	cookie := adminSession(t, svc)

	for _, tc := range []struct {
		name    string
		method  string
		cookie  *http.Cookie
		headers map[string]string
		body    string
	}{
		{name: "GET without credentials", method: http.MethodGet},
		{name: "PUT without credentials", method: http.MethodPut, body: `{"mode":"on"}`},
		{name: "GET with routing key", method: http.MethodGet, headers: map[string]string{"Authorization": "Bearer rk_" + "routing_key_only_for_auth_test"}},
		{name: "PUT with routing key", method: http.MethodPut, body: `{"mode":"on"}`, headers: map[string]string{"Authorization": "Bearer rk_" + "routing_key_only_for_auth_test"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := serveReplyGuidance(t, engine, tc.method, tc.body, tc.cookie, tc.headers)
			assert.Equal(t, http.StatusUnauthorized, rec.Code)
		})
	}

	t.Run("cross-origin mutation rejected", func(t *testing.T) {
		rec := serveReplyGuidance(t, engine, http.MethodPut, `{"mode":"on"}`, cookie, map[string]string{"Sec-Fetch-Site": "cross-site"})
		assert.Equal(t, http.StatusForbidden, rec.Code)
	})

	rec := serveReplyGuidance(t, engine, http.MethodGet, "", cookie, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, []replyGuidanceUpdate(nil), repo.updates)
	assert.Zero(t, repo.createCalls, "a read must never create an installation")
}

func TestGetReplyGuidanceActionFirstReadsOnlyThisKeyWithoutCreating(t *testing.T) {
	installation := &auth.Installation{
		ID:         "admin-installation",
		ExternalID: auth.AdminInstallationExternalID,
		FlagOverrides: flags.Overrides{Bools: map[flags.Key]bool{
			flags.KeyReplyGuidanceActionFirst: true,
			flags.KeyReplyGuidanceTerse:       true,
			flags.KeyPlannerEnabled:           false,
		}},
	}
	repo := newReplyGuidanceRepo(installation)
	engine, svc := replyGuidanceEngine(t, repo)

	rec := serveReplyGuidance(t, engine, http.MethodGet, "", adminSession(t, svc), nil)

	require.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"mode":"on","overrides_disabled":false}`, rec.Body.String())
	assert.NotContains(t, rec.Body.String(), string(flags.KeyReplyGuidanceTerse))
	assert.NotContains(t, rec.Body.String(), string(flags.KeyPlannerEnabled))
	assert.Zero(t, repo.createCalls)
	assert.Empty(t, repo.updates)
}

func TestGetReplyGuidanceActionFirstInheritsWhenNoAdminInstallationExists(t *testing.T) {
	repo := newReplyGuidanceRepo()
	engine, svc := replyGuidanceEngine(t, repo)

	rec := serveReplyGuidance(t, engine, http.MethodGet, "", adminSession(t, svc), nil)

	require.Equal(t, http.StatusOK, rec.Code)
	body := decodeReplyGuidanceResponse(t, rec)
	assert.Equal(t, "inherit", body["mode"])
	assert.Equal(t, false, body["overrides_disabled"])
	assert.Zero(t, repo.createCalls, "GET must read the admin installation without creating one")
	assert.Empty(t, repo.updates)
}

func TestUpdateReplyGuidanceActionFirstOptsInPreservesUnrelatedAndRollsBack(t *testing.T) {
	installation := &auth.Installation{
		ID:         "admin-installation",
		ExternalID: auth.AdminInstallationExternalID,
		FlagOverrides: flags.Overrides{Bools: map[flags.Key]bool{
			flags.KeyReplyGuidanceTerse: true,
			flags.KeyPlannerEnabled:     false,
		}},
	}
	repo := newReplyGuidanceRepo(installation)
	engine, svc := replyGuidanceEngine(t, repo)
	cookie := adminSession(t, svc)

	rec := serveReplyGuidance(t, engine, http.MethodPut, `{"mode":"on"}`, cookie, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "on", decodeReplyGuidanceResponse(t, rec)["mode"])
	require.Len(t, repo.updates, 1)
	assert.Equal(t, auth.AdminInstallationExternalID, repo.updates[0].externalID)
	assert.Equal(t, "admin-installation", repo.updates[0].id)
	assert.Equal(t, flags.KeyReplyGuidanceActionFirst, repo.updates[0].key)
	require.NotNil(t, repo.updates[0].value)
	assert.True(t, *repo.updates[0].value)
	assert.Equal(t, map[flags.Key]bool{
		flags.KeyReplyGuidanceActionFirst: true,
		flags.KeyReplyGuidanceTerse:       true,
		flags.KeyPlannerEnabled:           false,
	}, installation.FlagOverrides.Bools)

	rec = serveReplyGuidance(t, engine, http.MethodGet, "", cookie, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "on", decodeReplyGuidanceResponse(t, rec)["mode"])

	rec = serveReplyGuidance(t, engine, http.MethodPut, `{"mode":"off"}`, cookie, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "off", decodeReplyGuidanceResponse(t, rec)["mode"])
	assert.Equal(t, map[flags.Key]bool{
		flags.KeyReplyGuidanceActionFirst: false,
		flags.KeyReplyGuidanceTerse:       true,
		flags.KeyPlannerEnabled:           false,
	}, installation.FlagOverrides.Bools)

	rec = serveReplyGuidance(t, engine, http.MethodPut, `{"mode":"inherit"}`, cookie, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "inherit", decodeReplyGuidanceResponse(t, rec)["mode"])
	_, hasActionFirst := installation.FlagOverrides.Bools[flags.KeyReplyGuidanceActionFirst]
	assert.False(t, hasActionFirst)
	assert.Equal(t, map[flags.Key]bool{
		flags.KeyReplyGuidanceTerse: true,
		flags.KeyPlannerEnabled:     false,
	}, installation.FlagOverrides.Bools)

	rec = serveReplyGuidance(t, engine, http.MethodPut, `{"mode":"sometimes"}`, cookie, nil)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Len(t, repo.updates, 3)
}

func TestUpdateReplyGuidanceActionFirstIgnoresArbitraryInstallationIDAndIsolatesOthers(t *testing.T) {
	adminInstallation := &auth.Installation{ID: "admin-installation", ExternalID: auth.AdminInstallationExternalID}
	other := &auth.Installation{ID: "other-installation", ExternalID: "other-external"}
	repo := newReplyGuidanceRepo(adminInstallation, other)
	engine, svc := replyGuidanceEngine(t, repo)

	rec := serveReplyGuidance(t, engine, http.MethodPut, `{"mode":"on","installation_id":"other-installation"}`, adminSession(t, svc), nil)
	require.Equal(t, http.StatusOK, rec.Code)

	require.Len(t, repo.updates, 1)
	assert.Equal(t, auth.AdminInstallationExternalID, repo.updates[0].externalID)
	assert.Equal(t, "admin-installation", repo.updates[0].id)
	assert.Equal(t, map[flags.Key]bool{flags.KeyReplyGuidanceActionFirst: true}, adminInstallation.FlagOverrides.Bools)
	assert.True(t, other.FlagOverrides.IsEmpty(), "another installation must stay untouched")
	assert.Zero(t, repo.createCalls)
}

func TestUpdateReplyGuidanceActionFirstRejectsInvalidBodyBeforeCreating(t *testing.T) {
	repo := newReplyGuidanceRepo()
	engine, svc := replyGuidanceEngine(t, repo)
	cookie := adminSession(t, svc)

	for _, body := range []string{`{"mode":"sometimes"}`, `{"unrelated":true}`, `not-json`} {
		t.Run(body, func(t *testing.T) {
			rec := serveReplyGuidance(t, engine, http.MethodPut, body, cookie, nil)
			assert.Equal(t, http.StatusBadRequest, rec.Code)
			assert.Zero(t, repo.createCalls)
			assert.Empty(t, repo.updates)
		})
	}
}

func TestUpdateReplyGuidanceActionFirstRejectsWhenOverridesAreDisabled(t *testing.T) {
	installation := &auth.Installation{
		ID:            "admin-installation",
		ExternalID:    auth.AdminInstallationExternalID,
		FlagOverrides: flags.Overrides{Bools: map[flags.Key]bool{flags.KeyReplyGuidanceActionFirst: true}},
	}
	repo := newReplyGuidanceRepo(installation)
	engine, svc := replyGuidanceEngine(t, repo)
	svc.WithFlagOverridesDisabled(true)
	cookie := adminSession(t, svc)

	rec := serveReplyGuidance(t, engine, http.MethodGet, "", cookie, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, map[string]any{"mode": "on", "overrides_disabled": true}, decodeReplyGuidanceResponse(t, rec))

	for _, mode := range []string{"on", "off", "inherit"} {
		rec = serveReplyGuidance(t, engine, http.MethodPut, `{"mode":"`+mode+`"}`, cookie, nil)
		assert.Equal(t, http.StatusConflict, rec.Code, mode)
		assert.Equal(t, "flag_overrides_disabled", decodeReplyGuidanceResponse(t, rec)["error"])
	}
	assert.Empty(t, repo.updates)
	assert.Equal(t, map[flags.Key]bool{flags.KeyReplyGuidanceActionFirst: true}, installation.FlagOverrides.Bools)
	assert.Zero(t, repo.createCalls)
}

func TestUpdateReplyGuidanceActionFirstCreatesAdminInstallationOnlyOnWrite(t *testing.T) {
	repo := newReplyGuidanceRepo()
	engine, svc := replyGuidanceEngine(t, repo)
	cookie := adminSession(t, svc)

	rec := serveReplyGuidance(t, engine, http.MethodPut, `{"mode":"on"}`, cookie, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "on", decodeReplyGuidanceResponse(t, rec)["mode"])
	assert.Equal(t, 1, repo.createCalls)
	require.Len(t, repo.updates, 1)
	assert.Equal(t, auth.AdminInstallationExternalID, repo.updates[0].externalID)
	assert.Equal(t, "created-installation", repo.updates[0].id)

	rec = serveReplyGuidance(t, engine, http.MethodGet, "", cookie, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "on", decodeReplyGuidanceResponse(t, rec)["mode"])
	assert.Equal(t, 1, repo.createCalls)
}
