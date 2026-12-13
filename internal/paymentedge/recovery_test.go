package paymentedge

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/observability"
)

func TestPaidChallengeOrigin(t *testing.T) {
	var calls int
	e := paymentTestEngine(Config{Enabled: true, X402PayTo: testPayTo, PublicOrigin: "https://example.test"}, &calls)
	w := servePaymentRequest(e, "/v1/route?query=1", nil)
	raw, err := base64.StdEncoding.DecodeString(w.Header().Get(PaymentRequiredHeader))
	require.NoError(t, err)
	assert.Contains(t, string(raw), "https://example.test/v1/route?query=1")
	assert.Contains(t, string(raw), "pr-v1")
	assert.Contains(t, string(raw), `"pr-bound-nonce"`)
	const resource = "https://example.test/v1/route?query=1"
	const salt = "1234567890abcdef1234567890abcdef"
	h := make(http.Header)
	h.Set("X-PR-Salt", salt)
	digest := sha256.Sum256([]byte("pr-v1\n" + resource + "\n" + paidInput + "\n" + salt))
	nonce := fmt.Sprintf("0x%x", digest)
	assert.True(t, validNonceExtension(h, resource, []byte(paidInput), nonce))
	assert.False(t, validNonceExtension(h, resource, []byte(paidInput+" "), nonce))
	assert.Contains(t, string(raw), "PaymentRequired")
}

const paidInput = `{"model":"auto","messages":[{"role":"user","content":"synthetic"}]}`
const paidOutput = `{"choices":[{"message":{"content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{}"}}]}}]}`
const paidMessage = `{"type":"message","content":[{"type":"tool_use","id":"tool_1","name":"lookup","input":{}}]}`
const paidRoute = `{"model":"synthetic"}`
const verifyOK = `{"isValid":true,"payer":"0x1000000000000000000000000000000000000001"}`
const settleOK = `{"success":true,"transaction":"0xabababababababababababababababababababababababababababababababab","network":"eip155:8453","payer":"0x1000000000000000000000000000000000000001"}`

func paidProof(t *testing.T, n int) string {
	t.Helper()
	_, p := validX402Payload(t)
	p.Payload.Authorization.ValidBefore = strconv.FormatInt(time.Now().Unix()+60, 10)
	p.Payload.Authorization.Nonce = fmt.Sprintf("0x%064x", n)
	b, err := json.Marshal(p)
	require.NoError(t, err)
	return base64.StdEncoding.EncodeToString(b)
}

func paidPost(ctx context.Context, h http.Handler, path, proof, key, input string) *httptest.ResponseRecorder {
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, path, strings.NewReader(input))
	r.Header.Set(PaymentSignatureHeader, proof)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer synthetic")
	r.Header.Set("X-Api-Key", "synthetic")
	r.Header.Set("X-Weave-Force-Model", "synthetic")
	r.Header.Set("X-Request-Id", "client-id")
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func paidEngine(t *testing.T, cfg Config, server *httptest.Server, handler gin.HandlerFunc) *gin.Engine {
	t.Helper()
	v, err := NewPayAIVerifier(PayAIConfig{PayTo: testPayTo, FacilitatorURL: server.URL, HTTPClient: server.Client()})
	require.NoError(t, err)
	cfg.Verifier, cfg.Enabled, cfg.InternalRouterKey, cfg.X402PayTo = v, true, "rk_synthetic", testPayTo
	e := gin.New()
	e.Use(observability.Middleware(), Middleware(cfg))
	for _, path := range []string{"/v1/chat/completions", "/v1/messages", "/v1/route"} {
		e.POST(path, handler)
	}
	return e
}

func TestGenerateExactRequiresUsableOutput(t *testing.T) {
	const chat = "/v1/chat/completions"
	const messages = "/v1/messages"
	const route = "/v1/route"
	for _, tc := range []struct {
		name, path, body string
		usable           bool
	}{
		{"empty object", chat, `{}`, false},
		{"empty choices", chat, `{"choices":[]}`, false},
		{"no message", chat, `{"choices":[{"finish_reason":"stop"}]}`, false},
		{"blank chat", chat, `{"choices":[{"message":{"content":" \n","tool_calls":[]}}]}`, false},
		{"empty call", chat, `{"choices":[{"message":{"tool_calls":[{}]}}]}`, false},
		{"blank parts", chat, `{"choices":[{"message":{"content":[{"text":"  "}]}}]}`, false},
		{"chat text", chat, `{"choices":[{"message":{"content":"hello"}}]}`, true},
		{"chat parts", chat, `{"choices":[{"message":{"content":[{"type":"text","text":"hello"}]}}]}`, true},
		{"tool calls", chat, paidOutput, true},
		{"empty blocks", messages, `{"content":[]}`, false},
		{"blank blocks", messages, `{"content":[{"type":"text","text":" "},{"type":"tool_use","name":""}]}`, false},
		{"wrong envelope", messages, paidOutput, false},
		{"message text", messages, `{"content":[{"type":"text","text":"hello"}]}`, true},
		{"tool use", messages, paidMessage, true},
		{"no decision", route, `{"provider":"synthetic"}`, false},
		{"blank model", route, `{"model":" "}`, false},
		{"invalid model", route, `{"model":123}`, false},
		{"error", route, `{"model":"synthetic","error":{}}`, false},
		{"compact route", route, paidRoute, true},
		{"full route", route, `{"model":"synthetic","provider":"test","reason":"test","effort":"low"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := gin.New()
			var result []byte
			e.POST(tc.path, func(c *gin.Context) { result = generateExact(c) }, func(c *gin.Context) {
				c.Data(http.StatusOK, "application/json; charset=utf-8", []byte(tc.body))
			})
			w := httptest.NewRecorder()
			e.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, tc.path, nil))
			assert.Empty(t, w.Body.String())
			if tc.usable {
				assert.Equal(t, "\x00"+tc.body, string(result))
			} else {
				assert.Nil(t, result)
			}
		})
	}
}

func TestExactPaymentNeverChargesWithoutDurableStorage(t *testing.T) {
	var settles atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/verify" {
			_, _ = io.WriteString(w, verifyOK)
			return
		}
		settles.Add(1)
		_, _ = io.WriteString(w, settleOK)
	}))
	defer server.Close()
	e := paidEngine(t, Config{}, server, func(c *gin.Context) { c.Status(502) })
	w := paidPost(t.Context(), e, "/v1/chat/completions", paidProof(t, 1), "", paidInput)
	assert.Zero(t, settles.Load())
	assert.Equal(t, 503, w.Code)
	assert.Empty(t, w.Header().Get(PaymentResponseHeader))
}

// Use a disposable Unix-socket-only cluster, never the operator's database.
func paymentDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	for _, bin := range []string{"initdb", "pg_ctl"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip("local PostgreSQL tools required")
		}
	}
	if os.Geteuid() == 0 {
		t.Skip("initdb cannot run as root")
	}
	dir, err := os.MkdirTemp("", "pr")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	data := filepath.Join(dir, "pg")
	run := func(bin string, args ...string) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Env = []string{"LC_ALL=C", "PATH=" + filepath.Dir(cmd.Path) + ":/usr/bin:/bin"}
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s", out)
	}
	run("initdb", "-D", data, "-U", "test", "-A", "trust", "--no-sync", "-E", "UTF8")
	run("pg_ctl", "-D", data, "-l", filepath.Join(dir, "log"), "-o", "-h '' -k '"+dir+"'", "-w", "start")
	t.Cleanup(func() { run("pg_ctl", "-D", data, "-m", "immediate", "-w", "stop") })
	pool, err := pgxpool.New(t.Context(), "host="+dir+" user=test dbname=postgres sslmode=disable port=5432")
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	_, err = pool.Exec(t.Context(), "CREATE SCHEMA router")
	require.NoError(t, err)
	return pool
}

func TestJournalRandomNonce(t *testing.T) {
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil)
	req := bindExact(r, "/test", "synthetic", nil)
	require.Zero(t, req.cipher.NonceSize())
	plaintext := []byte("synthetic")
	db := &freeDB{tag: "UPDATE 1"}
	journal := PostgresJournal{db: db}
	capture := func() []byte {
		require.True(t, journal.prepare(t.Context(), req, "synthetic", plaintext))
		result, ok := db.args[1].([]byte)
		require.True(t, ok)
		require.Len(t, result, len(plaintext)+28)
		return result
	}
	first, second := capture(), capture()
	require.NotEqual(t, first[:12], second[:12])
	opened, err := req.cipher.Open(nil, nil, first, req.binding)
	require.NoError(t, err)
	require.Equal(t, plaintext, opened)
	_, err = req.cipher.Open(nil, nil, first, []byte("other"))
	require.Error(t, err)
}

type exactRecoveryFixture struct {
	pool                           *pgxpool.Pool
	server                         *httptest.Server
	verifies, settles, generations atomic.Int32
	ambiguous, decline             atomic.Bool
	start                          func(gin.HandlerFunc) http.Handler
	generate                       gin.HandlerFunc
	outputs                        map[string]string
}

func newExactRecoveryFixture(t *testing.T) *exactRecoveryFixture {
	t.Helper()
	fx := &exactRecoveryFixture{pool: paymentDB(t)}
	fx.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/verify" {
			fx.verifies.Add(1)
			if fx.decline.Load() {
				_, _ = io.WriteString(w, `{"isValid":false}`)
				return
			}
			_, _ = io.WriteString(w, verifyOK)
			return
		}
		var prepared int
		err := fx.pool.QueryRow(r.Context(), `SELECT count(*) FROM router.x402_payments WHERE state='settling' AND octet_length(result)>0`).Scan(&prepared)
		assert.NoError(t, err)
		assert.Positive(t, prepared)
		fx.settles.Add(1)
		if fx.ambiguous.Load() {
			panic(http.ErrAbortHandler)
		}
		_, _ = io.WriteString(w, settleOK)
	}))
	t.Cleanup(fx.server.Close)
	fx.start = func(handler gin.HandlerFunc) http.Handler {
		journal, err := NewPostgresJournal(context.Background(), fx.pool)
		require.NoError(t, err)
		return paidEngine(t, Config{Journal: journal}, fx.server, handler)
	}
	fx.outputs = map[string]string{"/v1/chat/completions": paidOutput, "/v1/messages": paidMessage, "/v1/route": paidRoute}
	fx.generate = func(c *gin.Context) {
		fx.generations.Add(1)
		assert.Empty(t, c.GetHeader(PaymentSignatureHeader))
		assert.Empty(t, c.GetHeader("Authorization"))
		assert.Empty(t, c.GetHeader("X-Api-Key"))
		assert.Empty(t, c.GetHeader("X-Weave-Force-Model"))
		assert.Equal(t, "rk_synthetic", c.GetHeader("X-Weave-Router-Key"))
		assert.Equal(t, "application/json", c.ContentType())
		assert.Equal(t, observability.RequestIDFromContext(c.Request.Context()), c.Writer.Header().Get("X-Request-Id"))
		c.Header("X-Request-Id", "upstream-id")
		c.Header("X-Weave-Route-Token", "synthetic-route-token")
		c.Header("Set-Cookie", "private")
		c.JSON(http.StatusOK, json.RawMessage(fx.outputs[c.Request.URL.Path]))
	}
	return fx
}

func TestExactPaymentRecovery(t *testing.T) {
	fx := newExactRecoveryFixture(t)
	fx.assertPathRecovery(t)
	fx.assertGenerationGuards(t)
	fx.assertAmbiguousSettlement(t)
	fx.assertConcurrentClaim(t)
	fx.assertSettlementTimeoutRecovery(t)
	fx.assertInvalidPaymentsRejected(t)
}

func (fx *exactRecoveryFixture) assertPathRecovery(t *testing.T) {
	t.Helper()
	for i, path := range []string{"/v1/chat/completions", "/v1/messages", "/v1/route"} {
		proof, key := paidProof(t, i+1), path
		if i == 0 {
			key = ""
		}
		before := fx.settles.Load()
		empty := fx.start(func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{}) })
		failed := paidPost(t.Context(), empty, path, proof, key, paidInput)
		require.Equal(t, http.StatusBadGateway, failed.Code)
		assert.Contains(t, failed.Body.String(), `"paid":false`)
		assert.Empty(t, failed.Header().Get(PaymentResponseHeader))
		require.Equal(t, before, fx.settles.Load())
		// The failed attempt must release this same proof for a usable reply.
		e := fx.start(func(c *gin.Context) { assert.Equal(t, before, fx.settles.Load()); fx.generate(c) })
		w := paidPost(t.Context(), e, path, proof, key, paidInput)
		require.Equal(t, 200, w.Code, w.Body.String())
		require.Equal(t, fx.outputs[path], w.Body.String())
		assert.NotEqual(t, "client-id", w.Header().Get("X-Request-ID"))
		assert.NotEqual(t, "upstream-id", w.Header().Get("X-Request-ID"))
		receipt, err := base64.StdEncoding.DecodeString(w.Header().Get(PaymentResponseHeader))
		require.NoError(t, err)
		assert.JSONEq(t, settleOK, string(receipt))
		prior := fx.verifies.Load()
		fx.decline.Store(true) // A spent proof can no longer pass /verify.
		restart := fx.start(fx.generate)
		replay := paidPost(t.Context(), restart, path, proof, key, paidInput)
		assert.Equal(t, fx.outputs[path], replay.Body.String())
		assert.Equal(t, prior, fx.verifies.Load())
		for _, response := range []*httptest.ResponseRecorder{w, replay} {
			assert.Equal(t, "application/json", response.Header().Get("Content-Type"))
			assert.Empty(t, response.Header().Get("Set-Cookie"))
			if path == "/v1/route" {
				assert.Equal(t, "synthetic-route-token", response.Header().Get("X-Weave-Route-Token"))
			} else {
				assert.Empty(t, response.Header().Get("X-Weave-Route-Token"))
			}
		}
		for _, h := range []string{PaymentRailHeader, PaymentResponseHeader, "X-Request-ID"} {
			assert.NotEmpty(t, w.Header().Get(h))
			assert.Equal(t, w.Header().Get(h), replay.Header().Get(h))
		}
		fx.decline.Store(false)
		for _, conflict := range []*httptest.ResponseRecorder{
			paidPost(t.Context(), restart, path, proof, key, paidInput+" "),
			paidPost(t.Context(), restart, path+"?changed", proof, key, paidInput),
			paidPost(t.Context(), restart, path, proof, key+"other", paidInput),
		} {
			assert.Equal(t, 409, conflict.Code)
			assert.Empty(t, conflict.Header().Get(PaymentResponseHeader))
		}
		if key != "" {
			assert.Equal(t, 409, paidPost(t.Context(), restart, path, paidProof(t, i+30), key, paidInput).Code)
		}
		assert.Equal(t, before+1, fx.settles.Load())
		assert.Equal(t, before+1, fx.generations.Load())
	}
}

func (fx *exactRecoveryFixture) assertGenerationGuards(t *testing.T) {
	t.Helper()
	const path = "/v1/messages"
	waiting := fx.start(func(c *gin.Context) {
		_, bounded := c.Request.Context().Deadline()
		assert.True(t, bounded)
		c.Status(http.StatusGatewayTimeout)
	})
	assert.Equal(t, 502, paidPost(t.Context(), waiting, path, paidProof(t, 9), "", paidInput).Code)
	for i, status := range []int{502, 200} {
		w := paidPost(t.Context(), fx.start(func(c *gin.Context) { c.Data(status, "application/json", []byte(`{"partial":`)); c.Writer.Flush() }), path, paidProof(t, 10+i), "", paidInput)
		assert.Equal(t, 502, w.Code)
		assert.NotContains(t, w.Body.String(), "partial")
	}
	stream := fx.start(func(c *gin.Context) {
		c.Data(http.StatusOK, "Text/Event-Stream; charset=utf-8", []byte(paidMessage))
	})
	assert.Equal(t, 502, paidPost(t.Context(), stream, path, paidProof(t, 12), "", paidInput).Code)
	e := fx.start(fx.generate)
	assert.Equal(t, 400, paidPost(t.Context(), e, path, paidProof(t, 13), "", `{"stream":true}`).Code)
	fx.decline.Store(true)
	assert.Equal(t, 402, paidPost(t.Context(), e, path, paidProof(t, 14), "", paidInput).Code)
	fx.decline.Store(false)
	assert.EqualValues(t, 3, fx.settles.Load())
}

func (fx *exactRecoveryFixture) assertAmbiguousSettlement(t *testing.T) {
	t.Helper()
	const path = "/v1/messages"
	fx.ambiguous.Store(true)
	proof := paidProof(t, 15)
	for range 2 {
		w := paidPost(t.Context(), fx.start(fx.generate), path, proof, "ambiguous", paidInput)
		assert.Contains(t, w.Body.String(), "settlement_unknown")
		assert.NotContains(t, w.Body.String(), "tool_use")
	}
	assert.EqualValues(t, 4, fx.settles.Load())
	fx.ambiguous.Store(false)
	// An unknown settlement has an encrypted result awaiting reconciliation.
	key := sha256.Sum256([]byte("ambiguous"))
	var sealed []byte
	require.NoError(t, fx.pool.QueryRow(t.Context(), `SELECT result FROM router.x402_payments WHERE state='settling' AND idempotency=$1`, key[:]).Scan(&sealed))
	assert.NotEmpty(t, sealed)
	assert.NotContains(t, string(sealed), "tool_use")
}

func (fx *exactRecoveryFixture) assertConcurrentClaim(t *testing.T) {
	t.Helper()
	const path = "/v1/messages"
	entered, release := make(chan struct{}), make(chan struct{})
	e := fx.start(func(c *gin.Context) { close(entered); <-release; fx.generate(c) })
	proof := paidProof(t, 16)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- paidPost(t.Context(), e, path, proof, "race", paidInput) }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("generation never started")
	}
	assert.Equal(t, 409, paidPost(t.Context(), fx.start(fx.generate), path, proof, "race", paidInput).Code)
	close(release)
	assert.Equal(t, 200, (<-done).Code)
	assert.EqualValues(t, 5, fx.settles.Load())
}

func (fx *exactRecoveryFixture) assertSettlementTimeoutRecovery(t *testing.T) {
	t.Helper()
	const path = "/v1/messages"
	// Lose an otherwise successful facilitator response to a timeout. A later
	// confirmed receipt unlocks the original result without another charge.
	transport := fx.server.Client().Transport
	fx.server.Client().Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		resp, err := transport.RoundTrip(r)
		if err == nil && r.URL.Path == "/settle" {
			_ = resp.Body.Close()
			return nil, context.DeadlineExceeded
		}
		return resp, err
	})
	proof := paidProof(t, 17)
	timedOut := paidPost(t.Context(), fx.start(fx.generate), path, proof, "timeout", paidInput)
	assert.Contains(t, timedOut.Body.String(), "settlement_unknown")
	fx.server.Client().Transport = transport
	again := paidPost(t.Context(), fx.start(fx.generate), path, proof, "timeout", paidInput)
	assert.Contains(t, again.Body.String(), "settlement_unknown")
	journal, err := NewPostgresJournal(t.Context(), fx.pool)
	require.NoError(t, err)
	require.True(t, journal.finish(t.Context(), timedOut.Header().Get("X-Request-ID"), base64.StdEncoding.EncodeToString([]byte(settleOK))))
	recovered := paidPost(t.Context(), fx.start(fx.generate), path, proof, "timeout", paidInput)
	assert.Equal(t, paidMessage, recovered.Body.String())
	assert.EqualValues(t, 6, fx.settles.Load())
}

func (fx *exactRecoveryFixture) assertInvalidPaymentsRejected(t *testing.T) {
	t.Helper()
	const path = "/v1/messages"
	for _, change := range []func(*x402PaymentPayload){
		func(p *x402PaymentPayload) { p.Payload.Authorization.From = testPayTo },
		func(p *x402PaymentPayload) { p.Payload.Authorization.ValidBefore = "1" },
		func(p *x402PaymentPayload) { p.Accepted.Amount = "1001"; p.Payload.Authorization.Value = "1001" },
		func(p *x402PaymentPayload) { p.Accepted.MaxTimeoutSeconds = 61 },
	} {
		_, payload := validX402Payload(t)
		payload.Payload.Authorization.ValidBefore = strconv.FormatInt(time.Now().Unix()+60, 10)
		change(&payload)
		b, err := json.Marshal(payload)
		require.NoError(t, err)
		w := paidPost(t.Context(), fx.start(fx.generate), path, base64.StdEncoding.EncodeToString(b), "", paidInput)
		assert.Equal(t, 402, w.Code)
		assert.Empty(t, w.Header().Get(PaymentResponseHeader))
	}
	assert.EqualValues(t, 6, fx.settles.Load())
}
