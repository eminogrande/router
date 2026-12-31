package providers_test

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"weave-os/router/internal/providers"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseModelIDs_AcceptsGatewayShapes(t *testing.T) {
	for name, body := range map[string]string{
		"openai list":  `{"object":"list","data":[{"id":"b"},{"id":"a"},{"id":"b"},{"id":""}]}`,
		"string array": `{"models":["b","a","b",""]}`,
		"object array": `{"models":[{"name":"b"},{"name":"a"},{"name":"b"}]}`,
		"model keyed":  `{"models":[{"model":"b"},{"model":"a"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			ids, err := providers.ParseModelIDs([]byte(body))
			require.NoError(t, err)
			assert.Equal(t, []string{"a", "b"}, ids)
		})
	}
}

func TestParseModelIDs_RejectsUnknownShape(t *testing.T) {
	_, err := providers.ParseModelIDs([]byte(`{"error":"nope"}`))
	assert.ErrorIs(t, err, providers.ErrUnknownModelListShape)
}

func TestModelListStatusError_DoesNotExposeUpstreamExplanation(t *testing.T) {
	err := providers.NewModelListStatusError(400)
	require.EqualError(t, err, "model listing failed with status 400 (upstream_status)")
	assert.NotContains(t, err.Error(), "invalid token type")

	var statusErr *providers.ModelListHTTPStatusError
	require.ErrorAs(t, err, &statusErr)
	assert.Equal(t, 400, statusErr.Status)
	assert.Equal(t, providers.ModelListFailureUpstreamStatus, statusErr.Category)
}

func TestParseModelEntries_PublishesAdvertisedPrice(t *testing.T) {
	body := `{"data":[
		{"id":"b","pricing":{"prompt":"0.0000005","completion":"0.0000025"}},
		{"id":"a"},
		{"id":"c","pricing":{"prompt":"nope","completion":"0.0000025"}},
		{"id":"d","pricing":{"prompt":"-0.000001","completion":"0.0000025"}},
		{"id":"e","pricing":{"prompt":"0.0000001"}}
	]}`

	entries, err := providers.ParseModelEntries([]byte(body))
	require.NoError(t, err)
	require.Len(t, entries, 5)

	assert.Equal(t, "a", entries[0].ID)
	assert.False(t, entries[0].Priced)

	assert.Equal(t, "b", entries[1].ID)
	assert.True(t, entries[1].Priced)
	assert.InDelta(t, 0.5, entries[1].InputUSDPer1M, 1e-9)
	assert.InDelta(t, 2.5, entries[1].OutputUSDPer1M, 1e-9)

	for _, entry := range entries[2:] {
		assert.False(t, entry.Priced, entry.ID)
		assert.Zero(t, entry.InputUSDPer1M, entry.ID)
		assert.Zero(t, entry.OutputUSDPer1M, entry.ID)
	}
}

func TestParseModelEntries_DeduplicatesAndSorts(t *testing.T) {
	entries, err := providers.ParseModelEntries([]byte(`{"models":["b","a","b",""]}`))
	require.NoError(t, err)
	require.Len(t, entries, 2)
	assert.Equal(t, "a", entries[0].ID)
	assert.Equal(t, "b", entries[1].ID)
}

func TestParseModelIDs_StaysConsistentWithEntryIDs(t *testing.T) {
	body := []byte(`{"data":[{"id":"b","pricing":{"prompt":"0.000001","completion":"0.000002"}},{"id":"a"}]}`)
	ids, err := providers.ParseModelIDs(body)
	require.NoError(t, err)
	entries, err := providers.ParseModelEntries(body)
	require.NoError(t, err)
	require.Len(t, entries, len(ids))
	for index, entry := range entries {
		assert.Equal(t, ids[index], entry.ID)
	}
}

// countedReader records bytes consumed so a cap is asserted in bytes, not in
// Read call count, which depends on the buffer sizes ReadAll chooses.
type countingReader struct {
	data     []byte
	consumed int
}

func (r *countingReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	r.consumed += n
	return n, nil
}

func TestNewModelListStatusErrorFromReader_KeepsOnlyAllowlistedMachineCode(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		want   string
	}{
		"gateway envelope code":              {403, `{"success":false,"error":{"code":"NO_ACTIVE_PACKAGE","message":"customer text must not leak","details":{"payg_excluded":true}}}`, "no_active_package"},
		"anthropic style type and code":      {401, `{"type":"error","error":{"type":"authentication_error","code":"INVALID_API_KEY","message":"sk-secret-value"}}`, "invalid_api_key"},
		"nested details code":                {403, `{"error":{"message":"x","details":{"error_code":"INSUFFICIENT_WALLET_BALANCE"}}}`, "insufficient_wallet_balance"},
		"unknown code falls through to type": {403, `{"error":{"code":"acct-48151623","type":"permission_error"}}`, "permission_error"},
		"primary code wins over details":     {403, `{"error":{"code":"FORBIDDEN","details":{"error_code":"INSUFFICIENT_WALLET_BALANCE"}}}`, "forbidden"},
		"lowercase upstream code":            {403, `{"error":{"code":"model_not_included"}}`, "model_not_included"},
		"unknown code is dropped":            {403, `{"error":{"code":"acct-48151623-ORG-7f3a","message":"private"}}`, ""},
		"message only is dropped":            {403, `{"error":{"message":"NO_ACTIVE_PACKAGE in prose"}}`, ""},
		"plain text body is dropped":         {403, `Forbidden: key sk-live-abcdef for a customer`, ""},
		"empty body":                         {403, ``, ""},
		"not json":                           {500, `<html>502 Bad Gateway</html>`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			err := providers.NewModelListStatusErrorFromReader(tc.status, strings.NewReader(tc.body))
			require.EqualError(t, err, fmt.Sprintf("model listing failed with status %d (upstream_status)", tc.status))
			assert.NotContains(t, err.Error(), "customer")
			assert.NotContains(t, err.Error(), "sk-")
			var statusErr *providers.ModelListHTTPStatusError
			require.ErrorAs(t, err, &statusErr)
			assert.Equal(t, tc.status, statusErr.Status)
			assert.Equal(t, providers.ModelListFailureUpstreamStatus, statusErr.Category)
			assert.Equal(t, tc.want, statusErr.UpstreamCode)
		})
	}
}

func TestNewModelListStatusErrorFromReader_CapsTheReadAndDiscardsTheBody(t *testing.T) {
	beyond := `{"error":{"code":"NO_ACTIVE_PACKAGE"}}`
	// Whitespace padding keeps the whole body valid JSON, so an unbounded read
	// would find the code past the cap and this test would fail.
	reader := &countingReader{data: []byte(strings.Repeat(" ", providers.MaxModelListErrorBytes) + beyond)}

	err := providers.NewModelListStatusErrorFromReader(http.StatusForbidden, reader)

	var statusErr *providers.ModelListHTTPStatusError
	require.ErrorAs(t, err, &statusErr)
	assert.Empty(t, statusErr.UpstreamCode, "a code past the cap is not read")
	assert.Equal(t, providers.MaxModelListErrorBytes, reader.consumed, "exactly the cap is consumed")
	assert.Equal(t, beyond, string(reader.data), "only the suffix past the cap stays unread")
	assert.NotContains(t, err.Error(), "NO_ACTIVE_PACKAGE")

	allowed := `{"error":{"code":"API_KEY_REQUIRED"}}`
	atCap := strings.Repeat(" ", providers.MaxModelListErrorBytes-len(allowed)) + allowed
	err = providers.NewModelListStatusErrorFromReader(http.StatusUnauthorized, strings.NewReader(atCap))
	require.ErrorAs(t, err, &statusErr)
	assert.Equal(t, "api_key_required", statusErr.UpstreamCode, "a code ending at the cap is read")
}

func TestModelListUpstreamCode_IsLowercaseAndBounded(t *testing.T) {
	for _, raw := range []string{"FORBIDDEN", "Turnstile_Required", "api_key_not_found"} {
		assert.Equal(t, strings.ToLower(raw), providers.ModelListUpstreamCode(strings.NewReader(`{"error":{"code":"`+raw+`"}}`)))
	}
	assert.Empty(t, providers.ModelListUpstreamCode(strings.NewReader(`{"error":{"code":"`+strings.Repeat("A", 200)+`"}}`)))
}
