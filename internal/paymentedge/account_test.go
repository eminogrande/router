package paymentedge

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/sha3"
)

type testWalletLookup struct {
	address string
	lookups []string
}

func (s *testWalletLookup) PaidWallet(_ context.Context, address string) (PaidWallet, bool, error) {
	s.lookups = append(s.lookups, address)
	if address != s.address {
		return PaidWallet{}, false, nil
	}
	return PaidWallet{Address: address, Payments: 2, LastPaid: time.Unix(1, 0)}, true, nil
}

func TestWalletAccountProofAndIsolation(t *testing.T) {
	const origin = "https://router.example"
	key, err := secp256k1.GeneratePrivateKey()
	require.NoError(t, err)
	digest := sha3.NewLegacyKeccak256()
	_, _ = digest.Write(key.PubKey().SerializeUncompressed()[1:])
	addr := "0x" + hex.EncodeToString(digest.Sum(nil)[12:])
	store := &testWalletLookup{address: addr}
	engine := gin.New()
	RegisterAccountRoutes(engine, store, origin, nil)
	send := func(method, path, from, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), method, origin+"/v1/account"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", from)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, r)
		require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
		return w
	}
	require.Equal(t, 401, send("GET", "?address="+addr, origin, "", nil).Code)
	input := `{"address":"` + addr + `"}`
	require.Equal(t, 403, send("POST", "/challenge", "https://other.example", input, nil).Code)
	challenge := func(address string) (*http.Cookie, string) {
		w := send("POST", "/challenge", origin, `{"address":"`+address+`"}`, nil)
		require.Equal(t, 200, w.Code)
		var response struct{ Message string }
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
		require.Contains(t, response.Message, "router.example wants you to sign in with your Ethereum account:")
		require.Contains(t, response.Message, "Chain ID: 8453")
		require.Contains(t, strings.ToLower(response.Message), address)
		sig := ecdsa.SignCompact(key, personalDigest(response.Message), false)
		proof := "0x" + hex.EncodeToString(append(sig[1:], sig[0]))
		return w.Result().Cookies()[0], `{"signature":"` + proof + `"}`
	}
	wrong, stolen := challenge(walletA)
	require.Equal(t, 401, send("POST", "/session", origin, stolen, wrong).Code)
	nonce, proof := challenge(addr)
	require.Equal(t, 401, send("POST", "/session", origin, proof, nil).Code)
	require.Empty(t, store.lookups)
	signed := send("POST", "/session", origin, proof, nonce)
	require.Equal(t, 200, signed.Code)
	require.JSONEq(t, `{"address":"`+addr+`","payments":2,"last_paid":"1970-01-01T00:00:01Z"}`, signed.Body.String())
	var session *http.Cookie
	for _, cookie := range signed.Result().Cookies() {
		if cookie.MaxAge > 0 {
			session = cookie
		}
	}
	require.NotNil(t, session)
	require.True(t, session.Secure && session.HttpOnly && session.SameSite == http.SameSiteStrictMode)
	require.NotContains(t, session.Value, addr)
	require.Equal(t, 401, send("POST", "/session", origin, proof, nonce).Code)
	require.Equal(t, 403, send("GET", "", "https://other.example", "", session).Code)
	self := send("GET", "?address="+walletA, "", "", session)
	require.Equal(t, 200, self.Code)
	require.JSONEq(t, signed.Body.String(), self.Body.String())
	require.Equal(t, []string{addr, addr}, store.lookups)
	require.Equal(t, 403, send("DELETE", "/session", "", "", session).Code)
	require.Equal(t, 204, send("DELETE", "/session", origin, "", session).Code)
	require.Equal(t, 401, send("GET", "", origin, "", session).Code)
}
