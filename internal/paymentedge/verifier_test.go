package paymentedge

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func validX402Payload(t *testing.T) (string, x402PaymentPayload) {
	t.Helper()
	payload := x402PaymentPayload{
		X402Version: 2,
		Accepted: x402Requirements{
			Scheme: "exact", Network: BaseNetwork, Amount: "1000", Asset: BaseUSDCAsset,
			PayTo: testPayTo, MaxTimeoutSeconds: 60, Extra: map[string]string{"name": "USD Coin", "version": "2"},
		},
		Payload: x402ExactPayload{
			Signature: "0x" + strings.Repeat("11", 65),
			Authorization: x402Authorization{
				From: "0x1000000000000000000000000000000000000001", To: testPayTo,
				Value: "1000", ValidAfter: "0", ValidBefore: "2000000000", Nonce: "0x" + strings.Repeat("22", 32),
			},
		},
	}
	raw, err := json.Marshal(payload)
	require.NoError(t, err)
	return base64.StdEncoding.EncodeToString(raw), payload
}

func TestPayAIVerifierX402VerifiesSettlesAndReturnsReceipt(t *testing.T) {
	credential, wantPayload := validX402Payload(t)
	var mu sync.Mutex
	paths := make([]string, 0, 2)
	facilitator := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if !assert.NoError(t, err) {
			return
		}
		var request facilitatorRequest
		if !assert.NoError(t, json.Unmarshal(body, &request)) {
			return
		}
		assert.Equal(t, 2, request.X402Version)
		assert.Equal(t, wantPayload.Accepted, request.PaymentRequirements)
		var gotPayload x402PaymentPayload
		if !assert.NoError(t, json.Unmarshal(request.PaymentPayload, &gotPayload)) {
			return
		}
		assert.Equal(t, wantPayload, gotPayload)
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/verify":
			_, _ = io.WriteString(w, `{"isValid":true,"payer":"0x1000000000000000000000000000000000000001"}`)
		case "/settle":
			_, _ = io.WriteString(w, `{"success":true,"transaction":"0xabababababababababababababababababababababababababababababababab","network":"eip155:8453","payer":"0x1000000000000000000000000000000000000001"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer facilitator.Close()

	verifier, err := NewPayAIVerifier(PayAIConfig{
		PayTo: testPayTo, MinAmountAtomic: "1000", FacilitatorURL: facilitator.URL,
		HTTPClient: facilitator.Client(),
	})
	require.NoError(t, err)
	receipt, err := verifier.VerifyPaymentWithReceipt(context.Background(), Payment{Rail: RailX402, Credential: credential})
	require.NoError(t, err)
	assert.Equal(t, []string{"/verify", "/settle"}, paths)
	decoded, err := base64.StdEncoding.DecodeString(receipt)
	require.NoError(t, err)
	assert.JSONEq(t, `{"success":true,"transaction":"0xabababababababababababababababababababababababababababababababab","network":"eip155:8453","payer":"0x1000000000000000000000000000000000000001"}`, string(decoded))
}

func TestPayAIVerifierX402RejectsLocallyBeforeNetwork(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*x402PaymentPayload)
	}{
		{name: "version", mutate: func(p *x402PaymentPayload) { p.X402Version = 1 }},
		{name: "scheme", mutate: func(p *x402PaymentPayload) { p.Accepted.Scheme = "upto" }},
		{name: "network", mutate: func(p *x402PaymentPayload) { p.Accepted.Network = "eip155:1" }},
		{name: "asset", mutate: func(p *x402PaymentPayload) { p.Accepted.Asset = "0x0000000000000000000000000000000000000000" }},
		{name: "pay to", mutate: func(p *x402PaymentPayload) { p.Accepted.PayTo = "0x0000000000000000000000000000000000000000" }},
		{name: "amount below minimum", mutate: func(p *x402PaymentPayload) { p.Accepted.Amount = "999" }},
		{name: "amount not decimal", mutate: func(p *x402PaymentPayload) { p.Accepted.Amount = "1e3" }},
		{name: "wrong USDC name", mutate: func(p *x402PaymentPayload) { p.Accepted.Extra["name"] = "Tether" }},
		{name: "wrong USDC version", mutate: func(p *x402PaymentPayload) { p.Accepted.Extra["version"] = "1" }},
		{name: "authorization recipient", mutate: func(p *x402PaymentPayload) { p.Payload.Authorization.To = "0x0000000000000000000000000000000000000000" }},
		{name: "authorization amount", mutate: func(p *x402PaymentPayload) { p.Payload.Authorization.Value = "1" }},
		{name: "missing signature", mutate: func(p *x402PaymentPayload) { p.Payload.Signature = "" }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, payload := validX402Payload(t)
			test.mutate(&payload)
			raw, err := json.Marshal(payload)
			require.NoError(t, err)
			called := false
			client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				called = true
				return nil, fmt.Errorf("network must not be called")
			})}
			verifier, err := NewPayAIVerifier(PayAIConfig{PayTo: testPayTo, MinAmountAtomic: "1000", HTTPClient: client})
			require.NoError(t, err)
			_, err = verifier.VerifyPaymentWithReceipt(context.Background(), Payment{
				Rail: RailX402, Credential: base64.StdEncoding.EncodeToString(raw),
			})
			require.Error(t, err)
			assert.False(t, called)
		})
	}
}

func TestPayAIVerifierX402FailsClosedOnFacilitatorResponses(t *testing.T) {
	for _, test := range []struct {
		name       string
		verifyBody string
		settleBody string
		status     int
		wantCalls  int
	}{
		{name: "verify invalid", verifyBody: `{"isValid":false,"invalidReason":"bad_signature"}`, settleBody: `{"success":true,"transaction":"0xabc","network":"eip155:8453"}`, status: http.StatusOK, wantCalls: 1},
		{name: "verify malformed", verifyBody: `{`, settleBody: `{"success":true,"transaction":"0xabc","network":"eip155:8453"}`, status: http.StatusOK, wantCalls: 1},
		{name: "verify HTTP error", verifyBody: `{"isValid":true}`, status: http.StatusBadGateway, wantCalls: 1},
		{name: "settle rejected", verifyBody: `{"isValid":true}`, settleBody: `{"success":false,"errorReason":"insufficient_funds"}`, status: http.StatusOK, wantCalls: 2},
		{name: "settle wrong network", verifyBody: `{"isValid":true}`, settleBody: `{"success":true,"transaction":"0xabc","network":"eip155:1"}`, status: http.StatusOK, wantCalls: 2},
		{name: "settle malformed receipt", verifyBody: `{"isValid":true}`, settleBody: `{"success":true,"network":"eip155:8453","transaction":"0xabc"}`, status: http.StatusOK, wantCalls: 2},
		{name: "settle zero transaction", verifyBody: `{"isValid":true}`, settleBody: `{"success":true,"network":"eip155:8453","transaction":"0x0000000000000000000000000000000000000000000000000000000000000000"}`, status: http.StatusOK, wantCalls: 2},
		{name: "settle missing transaction", verifyBody: `{"isValid":true}`, settleBody: `{"success":true,"network":"eip155:8453"}`, status: http.StatusOK, wantCalls: 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			credential, _ := validX402Payload(t)
			calls := 0
			facilitator := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				w.WriteHeader(test.status)
				if r.URL.Path == "/verify" {
					_, _ = io.WriteString(w, test.verifyBody)
				} else {
					_, _ = io.WriteString(w, test.settleBody)
				}
			}))
			defer facilitator.Close()
			verifier, err := NewPayAIVerifier(PayAIConfig{
				PayTo: testPayTo, MinAmountAtomic: "1000", FacilitatorURL: facilitator.URL, HTTPClient: facilitator.Client(),
			})
			require.NoError(t, err)
			receipt, err := verifier.VerifyPaymentWithReceipt(context.Background(), Payment{Rail: RailX402, Credential: credential})
			require.Error(t, err)
			assert.Empty(t, receipt)
			assert.Equal(t, test.wantCalls, calls)
		})
	}
}

func TestPayAIVerifierL402AndMPP(t *testing.T) {
	secret := []byte("synthetic-macaroon-root-key")
	preimage, err := hex.DecodeString(strings.Repeat("42", 32))
	require.NoError(t, err)
	paymentHash := sha256.Sum256(preimage)
	macaroon := testMacaroon(t, secret, []byte("payment_hash="+hex.EncodeToString(paymentHash[:])), [][]byte{[]byte("account = synthetic")})
	credential := base64.RawURLEncoding.EncodeToString(macaroon) + ":" + hex.EncodeToString(preimage)
	verifier, err := NewPayAIVerifier(PayAIConfig{PayTo: testPayTo, L402MacaroonSecret: secret})
	require.NoError(t, err)
	for _, scheme := range []string{"L402", "Payment"} {
		require.NoError(t, verifier.VerifyPayment(context.Background(), Payment{Rail: RailL402, Scheme: scheme, Credential: credential}))
	}

	wrongPreimage := bytes.Clone(preimage)
	wrongPreimage[0]++
	badPreimage := base64.StdEncoding.EncodeToString(macaroon) + ":" + hex.EncodeToString(wrongPreimage)
	require.Error(t, verifier.VerifyPayment(context.Background(), Payment{Rail: RailL402, Credential: badPreimage}))
	badMacaroon := testMacaroon(t, []byte("wrong-secret"), []byte("payment_hash="+hex.EncodeToString(paymentHash[:])), nil)
	require.Error(t, verifier.VerifyPayment(context.Background(), Payment{
		Rail: RailL402, Credential: base64.StdEncoding.EncodeToString(badMacaroon) + ":" + hex.EncodeToString(preimage),
	}))
	withoutSecret, err := NewPayAIVerifier(PayAIConfig{PayTo: testPayTo})
	require.NoError(t, err)
	require.Error(t, withoutSecret.VerifyPayment(context.Background(), Payment{Rail: RailL402, Credential: credential}))
}

func testMacaroon(t *testing.T, secret, identifier []byte, caveats [][]byte) []byte {
	t.Helper()
	signature := hmac.New(sha256.New, secret)
	_, _ = signature.Write(identifier)
	current := signature.Sum(nil)
	var raw []byte
	raw = appendMacaroonPacket(raw, "identifier", identifier)
	for _, caveat := range caveats {
		raw = appendMacaroonPacket(raw, "cid", caveat)
		mac := hmac.New(sha256.New, current)
		_, _ = mac.Write(caveat)
		current = mac.Sum(nil)
	}
	raw = appendMacaroonPacket(raw, "signature", []byte(hex.EncodeToString(current)))
	raw = append(raw, "0000"...)
	return raw
}

func appendMacaroonPacket(dst []byte, key string, value []byte) []byte {
	length := 4 + len(key) + 1 + len(value) + 1
	dst = append(dst, fmt.Sprintf("%04x", length)...)
	dst = append(dst, key...)
	dst = append(dst, ' ')
	dst = append(dst, value...)
	dst = append(dst, '\n')
	return dst
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}
