package server_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"weave-os/router/internal/auth"
	"weave-os/router/internal/paymentedge"
	"weave-os/router/internal/server"
)

type walletRows struct{ fail bool }

func (s *walletRows) PaidWallets(context.Context, int) ([]paymentedge.PaidWallet, error) {
	if s.fail {
		return nil, errors.New("sensitive database details")
	}
	return []paymentedge.PaidWallet{{Address: "0x1111111111111111111111111111111111111111", Payments: 2, LastPaid: time.Unix(1, 0).UTC()}}, nil
}

func TestPaidWalletsOnlyVisibleToAdmin(t *testing.T) {
	svc := auth.NewService(nil, nil, nil, nil, auth.NoOpAPIKeyCache{}, nil, time.Now).WithAdminPassword("synthetic operator")
	session, _, err := svc.IssueAdminSession()
	require.NoError(t, err)
	rows := &walletRows{}
	engine := gin.New()
	server.RegisterWithFeatures(engine, svc, server.Services{}, fakeHMMRosterSource{}, server.DeploymentModeSelfHosted, nil, nil, nil, nil, server.Features{PaidWallets: rows})
	get := func(cookie string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), "GET", "/admin/v1/paid-wallets", nil)
		req.Header.Set("Authorization", "Bearer rk_synthetic_user")
		req.AddCookie(&http.Cookie{Name: auth.AdminSessionCookieName, Value: cookie, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, req)
		return w
	}
	require.Equal(t, 401, get("").Code)
	require.Equal(t, 401, get("invalid").Code)
	result := get(session)
	require.Equal(t, 200, result.Code)
	require.Equal(t, "private, no-store", result.Header().Get("Cache-Control"))
	require.JSONEq(t, `{"enabled":true,"wallets":[{"address":"0x1111111111111111111111111111111111111111","payments":2,"last_paid":"1970-01-01T00:00:01Z"}]}`, result.Body.String())
	rows.fail = true
	result = get(session)
	require.Equal(t, 503, result.Code)
	require.NotContains(t, result.Body.String(), "sensitive")
}
