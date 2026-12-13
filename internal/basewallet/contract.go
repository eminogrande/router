package basewallet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const signatureMagic = "0x1626ba7e"

var errUnavailable = errors.New("contract wallet verification unavailable")

type Verifier struct {
	url    string
	client *http.Client
}

func New(endpoint string, client *http.Client) *Verifier {
	restricted := *client
	restricted.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	return &Verifier{url: endpoint, client: &restricted}
}

func (v *Verifier) ValidSignature(ctx context.Context, address string, digest, signature []byte) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	chain, err := v.call(ctx, "eth_chainId", []any{})
	if err != nil || chain != "0x2105" {
		return false, errUnavailable
	}
	if len(digest) != 32 || len(signature) == 0 || len(signature) > 4096 {
		return false, nil
	}
	data := fmt.Sprintf("%s%x%064x%064x%x", signatureMagic, digest, 64, len(signature), signature)
	data += strings.Repeat("00", (32-len(signature)%32)%32)
	call := map[string]string{"to": address, "data": data, "gas": "0xf4240"}
	result, err := v.call(ctx, "eth_call", []any{call, "latest"})
	return result == signatureMagic+strings.Repeat("0", 56), err
}

func (v *Verifier) call(ctx context.Context, method string, params []any) (string, error) {
	data, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		return "", errUnavailable
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, v.url, bytes.NewReader(data))
	if err != nil {
		return "", errUnavailable
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := v.client.Do(req)
	if err != nil {
		return "", errUnavailable
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", errUnavailable
	}
	var reply struct {
		ID      int             `json:"id"`
		Version string          `json:"jsonrpc"`
		Error   json.RawMessage `json:"error"`
		Result  string          `json:"result"`
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4097))
	if err != nil || len(raw) > 4096 || json.Unmarshal(raw, &reply) != nil || reply.ID != 1 || reply.Version != "2.0" || reply.Error != nil || reply.Result == "" {
		return "", errUnavailable
	}
	return reply.Result, nil
}
