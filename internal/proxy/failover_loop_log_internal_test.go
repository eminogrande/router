package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/observability"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/policy"
)

func stopLineOf(t *testing.T, logs *bytes.Buffer) map[string]any {
	t.Helper()
	for line := range strings.SplitSeq(strings.TrimSpace(logs.String()), "\n") {
		decoder := json.NewDecoder(strings.NewReader(line))
		decoder.UseNumber()
		var record map[string]any
		if err := decoder.Decode(&record); err != nil {
			t.Fatalf("log line is not JSON: %q", line)
		}
		if record["msg"] == "Failover loop stopped" {
			return record
		}
	}
	t.Fatalf("no failover loop stop line in %q", logs.String())
	return nil
}

func loopChain(t *testing.T, logs *bytes.Buffer, primaryErr error, siblings ...router.Decision) *dispatch.RescueChain {
	t.Helper()
	svc := &fakeRescueServices{}
	c := newSiblingRescueChain(t.Context(), svc, primaryErr, siblings...)
	c.Log = slog.New(slog.NewJSONHandler(logs, nil))
	return c
}

func TestFailoverLoopStopLineCountsRoutesAndReason(t *testing.T) {
	first := router.Decision{Model: "first-sibling", Provider: providers.ProviderAnthropic}
	second := router.Decision{Model: "second-sibling", Provider: providers.ProviderGoogle}
	third := router.Decision{Model: "third-sibling", Provider: providers.ProviderOpenAI}
	upstream := func() error { return &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable} }

	for _, tc := range []struct {
		name       string
		primaryErr error
		dispatch   func(c *dispatch.RescueChain) func(context.Context, dispatch.FailoverInputs) (int, error)
		want       map[string]any
	}{
		{
			name:       "every route tried and failed",
			primaryErr: upstream(),
			dispatch: func(*dispatch.RescueChain) func(context.Context, dispatch.FailoverInputs) (int, error) {
				return func(context.Context, dispatch.FailoverInputs) (int, error) { return 0, upstream() }
			},
			want: map[string]any{"routes_tried": json.Number("3"), "routes_left": json.Number("0"), "reason": "no_route_left"},
		},
		{
			name:       "a route served the turn",
			primaryErr: upstream(),
			dispatch: func(*dispatch.RescueChain) func(context.Context, dispatch.FailoverInputs) (int, error) {
				return func(_ context.Context, in dispatch.FailoverInputs) (int, error) {
					if in.InitialDecision.Model == "second-sibling" {
						return 0, nil
					}
					return 0, upstream()
				}
			},
			want: map[string]any{"routes_tried": json.Number("2"), "routes_left": json.Number("1"), "reason": "answer_already_sent"},
		},
		{
			name:       "output already committed on the wire",
			primaryErr: upstream(),
			dispatch: func(c *dispatch.RescueChain) func(context.Context, dispatch.FailoverInputs) (int, error) {
				return func(context.Context, dispatch.FailoverInputs) (int, error) {
					c.PreludeBuf.Seal()
					if _, err := c.PreludeBuf.Write([]byte(`{"choices":[]}`)); err != nil {
						return 0, err
					}
					return 0, upstream()
				}
			},
			want: map[string]any{"routes_tried": json.Number("1"), "routes_left": json.Number("2"), "reason": "answer_already_sent"},
		},
		{
			name:       "the router refused to continue",
			primaryErr: policy.ErrContextWindowExceeded,
			dispatch: func(*dispatch.RescueChain) func(context.Context, dispatch.FailoverInputs) (int, error) {
				return func(context.Context, dispatch.FailoverInputs) (int, error) { return 0, upstream() }
			},
			want: map[string]any{"routes_tried": json.Number("0"), "routes_left": json.Number("3"), "reason": "non_retryable_rejection"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := &bytes.Buffer{}
			c := loopChain(t, logs, tc.primaryErr, first, second, third)
			c.CrossBindingRejected = true
			c.Dispatch = tc.dispatch(c)

			c.SiblingRescue(context.Background())

			stop := stopLineOf(t, logs)
			for field, want := range tc.want {
				if stop[field] != want {
					t.Fatalf("stop line %s = %v, want %v (%v)", field, stop[field], want, stop)
				}
			}
		})
	}
}

func TestAttemptMessageIsOneBoundedLine(t *testing.T) {
	long := strings.Repeat("x", 500)
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{name: "served", err: nil, want: ""},
		{name: "upstream", err: &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}, want: "upstream returned status 503 (buffered)"},
		{name: "newlines", err: errors.New("first\nsecond\tthird"), want: "first second third"},
		{name: "bounded", err: errors.New(long), want: strings.TrimSpace(observability.Preview(long, maxAttemptMessageBytes))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := sanitisedAttemptMessage(tc.err); got != tc.want {
				t.Fatalf("message = %q, want %q", got, tc.want)
			}
			if strings.ContainsAny(sanitisedAttemptMessage(tc.err), "\n\r\t") {
				t.Fatalf("message = %q, want a single line", sanitisedAttemptMessage(tc.err))
			}
		})
	}
}
