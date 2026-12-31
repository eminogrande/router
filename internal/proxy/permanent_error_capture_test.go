package proxy_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	"google.golang.org/protobuf/proto"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/observability/otel"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/anthropic"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/hmm"
	"weave-os/router/internal/telemetry/capture"
)

// permanentErrorMarker is a benign, synthetic marker standing in for customer
// text an upstream provider might echo back inside an error message.
const permanentErrorMarker = "synthetic-upstream-echo-marker"

// permanentErrorSecret is a synthetic credential-shaped token in the same
// upstream body, standing in for a credential a provider message can echo.
const permanentErrorSecret = "sk-live-abcdef1234567890"

const permanentErrorUpstreamBody = `{"error":{"type":"invalid_request_error","message":"Invalid value at 'messages[0].content': ` +
	permanentErrorMarker + ` for key ` + permanentErrorSecret + `","code":"context_length_exceeded"}}`

type permanentErrorLogRecord struct {
	name  string
	attrs map[string]string
}

type permanentErrorCollector struct {
	mu      sync.Mutex
	records []permanentErrorLogRecord
}

func (c *permanentErrorCollector) all() []permanentErrorLogRecord {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]permanentErrorLogRecord(nil), c.records...)
}

func (c *permanentErrorCollector) named(t *testing.T, name string) permanentErrorLogRecord {
	t.Helper()
	for _, record := range c.all() {
		if record.name == name {
			return record
		}
	}
	t.Fatalf("no %q log record was emitted", name)
	return permanentErrorLogRecord{}
}

func permanentErrorAttrValue(value *commonv1.AnyValue) string {
	switch typed := value.GetValue().(type) {
	case *commonv1.AnyValue_StringValue:
		return typed.StringValue
	case *commonv1.AnyValue_IntValue:
		return fmt.Sprint(typed.IntValue)
	case *commonv1.AnyValue_BoolValue:
		return fmt.Sprint(typed.BoolValue)
	case *commonv1.AnyValue_DoubleValue:
		return fmt.Sprint(typed.DoubleValue)
	default:
		return ""
	}
}

func startPermanentErrorCollector(t *testing.T) (*permanentErrorCollector, *otel.Emitter) {
	t.Helper()
	collector := &permanentErrorCollector{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.HasSuffix(r.URL.Path, "/v1/logs") {
			var exported collogspb.ExportLogsServiceRequest
			assert.NoError(t, proto.Unmarshal(body, &exported))
			collector.mu.Lock()
			for _, resource := range exported.ResourceLogs {
				for _, scope := range resource.ScopeLogs {
					for _, record := range scope.LogRecords {
						attrs := map[string]string{}
						for _, attribute := range record.Attributes {
							attrs[attribute.Key] = permanentErrorAttrValue(attribute.Value)
						}
						collector.records = append(collector.records, permanentErrorLogRecord{
							name:  record.GetBody().GetStringValue(),
							attrs: attrs,
						})
					}
				}
			}
			collector.mu.Unlock()
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	emitter, err := otel.NewEmitter(otel.EmitterConfig{
		Endpoint: server.URL, ServiceName: "test", Workers: 1,
		QueueSize: 100, BatchSize: 1, FlushInterval: time.Millisecond,
	})
	require.NoError(t, err)
	return collector, emitter
}

// servePermanentErrorTurn runs one synthetic turn against an upstream that
// answers 400 with a body carrying a benign marker, and returns the collected
// telemetry records plus the error the caller receives.
func servePermanentErrorTurn(t *testing.T, mode capture.Mode) (*permanentErrorCollector, error) {
	t.Helper()
	collector, emitter := startPermanentErrorCollector(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(permanentErrorUpstreamBody))
	}))
	defer upstream.Close()

	svc := proxy.WithDeps(proxy.WithStrategyPorts(proxy.NewService(
		&fakeRouter{decision: router.Decision{Provider: providers.ProviderAnthropic, Model: "claude-haiku-4-5", Reason: "test"}},
		dispatch.NewClients(map[string]providers.Client{
			providers.ProviderAnthropic: anthropic.NewClient("test-anthropic-key", upstream.URL),
		}),
		emitter, nil, false, providers.ProviderAnthropic, "claude-haiku-4-5", nil), hmm.ServingPorts()),
		proxy.Deps{Telemetry: proxy.TelemetryDeps{Clock: time.Now, ContentCapture: mode}}).
		WithDeploymentKeyedProviders(map[string]struct{}{providers.ProviderAnthropic: {}}).
		WithRetrySleep(noRetrySleep)

	ctx := authedCtx("11111111-1111-1111-1111-111111111111")
	body := `{"model":"claude-haiku-4-5","max_tokens":64,"messages":[{"role":"user","content":"hello"}]}`
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", strings.NewReader(body))
	recorder := httptest.NewRecorder()

	proxyErr := svc.ProxyMessages(ctx, []byte(body), recorder, request)
	require.NoError(t, emitter.Shutdown(ctx))
	return collector, proxyErr
}

// TestPermanentErrorSinkKeepsTheUpstreamBodyOutOfTelemetryWithCaptureOff is
// the synthetic regression for #507: an upstream 4xx whose body carries
// provider free text must not put that text into the router.permanent_error
// telemetry sink while content capture is off.
func TestPermanentErrorSinkKeepsTheUpstreamBodyOutOfTelemetryWithCaptureOff(t *testing.T) {
	collector, proxyErr := servePermanentErrorTurn(t, capture.Off)

	record := collector.named(t, "router.permanent_error")
	assert.Equal(t, "400", record.attrs["upstream.status_code"])
	assert.Equal(t, "invalid_request", record.attrs["upstream.error_class"])
	assert.Equal(t, "invalid_request_error", record.attrs["upstream.error_type"])
	assert.Equal(t, "json", record.attrs["upstream.error_body_format"])
	assert.NotEmpty(t, record.attrs["upstream.error_body_bytes"])
	assert.NotContains(t, record.attrs, "upstream.error_response")
	assert.NotContains(t, record.attrs, "upstream.error_response_truncated")
	for key, value := range record.attrs {
		assert.NotContains(t, value, permanentErrorMarker, key)
		assert.NotContains(t, value, permanentErrorSecret, key)
	}

	// The caller still receives the upstream error body: the fix must not
	// change what a client sees.
	require.Error(t, proxyErr)
	var upstreamErr *providers.UpstreamErrorResponse
	require.ErrorAs(t, proxyErr, &upstreamErr, "the turn must still fail with the upstream error")
	assert.Equal(t, http.StatusBadRequest, upstreamErr.Status)
	assert.Contains(t, string(upstreamErr.Body), permanentErrorMarker)
}
