package main

import (
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

func TestMustRegisterPaymentEdgeBootGuards(t *testing.T) {
	const bearer = "synthetic-admin-bearer"
	const routerKey = "rk_paid_internal"
	for _, test := range []struct {
		name      string
		env       map[string]string
		wantPanic string
	}{
		{
			name: "disabled leaves the engine untouched",
			env:  map[string]string{"ROUTER_PAYMENT_EDGE_ENABLED": "false"},
		},
		{
			name:      "internal bearer is required",
			env:       map[string]string{"ROUTER_PAYMENT_EDGE_ENABLED": "true", "ROUTER_INTERNAL_BEARER": ""},
			wantPanic: "ROUTER_INTERNAL_BEARER is required when ROUTER_PAYMENT_EDGE_ENABLED=true",
		},
		{
			name:      "internal router key must be an rk_ key",
			env:       map[string]string{"ROUTER_PAYMENT_EDGE_ENABLED": "true", "ROUTER_INTERNAL_BEARER": bearer, "ROUTER_INTERNAL_ROUTER_KEY": "sk_other"},
			wantPanic: "ROUTER_INTERNAL_ROUTER_KEY must be an active rk_* key",
		},
		{
			name: "l402 secret is required when l402 is enabled",
			env: map[string]string{
				"ROUTER_PAYMENT_EDGE_ENABLED": "true", "ROUTER_INTERNAL_BEARER": bearer,
				"ROUTER_INTERNAL_ROUTER_KEY": routerKey, "ROUTER_L402_ENABLED": "true", "ROUTER_L402_MACAROON_SECRET": "",
			},
			wantPanic: "ROUTER_L402_MACAROON_SECRET is required when ROUTER_L402_ENABLED=true",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			for key, value := range test.env {
				t.Setenv(key, value)
			}
			register := func() { mustRegisterPaymentEdge(gin.New(), nil) }
			if test.wantPanic == "" {
				assert.NotPanics(t, register)
				return
			}
			assert.PanicsWithValue(t, test.wantPanic, register)
		})
	}
}
