package errorjournal

import (
	"context"
	"sync"
	"time"
)

const (
	ClassRateLimited        = "rate_limited"
	ClassAuthRejected       = "auth_rejected"
	ClassPaymentRequired    = "payment_required"
	ClassModelNotFound      = "model_not_found"
	ClassNotFound           = "not_found"
	ClassInvalidRequest     = "invalid_request"
	ClassCapabilityMismatch = "capability_mismatch"
	ClassUpstream4xx        = "upstream_4xx"
	ClassUpstream5xx        = "upstream_5xx"
	ClassServerError        = "server_error"
	ClassStreamCut          = "stream_cut"
	ClassStreamStalled      = "stream_stalled"
	ClassTimeout            = "timeout"
	ClassClientCanceled     = "client_canceled"
	ClassRoutingRefused     = "routing_refused"
	ClassFundingRefused     = "funding_refused"
	ClassRefusal            = "refusal"
	ClassInvalidToolArgs    = "invalid_tool_args"
	ClassEmptyAnswer        = "empty_answer"
	ClassOther              = "other"
)

type Event struct {
	Timestamp      time.Time `json:"timestamp"`
	RequestID      string    `json:"request_id"`
	SessionKey     string    `json:"session_key"`
	APIKeyID       string    `json:"api_key_id"`
	Ingress        string    `json:"ingress"`
	RequestedModel string    `json:"requested_model"`
	RoutedModel    string    `json:"routed_model"`
	Provider       string    `json:"provider"`
	ErrorClass     string    `json:"error_class"`
	FailureOwner   string    `json:"failure_owner"`
	UpstreamStatus int       `json:"upstream_status"`
	ClientSaw      bool      `json:"client_saw"`
	DurationMs     int64     `json:"duration_ms"`
	Message        string    `json:"message"`
}

type Writer interface {
	Record(context.Context, Event)
}

type Facts struct {
	SessionKey     string
	RequestedModel string
	RoutedModel    string
	Provider       string
	ErrorClass     string
	FailureOwner   string
	UpstreamStatus int
	DurationMs     int64
	Message        string
	Failed         bool
}

type Recorder struct {
	mu    sync.Mutex
	facts Facts
}

func (r *Recorder) Set(facts Facts) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.facts = facts
	r.mu.Unlock()
}

func (r *Recorder) Snapshot() Facts {
	if r == nil {
		return Facts{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.facts
}

type recorderContextKey struct{}

func WithRecorder(ctx context.Context, recorder *Recorder) context.Context {
	if recorder == nil {
		return ctx
	}
	return context.WithValue(ctx, recorderContextKey{}, recorder)
}

func RecorderFromContext(ctx context.Context) *Recorder {
	if ctx == nil {
		return nil
	}
	recorder, _ := ctx.Value(recorderContextKey{}).(*Recorder)
	return recorder
}
