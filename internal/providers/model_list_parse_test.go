package providers_test

import (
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
