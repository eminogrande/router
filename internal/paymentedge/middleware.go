package paymentedge

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"weave-os/router/internal/observability"
)

const (
	PaymentSignatureHeader = "PAYMENT-SIGNATURE"
	PaymentRequiredHeader  = "PAYMENT-REQUIRED"
	PaymentRailHeader      = "X-Payment-Rail"

	RailX402 = "x402"
	RailL402 = "l402"

	BaseNetwork       = "eip155:8453"
	BaseUSDCAsset     = "0x833589fcd6edb6e08f4c7c32d4f71b54bda02913"
	DefaultX402Amount = "1000"
)

type Payment struct {
	Rail       string
	Scheme     string
	Credential string
	Method     string
	Path       string
}

type Verifier interface {
	VerifyPayment(context.Context, Payment) error
}

type VerifierFunc func(context.Context, Payment) error

func (f VerifierFunc) VerifyPayment(ctx context.Context, payment Payment) error {
	return f(ctx, payment)
}

type Config struct {
	Enabled               bool
	PublicOrigin          string
	X402PayTo             string
	X402Amount            string
	X402MaxTimeoutSeconds int
	L402Enabled           bool
	Verifier              Verifier
	Journal               *PostgresJournal
	TokenStore            TokenStore
	InternalRouterKey     string
	verifiedKeys          *verifiedKeyCache
}

func Middleware(cfg Config) gin.HandlerFunc {
	if cfg.verifiedKeys == nil {
		cfg.verifiedKeys = newVerifiedKeyCache(verifiedKeyTTL, verifiedKeyCapacity, time.Now)
	}
	return func(c *gin.Context) {
		if !cfg.Enabled || !protectedPath(c.Request.URL.Path) {
			c.Next()
			return
		}

		c.Request.Header.Del(PaymentRailHeader)
		if token, presented := nuriTokenFromRequest(c.Request); presented {
			c.Request.Header.Del(PaymentSignatureHeader)
			serveNuriToken(c, cfg, token)
			return
		}
		if hasRouterAuth(c) {
			c.Request.Header.Del(PaymentSignatureHeader)
			c.Next()
			return
		}
		if serveVerifiedPayment(c, cfg) {
			return
		}

		setChallengeHeaders(c, cfg)
		c.AbortWithStatusJSON(http.StatusPaymentRequired, gin.H{"error": "payment_required"})
	}
}

func serveNuriToken(c *gin.Context, cfg Config, token string) {
	if cfg.TokenStore == nil || token == "" {
		writeUnauthorized(c)
		return
	}
	record, err := cfg.TokenStore.Authenticate(c.Request.Context(), token)
	if err == nil {
		cfg.verifiedKeys.remember(token, record)
		injectInternalRouterKey(c.Request, token, cfg.InternalRouterKey)
		c.Next()
		return
	}
	if errors.Is(err, ErrInvalidToken) {
		cfg.verifiedKeys.forget(token)
		writeUnauthorized(c)
		return
	}
	observability.FromGin(c).Warn("Nuri token store unavailable; falling back to a remembered key", "err", err)
	if _, ok := cfg.verifiedKeys.lookup(token); !ok {
		writePaymentEdgeBusy(c)
		return
	}
	injectInternalRouterKey(c.Request, token, cfg.InternalRouterKey)
	c.Next()
}

func writePaymentEdgeBusy(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Header("Retry-After", "1")
	c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "service_unavailable"})
}

func serveVerifiedPayment(c *gin.Context, cfg Config) bool {
	for _, payment := range paymentsFromRequest(c.Request) {
		if cfg.Verifier == nil || (payment.Rail == RailL402 && !cfg.L402Enabled) {
			continue
		}
		if verifier, ok := cfg.Verifier.(*PayAIVerifier); ok && payment.Rail == RailX402 {
			serveExact(c, cfg, verifier, payment.Credential)
			return true
		}
		if verifier, ok := cfg.Verifier.(*PayAIVerifier); ok && payment.Rail == RailL402 {
			if serveL402(c, cfg, verifier, payment) {
				return true
			}
			continue
		}
		c.Request.Header.Del(PaymentSignatureHeader)
		receipt, err := verifyWithReceipt(c.Request.Context(), cfg.Verifier, payment)
		if err != nil {
			continue
		}
		injectInternalRouterKey(c.Request, "", cfg.InternalRouterKey)
		c.Request.Header.Set(PaymentRailHeader, payment.Rail)
		c.Header(PaymentRailHeader, payment.Rail)
		if receipt != "" {
			c.Header(PaymentResponseHeader, receipt)
		}
		c.Next()
		return true
	}
	return false
}

func serveL402(c *gin.Context, cfg Config, verifier *PayAIVerifier, payment Payment) bool {
	paymentHash, err := verifier.verifyL402(payment.Credential)
	if err != nil {
		return false
	}
	if cfg.Journal == nil {
		writeJournalUnavailable(c)
		return true
	}
	id := c.Writer.Header().Get("X-Request-ID")
	if id == "" {
		id = uuid.NewString()
		c.Header("X-Request-ID", id)
	}
	claimed, err := cfg.Journal.claimL402(c.Request.Context(), paymentHash, id)
	if err != nil {
		writeJournalUnavailable(c)
		return true
	}
	if !claimed {
		return false
	}
	c.Request.Header.Del(PaymentSignatureHeader)
	injectInternalRouterKey(c.Request, "", cfg.InternalRouterKey)
	c.Request.Header.Set(PaymentRailHeader, payment.Rail)
	c.Header(PaymentRailHeader, payment.Rail)
	c.Next()
	return true
}

func writeJournalUnavailable(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "journal_unavailable"})
}

func protectedPath(path string) bool {
	switch path {
	case "/v1/chat/completions", "/v1/messages", "/v1/route":
		return true
	default:
		return false
	}
}

func hasRouterAuth(c *gin.Context) bool {
	if hasRouterBearer(c.GetHeader("Authorization")) {
		return true
	}
	for _, header := range []string{"X-Weave-Router-Key", "x-api-key"} {
		if isRouterCredential(strings.TrimSpace(c.GetHeader(header))) {
			return true
		}
	}
	return false
}

func isRouterCredential(credential string) bool {
	return strings.HasPrefix(credential, "rk_") && len(credential) > len("rk_") &&
		!strings.ContainsAny(credential, " \t\r\n")
}

func nuriTokenFromRequest(req *http.Request) (string, bool) {
	credentials := []string{
		strings.TrimSpace(req.Header.Get("X-Weave-Router-Key")),
		strings.TrimSpace(req.Header.Get("x-api-key")),
	}
	if scheme, credential := authorizationParts(req.Header.Get("Authorization")); strings.EqualFold(scheme, "Bearer") {
		credentials = append(credentials, credential)
	}
	found := ""
	for _, credential := range credentials {
		if !strings.HasPrefix(credential, NuriTokenPrefix) {
			continue
		}
		if found != "" && found != credential {
			return "", true
		}
		found = credential
	}
	return found, found != ""
}

func injectInternalRouterKey(req *http.Request, nuriToken, internalKey string) {
	if internalKey == "" {
		return
	}
	if nuriToken != "" {
		if _, bearer := authorizationParts(req.Header.Get("Authorization")); bearer == nuriToken {
			req.Header.Del("Authorization")
		}
		if strings.TrimSpace(req.Header.Get("x-api-key")) == nuriToken {
			req.Header.Del("x-api-key")
		}
	}
	if scheme, _ := authorizationParts(req.Header.Get("Authorization")); strings.EqualFold(scheme, "L402") || strings.EqualFold(scheme, "Payment") {
		req.Header.Del("Authorization")
	}
	req.Header.Set("X-Weave-Router-Key", internalKey)
}

func verifyWithReceipt(ctx context.Context, verifier Verifier, payment Payment) (string, error) {
	if receiptVerifier, ok := verifier.(interface {
		VerifyPaymentWithReceipt(context.Context, Payment) (string, error)
	}); ok {
		return receiptVerifier.VerifyPaymentWithReceipt(ctx, payment)
	}
	return "", verifier.VerifyPayment(ctx, payment)
}

func writeUnauthorized(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
}

func hasRouterBearer(header string) bool {
	scheme, credential := authorizationParts(header)
	return strings.EqualFold(scheme, "Bearer") && isRouterCredential(credential)
}

func paymentsFromRequest(req *http.Request) []Payment {
	payments := make([]Payment, 0, 2)
	if signature := strings.TrimSpace(req.Header.Get(PaymentSignatureHeader)); signature != "" {
		payments = append(payments, Payment{
			Rail: RailX402, Scheme: "exact", Credential: signature, Method: req.Method, Path: req.URL.Path,
		})
	}
	scheme, credential := authorizationParts(req.Header.Get("Authorization"))
	if credential != "" && (strings.EqualFold(scheme, "L402") || strings.EqualFold(scheme, "Payment")) {
		payments = append(payments, Payment{
			Rail: RailL402, Scheme: scheme, Credential: credential, Method: req.Method, Path: req.URL.Path,
		})
	}
	return payments
}

func authorizationParts(header string) (scheme, credential string) {
	header = strings.TrimSpace(header)
	separator := strings.IndexAny(header, " \t")
	if separator < 0 {
		return header, ""
	}
	return header[:separator], strings.TrimSpace(header[separator+1:])
}

func setChallengeHeaders(c *gin.Context, cfg Config) {
	amount := strings.TrimSpace(cfg.X402Amount)
	if amount == "" {
		amount = DefaultX402Amount
	}
	maxTimeout := cfg.X402MaxTimeoutSeconds
	if maxTimeout <= 0 {
		maxTimeout = 60
	}
	challenge := struct {
		Extensions  gin.H  `json:"extensions,omitempty"`
		X402Version int    `json:"x402Version"`
		Error       string `json:"error"`
		Resource    struct {
			URL         string `json:"url"`
			Description string `json:"description"`
			MimeType    string `json:"mimeType"`
		} `json:"resource"`
		Accepts []struct {
			Scheme            string            `json:"scheme"`
			Network           string            `json:"network"`
			Amount            string            `json:"amount"`
			Asset             string            `json:"asset"`
			PayTo             string            `json:"payTo"`
			MaxTimeoutSeconds int               `json:"maxTimeoutSeconds"`
			Extra             map[string]string `json:"extra"`
		} `json:"accepts"`
	}{
		X402Version: 2,
		Error:       "payment required",
	}
	challenge.Resource.URL = cfg.PublicOrigin + c.Request.URL.RequestURI()
	challenge.Resource.Description = "PaymentRequired router inference (nonstreaming only)"
	if cfg.PublicOrigin != "" {
		challenge.Extensions = gin.H{"pr-bound-nonce": gin.H{"version": 1, "required": false, "saltHeader": "X-PR-Salt", "prefix": "pr-v1"}}
	}
	challenge.Resource.MimeType = "application/json"
	challenge.Accepts = append(challenge.Accepts, struct {
		Scheme            string            `json:"scheme"`
		Network           string            `json:"network"`
		Amount            string            `json:"amount"`
		Asset             string            `json:"asset"`
		PayTo             string            `json:"payTo"`
		MaxTimeoutSeconds int               `json:"maxTimeoutSeconds"`
		Extra             map[string]string `json:"extra"`
	}{
		Scheme: "exact", Network: BaseNetwork, Amount: amount, Asset: BaseUSDCAsset,
		PayTo: strings.TrimSpace(cfg.X402PayTo), MaxTimeoutSeconds: maxTimeout,
		Extra: map[string]string{"name": "USD Coin", "version": "2"},
	})
	encoded, _ := json.Marshal(challenge)
	c.Header(PaymentRequiredHeader, base64.StdEncoding.EncodeToString(encoded))
	c.Header("Cache-Control", "no-store")
	if cfg.L402Enabled {
		c.Header("WWW-Authenticate", `L402 realm="nuri-router"`)
	}
}
