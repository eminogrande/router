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
	X402PayTo             string
	X402Amount            string
	X402MaxTimeoutSeconds int
	L402Enabled           bool
	Verifier              Verifier
	TokenStore            TokenStore
	Accounts              AccountStore
	InternalRouterKey     string
}

func Middleware(cfg Config) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !cfg.Enabled || !protectedPath(c.Request.URL.Path) {
			c.Next()
			return
		}

		c.Request.Header.Del(PaymentRailHeader)
		if token, presented := nuriTokenFromRequest(c.Request); presented {
			serveNuriToken(c, cfg, token)
			return
		}
		if hasRouterAuth(c) {
			c.Next()
			return
		}
		if serveVerifiedPayment(c, cfg) {
			return
		}

		writePaymentRequired(c, cfg)
	}
}

func serveNuriToken(c *gin.Context, cfg Config, token string) {
	if cfg.TokenStore == nil || token == "" {
		writeUnauthorized(c)
		return
	}
	tokenRecord, err := cfg.TokenStore.Authenticate(c.Request.Context(), token)
	if err != nil {
		if errors.Is(err, ErrInvalidToken) {
			writeUnauthorized(c)
		} else {
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "token_store_unavailable"})
		}
		return
	}
	injectInternalRouterKey(c.Request, token, cfg.InternalRouterKey)
	serveWithAccount(c, cfg, tokenAccountID(tokenRecord.ID), AccountKindToken, tokenRecord.Name)
}

func serveVerifiedPayment(c *gin.Context, cfg Config) bool {
	for _, payment := range paymentsFromRequest(c.Request) {
		if cfg.Verifier == nil || (payment.Rail == RailL402 && !cfg.L402Enabled) {
			continue
		}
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
		if id, kind, ok := payerAccount(payment); ok {
			serveWithAccount(c, cfg, id, kind, "")
		} else {
			c.Next()
		}
		return true
	}
	return false
}

func serveWithAccount(c *gin.Context, cfg Config, id, kind, displayName string) {
	if cfg.Accounts == nil {
		c.Next()
		return
	}
	capture := &usageWriter{ResponseWriter: c.Writer}
	c.Writer = capture
	c.Next()
	turn := capture.turn(capture.Status(), capture.Header())
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 3*time.Second)
	defer cancel()
	_ = cfg.Accounts.RecordTurn(ctx, id, kind, displayName, turn)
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

func writePaymentRequired(c *gin.Context, cfg Config) {
	amount := strings.TrimSpace(cfg.X402Amount)
	if amount == "" {
		amount = DefaultX402Amount
	}
	maxTimeout := cfg.X402MaxTimeoutSeconds
	if maxTimeout <= 0 {
		maxTimeout = 60
	}
	challenge := struct {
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
	challenge.Resource.URL = c.Request.URL.Path
	challenge.Resource.Description = "Nuri router inference"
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
	c.AbortWithStatusJSON(http.StatusPaymentRequired, gin.H{"error": "payment_required"})
}
