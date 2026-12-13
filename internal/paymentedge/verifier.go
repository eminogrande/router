package paymentedge

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"regexp"
	"strings"
	"time"
)

const (
	PaymentResponseHeader   = "PAYMENT-RESPONSE"
	DefaultFacilitatorURL   = "https://facilitator.payai.network"
	maxFacilitatorBodyBytes = 1 << 20
)

var (
	ErrInvalidPayment  = errors.New("invalid payment")
	paymentHashPattern = regexp.MustCompile(`(?i)(?:payment_hash[=:])?([0-9a-f]{64})`)
)

type PayAIConfig struct {
	PayTo              string
	MinAmountAtomic    string
	FacilitatorURL     string
	HTTPClient         *http.Client
	L402MacaroonSecret []byte
}

type PayAIVerifier struct {
	payTo          string
	minAmount      *big.Int
	facilitatorURL string
	httpClient     *http.Client
	l402Secret     []byte
}

func NewPayAIVerifier(cfg PayAIConfig) (*PayAIVerifier, error) {
	payTo := strings.TrimSpace(cfg.PayTo)
	if payTo == "" {
		return nil, errors.New("x402 payTo is required")
	}
	amount := strings.TrimSpace(cfg.MinAmountAtomic)
	if amount == "" {
		amount = DefaultX402Amount
	}
	minAmount, ok := parseAtomicAmount(amount)
	if !ok || minAmount.Sign() <= 0 {
		return nil, errors.New("x402 minimum amount must be a positive integer")
	}
	facilitatorURL := strings.TrimRight(strings.TrimSpace(cfg.FacilitatorURL), "/")
	if facilitatorURL == "" {
		facilitatorURL = DefaultFacilitatorURL
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{
			Timeout: 10 * time.Second,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	return &PayAIVerifier{
		payTo: payTo, minAmount: minAmount, facilitatorURL: facilitatorURL,
		httpClient: client, l402Secret: append([]byte(nil), cfg.L402MacaroonSecret...),
	}, nil
}

func (v *PayAIVerifier) VerifyPayment(ctx context.Context, payment Payment) error {
	_, err := v.VerifyPaymentWithReceipt(ctx, payment)
	return err
}

func (v *PayAIVerifier) VerifyPaymentWithReceipt(ctx context.Context, payment Payment) (string, error) {
	switch payment.Rail {
	case RailX402:
		return v.verifyX402(ctx, payment.Credential)
	case RailL402:
		return "", v.verifyL402(payment.Credential)
	default:
		return "", ErrInvalidPayment
	}
}

type x402PaymentPayload struct {
	X402Version int              `json:"x402Version"`
	Accepted    x402Requirements `json:"accepted"`
	Payload     x402ExactPayload `json:"payload"`
}

type x402Requirements struct {
	Scheme            string            `json:"scheme"`
	Network           string            `json:"network"`
	Amount            string            `json:"amount"`
	Asset             string            `json:"asset"`
	PayTo             string            `json:"payTo"`
	MaxTimeoutSeconds int               `json:"maxTimeoutSeconds"`
	Extra             map[string]string `json:"extra,omitempty"`
}

type x402ExactPayload struct {
	Signature     string            `json:"signature"`
	Authorization x402Authorization `json:"authorization"`
}

type x402Authorization struct {
	From        string `json:"from"`
	To          string `json:"to"`
	Value       string `json:"value"`
	ValidAfter  string `json:"validAfter"`
	ValidBefore string `json:"validBefore"`
	Nonce       string `json:"nonce"`
}

type facilitatorRequest struct {
	X402Version         int              `json:"x402Version"`
	PaymentPayload      json.RawMessage  `json:"paymentPayload"`
	PaymentRequirements x402Requirements `json:"paymentRequirements"`
}

type facilitatorVerifyResponse struct {
	IsValid       bool   `json:"isValid"`
	InvalidReason string `json:"invalidReason,omitempty"`
	Payer         string `json:"payer,omitempty"`
}

type facilitatorSettleResponse struct {
	Success     bool   `json:"success"`
	ErrorReason string `json:"errorReason,omitempty"`
	Payer       string `json:"payer,omitempty"`
	Transaction string `json:"transaction"`
	Network     string `json:"network"`
}

func (v *PayAIVerifier) parseExact(credential string) (facilitatorRequest, x402Authorization, error) {
	raw, err := base64.StdEncoding.Strict().DecodeString(strings.TrimSpace(credential))
	var payload x402PaymentPayload
	if err != nil || decodeOneJSON(bytes.NewReader(raw), &payload) != nil {
		return facilitatorRequest{}, x402Authorization{}, ErrInvalidPayment
	}
	if payload.X402Version != 2 || payload.Accepted.Scheme != "exact" ||
		payload.Accepted.Network != BaseNetwork ||
		!strings.EqualFold(payload.Accepted.Asset, BaseUSDCAsset) ||
		!strings.EqualFold(payload.Accepted.PayTo, v.payTo) ||
		payload.Accepted.Extra["name"] != "USD Coin" || payload.Accepted.Extra["version"] != "2" {
		return facilitatorRequest{}, x402Authorization{}, ErrInvalidPayment
	}
	auth := payload.Payload.Authorization
	if payload.Payload.Signature == "" || auth.From == "" || auth.Nonce == "" ||
		auth.ValidAfter == "" || auth.ValidBefore == "" || !strings.EqualFold(auth.To, v.payTo) ||
		payload.Accepted.Amount != v.minAmount.String() || auth.Value != payload.Accepted.Amount {
		return facilitatorRequest{}, x402Authorization{}, ErrInvalidPayment
	}
	return facilitatorRequest{X402Version: 2, PaymentPayload: raw, PaymentRequirements: payload.Accepted}, auth, nil
}

func (v *PayAIVerifier) verifyExact(ctx context.Context, req facilitatorRequest) (string, error) {
	body, err := v.callFacilitator(ctx, "/verify", req)
	if err != nil {
		return "", err
	}
	var verification facilitatorVerifyResponse
	if decodeOneJSON(bytes.NewReader(body), &verification) != nil || !verification.IsValid {
		return "", ErrInvalidPayment
	}
	return verification.Payer, nil
}

// Kept for standalone verifier clients. HTTP admission uses the durable journal.
func (v *PayAIVerifier) verifyX402(ctx context.Context, credential string) (string, error) {
	req, auth, err := v.parseExact(credential)
	if err != nil {
		return "", err
	}
	payer, err := v.verifyExact(ctx, req)
	if err != nil || (payer != "" && !strings.EqualFold(payer, auth.From)) {
		return "", ErrInvalidPayment
	}
	return v.settleExact(ctx, req, auth.From)
}

func (v *PayAIVerifier) settleExact(ctx context.Context, requestBody facilitatorRequest, payer string) (string, error) {
	settleBody, err := v.callFacilitator(ctx, "/settle", requestBody)
	if err != nil {
		return "", err
	}
	var settlement facilitatorSettleResponse
	if err := decodeOneJSON(bytes.NewReader(settleBody), &settlement); err != nil ||
		!settlement.Success || !strings.HasPrefix(settlement.Transaction, "0x") || settlement.Network != BaseNetwork ||
		(settlement.Payer != "" && !strings.EqualFold(settlement.Payer, payer)) {
		return "", ErrInvalidPayment
	}
	tx, err := hex.DecodeString(settlement.Transaction[2:])
	if err != nil || len(tx) != 32 || bytes.Equal(tx, make([]byte, 32)) {
		return "", ErrInvalidPayment
	}
	// The verified authorization already binds the payer, even if a facilitator omits it.
	if settlement.Payer == "" {
		settlement.Payer = payer
	}
	receipt, err := json.Marshal(settlement)
	if err != nil {
		return "", ErrInvalidPayment
	}
	return base64.StdEncoding.EncodeToString(receipt), nil
}

func (v *PayAIVerifier) callFacilitator(ctx context.Context, path string, body any) ([]byte, error) {
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, ErrInvalidPayment
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, v.facilitatorURL+path, bytes.NewReader(encoded))
	if err != nil {
		return nil, ErrInvalidPayment
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := v.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("facilitator unavailable: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	responseBody, err := io.ReadAll(io.LimitReader(resp.Body, maxFacilitatorBodyBytes+1))
	if err != nil || len(responseBody) > maxFacilitatorBodyBytes || resp.StatusCode != http.StatusOK {
		return nil, ErrInvalidPayment
	}
	return responseBody, nil
}

func parseAtomicAmount(raw string) (*big.Int, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, false
	}
	for _, r := range raw {
		if r < '0' || r > '9' {
			return nil, false
		}
	}
	amount, ok := new(big.Int).SetString(raw, 10)
	return amount, ok
}

func decodeOneJSON(reader io.Reader, target any) error {
	decoder := json.NewDecoder(reader)
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("multiple JSON values")
		}
		return err
	}
	return nil
}

func (v *PayAIVerifier) verifyL402(credential string) error {
	if len(v.l402Secret) == 0 {
		return ErrInvalidPayment
	}
	encodedMacaroon, encodedPreimage, ok := strings.Cut(strings.TrimSpace(credential), ":")
	if !ok || encodedMacaroon == "" || strings.Contains(encodedPreimage, ":") {
		return ErrInvalidPayment
	}
	macaroonBytes, err := decodeBase64(strings.TrimSpace(encodedMacaroon))
	if err != nil {
		return ErrInvalidPayment
	}
	macaroon, err := parseMacaroon(macaroonBytes)
	if err != nil {
		return ErrInvalidPayment
	}
	matches := paymentHashPattern.FindSubmatch(macaroon.identifier)
	if len(matches) != 2 {
		return ErrInvalidPayment
	}
	paymentHash, err := hex.DecodeString(string(matches[1]))
	if err != nil {
		return ErrInvalidPayment
	}
	preimage, err := hex.DecodeString(strings.TrimSpace(encodedPreimage))
	if err != nil || len(preimage) != sha256.Size {
		return ErrInvalidPayment
	}
	actualHash := sha256.Sum256(preimage)
	if subtle.ConstantTimeCompare(actualHash[:], paymentHash) != 1 {
		return ErrInvalidPayment
	}

	signature := hmacSHA256(v.l402Secret, macaroon.identifier)
	for _, caveat := range macaroon.caveats {
		signature = hmacSHA256(signature, caveat)
	}
	if subtle.ConstantTimeCompare(signature, macaroon.signature) != 1 {
		return ErrInvalidPayment
	}
	return nil
}

type parsedMacaroon struct {
	identifier []byte
	caveats    [][]byte
	signature  []byte
}

func parseMacaroon(raw []byte) (parsedMacaroon, error) {
	var result parsedMacaroon
	for len(raw) > 0 {
		if len(raw) == 4 && string(raw) == "0000" {
			if result.identifier == nil || result.signature == nil {
				return parsedMacaroon{}, ErrInvalidPayment
			}
			return result, nil
		}
		key, value, rest, err := nextMacaroonPacket(raw)
		if err != nil {
			return parsedMacaroon{}, err
		}
		raw = rest
		if err := result.addPacket(key, value); err != nil {
			return parsedMacaroon{}, err
		}
	}
	return parsedMacaroon{}, ErrInvalidPayment
}

func nextMacaroonPacket(raw []byte) (key, value, rest []byte, err error) {
	if len(raw) < 6 {
		return nil, nil, nil, ErrInvalidPayment
	}
	var packetLength int
	if _, err := fmt.Sscanf(string(raw[:4]), "%04x", &packetLength); err != nil || packetLength < 6 || packetLength > len(raw) {
		return nil, nil, nil, ErrInvalidPayment
	}
	packet := raw[4:packetLength]
	if packet[len(packet)-1] != '\n' {
		return nil, nil, nil, ErrInvalidPayment
	}
	key, value, ok := bytes.Cut(packet[:len(packet)-1], []byte{' '})
	if !ok {
		return nil, nil, nil, ErrInvalidPayment
	}
	return key, value, raw[packetLength:], nil
}

func (m *parsedMacaroon) addPacket(key, value []byte) error {
	switch string(key) {
	case "identifier":
		if m.identifier != nil {
			return ErrInvalidPayment
		}
		m.identifier = append([]byte(nil), value...)
	case "cid":
		m.caveats = append(m.caveats, append([]byte(nil), value...))
	case "vid":
		return ErrInvalidPayment
	case "signature":
		decoded, err := hex.DecodeString(string(value))
		if err != nil || len(decoded) != sha256.Size || m.signature != nil {
			return ErrInvalidPayment
		}
		m.signature = decoded
	case "location", "cl":
	default:
		return ErrInvalidPayment
	}
	return nil
}

func hmacSHA256(key, value []byte) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(value)
	return mac.Sum(nil)
}

func decodeBase64(value string) ([]byte, error) {
	for _, encoding := range []*base64.Encoding{
		base64.StdEncoding.Strict(), base64.RawStdEncoding.Strict(),
		base64.URLEncoding.Strict(), base64.RawURLEncoding.Strict(),
	} {
		decoded, err := encoding.DecodeString(value)
		if err == nil {
			return decoded, nil
		}
	}
	return nil, ErrInvalidPayment
}
