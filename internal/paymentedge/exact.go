package paymentedge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"

	"weave-os/router/internal/requestcontext"
)

func exactError(c *gin.Context, status int, code, action string, paid any, retry bool) {
	c.AbortWithStatusJSON(status, gin.H{"error": code, "code": code, "request_id": c.Writer.Header().Get("X-Request-ID"),
		"paid": paid, "retryable": retry, "next_action": action})
}

func exactResult(c *gin.Context, rec exactRecord) {
	// HTTP header values cannot contain NUL. Keep the route token inside the
	// encrypted result and the provider JSON byte-for-byte intact.
	token, body, ok := bytes.Cut(rec.result, []byte{0})
	if !ok {
		exactError(c, 503, "result_unavailable", "reconcile_payment", true, false)
		return
	}
	if c.Request.URL.Path == "/v1/route" && len(token) > 0 {
		c.Header("X-Weave-Route-Token", string(token))
	}
	c.Header("X-Request-ID", rec.id)
	c.Header(PaymentRailHeader, RailX402)
	c.Header(PaymentResponseHeader, rec.receipt)
	c.Abort()
	c.Data(http.StatusOK, "application/json", body)
}

func serveExact(c *gin.Context, cfg Config, v *PayAIVerifier, proof string) {
	r := c.Request
	ctx := r.Context()
	id := c.Writer.Header().Get("X-Request-ID")
	if id == "" {
		id = uuid.NewString()
		c.Header("X-Request-ID", id)
	}
	c.Header("Cache-Control", "no-store")
	if cfg.Journal == nil {
		exactError(c, 503, "journal_unavailable", "retry_same_request", nil, true)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, requestcontext.MaxRequestBodyBytes+1))
	var input struct {
		Stream bool `json:"stream"`
	}
	if err != nil || len(body) > requestcontext.MaxRequestBodyBytes || r.Method != http.MethodPost ||
		len(r.Header.Values(PaymentSignatureHeader)) != 1 || len(r.Header.Values("Idempotency-Key")) > 1 ||
		len(r.Header.Values("X-PR-Salt")) > 1 ||
		json.Unmarshal(body, &input) != nil || !bytes.HasPrefix(bytes.TrimSpace(body), []byte("{")) {
		exactError(c, 400, "invalid_request", "correct_request", false, false)
		return
	}
	if input.Stream {
		exactError(c, 400, "streaming_not_supported", "send_nonstreaming_request", false, false)
		return
	}
	resource := cfg.PublicOrigin + r.URL.RequestURI()
	binding := bindExact(r, resource, proof, body)
	rec, err := cfg.Journal.lookup(ctx, binding)
	if err != nil {
		exactError(c, 503, "journal_unavailable", "retry_same_request", nil, true)
		return
	}
	switch rec.state {
	case "paid":
		exactResult(c, rec)
		return
	case "settling":
		c.Header("X-Request-ID", rec.id)
		exactError(c, 409, "settlement_unknown", "reconcile_payment", nil, false)
		return
	}
	req, auth, err := v.parseExact(proof)
	target := gjson.GetBytes(req.PaymentPayload, "resource.url").String()
	if err != nil || (target != "" && target != resource && target != r.URL.RequestURI()) ||
		!auth.validWindow(req.PaymentRequirements.MaxTimeoutSeconds, cfg.X402MaxTimeoutSeconds) ||
		!validNonceExtension(r.Header, resource, body, auth.Nonce) {
		setChallengeHeaders(c, cfg)
		exactError(c, 402, "invalid_payment", "check_payment", false, false)
		return
	}
	payer, err := v.verifyExact(ctx, req)
	if err != nil && !errors.Is(err, ErrInvalidPayment) {
		exactError(c, 503, "verification_unavailable", "retry_same_request", false, true)
		return
	}
	if err != nil || !strings.EqualFold(payer, auth.From) {
		setChallengeHeaders(c, cfg)
		exactError(c, 402, "verification_declined", "check_payment", false, false)
		return
	}
	owned, err := cfg.Journal.claim(ctx, binding, payer, auth.Nonce, id)
	if err != nil {
		exactError(c, 503, "journal_unavailable", "retry_same_request", nil, true)
		return
	}
	if !owned {
		if rec.state == "generating" {
			c.Header("X-Request-ID", rec.id)
			exactError(c, 409, "payment_in_progress", "retry_same_request", nil, true)
		} else {
			exactError(c, 409, "payment_conflict", "check_original_request", nil, false)
		}
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	// The public payment authorizes only this inference, never caller-supplied
	// provider credentials, funding or routing overrides.
	headers := make(http.Header)
	headers.Set("Content-Type", "application/json")
	for _, name := range []string{"Anthropic-Version", "Anthropic-Beta"} {
		if value := r.Header.Get(name); value != "" {
			headers.Set(name, value)
		}
	}
	r.Header = headers
	injectInternalRouterKey(r, "", cfg.InternalRouterKey)
	r.Header.Set(PaymentRailHeader, RailX402)
	// Inference cannot outlive the verified authorization, even if the client
	// leaves its connection open. A canceled turn must not start settlement.
	deadline, _ := strconv.ParseInt(auth.ValidBefore, 10, 64) // checked by validWindow
	generation, stopGeneration := context.WithDeadline(ctx, time.Unix(deadline, 0))
	defer stopGeneration()
	c.Request = r.WithContext(generation)
	result := generateExact(c)
	if result == nil || generation.Err() != nil || !auth.validWindow(req.PaymentRequirements.MaxTimeoutSeconds, cfg.X402MaxTimeoutSeconds) {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		cfg.Journal.release(cleanup, id)
		exactError(c, 502, "generation_failed", "retry_same_request", false, true)
		return
	}
	if !cfg.Journal.prepare(ctx, binding, id, result) {
		exactError(c, 503, "journal_unavailable", "retry_same_request", nil, true)
		return
	}
	// The client may disappear while the facilitator is committing. Persist the
	// outcome independently of the HTTP connection and never re-submit.
	settleCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 12*time.Second)
	defer cancel()
	receipt, err := v.settleExact(settleCtx, req, payer)
	if err != nil {
		exactError(c, 502, "settlement_unknown", "reconcile_payment", nil, false)
		return
	}
	finishCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	if !cfg.Journal.finish(finishCtx, id, receipt) {
		// We already have a confirmed payment and a durable result. Deliver
		// both while the client is connected; the fence still prevents retries.
		c.Header("X-Payment-Recovery", "reconciliation_required")
	}
	exactResult(c, exactRecord{id: id, receipt: receipt, result: result})
}

func validNonceExtension(headers http.Header, resource string, body []byte, nonce string) bool {
	salts := headers.Values("X-PR-Salt")
	if len(salts) == 0 {
		return true
	}
	salt := salts[0]
	if len(salts) != 1 || len(salt) != 32 || strings.ToLower(salt) != salt || !strings.HasPrefix(resource, "https://") {
		return false
	}
	if _, err := hex.DecodeString(salt); err != nil {
		return false
	}
	h := sha256.New()
	h.Write([]byte("pr-v1\n" + resource + "\n"))
	h.Write(body)
	h.Write([]byte("\n" + salt))
	return nonce == "0x"+hex.EncodeToString(h.Sum(nil))
}

func (a x402Authorization) validWindow(timeout, maxTimeout int) bool {
	if maxTimeout <= 0 {
		maxTimeout = 60
	}
	after, err1 := strconv.ParseUint(a.ValidAfter, 10, 63)
	before, err2 := strconv.ParseUint(a.ValidBefore, 10, 63)
	now := uint64(time.Now().Unix())
	nonce, err3 := hex.DecodeString(strings.TrimPrefix(a.Nonce, "0x"))
	return err1 == nil && err2 == nil && err3 == nil && strings.HasPrefix(a.Nonce, "0x") && len(nonce) == 32 &&
		timeout == maxTimeout && after < now && before > now && before-now <= uint64(maxTimeout)
}

// Isolate both headers and body, including Gin's WriteString and Flush paths.
// Only usable output for the requested endpoint can cross the settlement barrier.
type exactWriter struct {
	gin.ResponseWriter
	header            http.Header
	body              bytes.Buffer
	status            int
	written, overflow bool
}

func (w *exactWriter) Header() http.Header { return w.header }
func (w *exactWriter) Status() int         { return w.status }
func (w *exactWriter) Size() int {
	if !w.written {
		return -1
	}
	return w.body.Len()
}
func (w *exactWriter) Written() bool { return w.written }
func (w *exactWriter) WriteHeader(code int) {
	if !w.written && code > 0 {
		w.status = code
	}
}
func (w *exactWriter) WriteHeaderNow()                   { w.written = true }
func (w *exactWriter) Flush()                            { w.WriteHeaderNow() }
func (w *exactWriter) WriteString(s string) (int, error) { return w.Write([]byte(s)) }
func (w *exactWriter) Write(p []byte) (int, error) {
	w.written = true
	if w.overflow || len(p) > requestcontext.MaxRequestBodyBytes-w.body.Len() {
		w.overflow = true
		return 0, io.ErrShortWrite
	}
	return w.body.Write(p)
}

func generateExact(c *gin.Context) []byte {
	w := &exactWriter{ResponseWriter: c.Writer, header: c.Writer.Header().Clone(), status: 200}
	c.Writer = w
	defer func() { c.Writer = w.ResponseWriter }()
	c.Next()
	b := w.body.Bytes()
	if w.overflow || w.status != http.StatusOK {
		return nil
	}
	if ct := w.header.Get("Content-Type"); ct != "" {
		media, _, err := mime.ParseMediaType(ct)
		if err != nil || (media != "application/json" && !strings.HasSuffix(media, "+json")) {
			return nil
		}
	}
	if !hasExactOutput(c.Request.URL.Path, b) {
		return nil
	}
	var token string
	if c.Request.URL.Path == "/v1/route" {
		token = w.header.Get("X-Weave-Route-Token")
		if strings.ContainsAny(token, "\x00\r\n") {
			return nil
		}
	}
	return append([]byte(token+"\x00"), b...)
}

func hasExactOutput(path string, body []byte) bool {
	if !json.Valid(body) {
		return false
	}
	reply := gjson.ParseBytes(body)
	if !reply.IsObject() || reply.Get("error").Exists() || reply.Get("type").Str == "error" {
		return false
	}
	nonblank := func(value gjson.Result) bool { return strings.TrimSpace(value.Str) != "" }
	switch path {
	case "/v1/route":
		// Compact decisions can contain just the model, without a usage token.
		return nonblank(reply.Get("model"))
	case requestcontext.RoutePathChatCompletions:
		choices := reply.Get("choices")
		if !choices.IsArray() {
			return false
		}
		message := choices.Get("0.message")
		content := message.Get("content")
		if nonblank(content) {
			return true
		}
		if content.IsArray() {
			for _, part := range content.ForEach {
				if nonblank(part.Get("text")) {
					return true
				}
			}
		}
		if calls := message.Get("tool_calls"); calls.IsArray() {
			for _, call := range calls.ForEach {
				if nonblank(call.Get("function.name")) {
					return true
				}
			}
		}
	case requestcontext.RoutePathMessages:
		content := reply.Get("content")
		if !content.IsArray() {
			return false
		}
		for _, block := range content.ForEach {
			kind := block.Get("type").Str
			if (kind == "text" && nonblank(block.Get("text"))) ||
				(kind == "tool_use" && nonblank(block.Get("name"))) {
				return true
			}
		}
	}
	return false
}
