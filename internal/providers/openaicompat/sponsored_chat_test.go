package openaicompat

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
)

func TestFreeChatRequiresDirectMappedModel(t *testing.T) {
	const model = "deepseek/deepseek-v4.1-flash"
	calls := 0
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		raw, _ := io.ReadAll(r.Body)
		assert.JSONEq(t, `{"model":"deepseek-v4.1-flash-1017"}`, string(raw))
		w.WriteHeader(404)
		_, _ = w.Write([]byte(`{"error":{"message":"model not found","code":"model_not_found"}}`))
	}))
	defer up.Close()
	for _, id := range []string{"paid-model", "deepseek-v4.1-flash-1017"} {
		client := NewClientWithModelIDMap("synthetic", up.URL, map[string]string{model: id})
		ctx := requestcontext.WithChatSponsor(t.Context(), catalog.CodeFastSponsorModels())
		decision := router.Decision{Provider: providers.ProviderCodeFastUnlimitedOpenAI, Model: model}
		request := httptest.NewRequestWithContext(ctx, "POST", "/", nil)
		err := client.Proxy(ctx, decision, providers.PreparedRequest{Body: []byte(`{"model":"` + model + `"}`)}, httptest.NewRecorder(), request)
		require.Error(t, err)
	}
	require.Equal(t, 1, calls)
}
