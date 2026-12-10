package paymentedge

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"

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
}

func Middleware(cfg Config) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !cfg.Enabled || !protectedPath(c.Request.URL.Path) {
			c.Next()
			return
		}

		c.Request.Header.Del(PaymentRailHeader)
		if hasRouterAuth(c) {
			c.Next()
			return
		}

		for _, payment := range paymentsFromRequest(c.Request) {
			if cfg.Verifier == nil || cfg.Verifier.VerifyPayment(c.Request.Context(), payment) != nil {
				continue
			}
			c.Request.Header.Set(PaymentRailHeader, payment.Rail)
			c.Header(PaymentRailHeader, payment.Rail)
			c.Next()
			return
		}

		writePaymentRequired(c, cfg)
	}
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
	if credential == "" || strings.ContainsAny(credential, " \t\r\n") {
		return false
	}
	for _, prefix := range []string{"rk_", "nuri_sk_"} {
		if strings.HasPrefix(credential, prefix) && len(credential) > len(prefix) {
			return true
		}
	}
	return false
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
