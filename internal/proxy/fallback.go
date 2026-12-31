package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"weave-os/router/internal/billing"
	"weave-os/router/internal/credentials"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/ingress"
	"weave-os/router/internal/jsonpath"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/routingpolicy"
	"weave-os/router/internal/sse"
	"weave-os/router/internal/translate"
)

type preludeBuffer = dispatch.PreludeBuffer

func newPreludeBuffer(w http.ResponseWriter) *preludeBuffer { return dispatch.NewPreludeBuffer(w) }

func committed(b *dispatch.PreludeBuffer) bool {
	if b == nil {
		return false
	}
	return b.Committed()
}

func (s *Service) shouldFailover(ctx context.Context) bool {
	if s.credentials.BYOKOnly {
		return false
	}
	keys := credentials.ExternalKeysFromContext(ctx)
	if creds := credentials.CredentialsFromContext(ctx); creds != nil && (creds.Source != requestcontext.SourceBYOK || len(keys) == 0) {
		return false
	}
	if len(keys) == 0 {
		return true
	}
	return len(credentials.GatewayProviders(keys)) == 0 && weaveCreditsCanFundFailover(ctx)
}

func weaveCreditsCanFundFailover(ctx context.Context) bool {
	return !billing.WeaveCreditsDeniedFromContext(ctx) && !credentials.PaidCapacityUnfunded(ctx) && !paidFallbackForbidden(ctx)
}

func (s *Service) resolveBindingsForDispatch(ctx context.Context, decision router.Decision) []catalog.ProviderBinding {
	if sponsor := requestcontext.ChatSponsor(ctx); sponsor != nil {
		if !sponsor.Allows(decision.Model, decision.Provider) || !modelPermittedByAllowlist(ctx, decision.Model) || !modelInRequestSubset(ctx, decision.Model) {
			return nil
		}
		binding, _ := catalog.BindingFor(decision.Model, decision.Provider)
		return workerIncludedBindings(ctx, decision.Model, []catalog.ProviderBinding{binding})
	}
	req := dispatch.BindingRequest{
		Decision:           decision,
		ImageCount:         requestcontext.RequestImageCountFromContext(ctx),
		UserForced:         routingpolicy.IsUserForcedReason(decision.Reason),
		ForceModel:         decision.UserForcedModel(),
		PreferredProvider:  preferredProviderForRequest(ctx),
		PlanProviders:      planProvidersForRequest(ctx, s, nil),
		WorkerIncludedOnly: workerIncludedOnly(ctx),
	}
	if s.shouldFailover(ctx) && s.credentials.KeyedProviders != nil {
		req.DeploymentKeyedProviders = s.credentials.KeyedProviders
		req.SubscriptionServes = credentials.ManagedSubscriptionCanServe(ctx, decision.Provider, decision.Model) && s.supportsSubscriptionTransport(decision.Provider)
		req.Excluded = s.excludedProvidersForRequest(ctx)
		req.CustomerKeyedProviders = credentials.UsableBYOKProviders(ctx)
	}
	req.Cooling = coolingEntitlementProviders(ctx, s, nil, nil, decision.Provider)
	bindings := dispatch.OrderedBindings(req)
	return bindings
}

func flushBufferedIfPresent(w http.ResponseWriter, err error) {
	flushUpstreamErrorRendered(w, err, nil)
}

func flushUpstreamErrorAsOpenAI(w http.ResponseWriter, err error) {
	flushUpstreamErrorRendered(w, err, translate.AnthropicErrorAsOpenAI)
}

func flushUpstreamErrorRendered(w http.ResponseWriter, err error, render func([]byte) []byte) {
	var unservable *CompactionUnservableError
	if errors.As(err, &unservable) {
		return
	}
	if errors.Is(err, dispatch.ErrAllCandidatesFailed) {
		cls := capacityOrBusyClass(err)
		body := fmt.Sprintf(`{"error":{"code":%d,"message":%q,"status":"UNAVAILABLE"}}`, http.StatusServiceUnavailable, cls.Message)
		if render != nil {
			body = fmt.Sprintf(`{"error":{"code":%q,"message":%q,"type":"api_error"}}`, openAIExhaustedCode(err), cls.Message)
		}
		w.Header().Set("Content-Type", "application/json")
		setCapacityRetryHeaders(w, cls)
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(body))
		return
	}
	var resp *providers.UpstreamErrorResponse
	if !errors.As(err, &resp) || isContextOverflow(err) {
		return
	}
	body := resp.Body
	if render != nil {
		body = render(body)
	}
	body = attributedErrorBody(body, err)
	rewritten := !bytes.Equal(body, resp.Body)
	copyReplayedErrorHeaders(w.Header(), resp.Headers, rewritten)
	if rewritten {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(resp.Status)
	_, _ = w.Write(body)
}

func copyReplayedErrorHeaders(dst, upstream http.Header, bodyRewritten bool) {
	for k, vs := range upstream {
		canon := http.CanonicalHeaderKey(k)
		if _, hop := providers.HopByHopHeaders[canon]; hop || canon == "Content-Length" {
			continue
		}
		if bodyRewritten && (canon == "Content-Encoding" || canon == "Content-Type") {
			continue
		}
		for _, v := range vs {
			dst.Add(k, v)
		}
	}
}

type sseErrorFrame struct {
	fallbackBody      string
	prefix            string
	translateUpstream func([]byte) []byte
	classifiedBody    func(ingress.DispatchErrorClass) []byte
}

var (
	anthropicSSEErrorFrame = sseErrorFrame{
		fallbackBody:      `{"type":"error","error":{"type":"api_error","message":""}}`,
		prefix:            "event: error\ndata: ",
		translateUpstream: translate.OpenAIToAnthropicError,
		classifiedBody:    anthropicErrorFrameBody,
	}
	openAISSEErrorFrame = sseErrorFrame{
		fallbackBody:      `{"error":{"message":"","type":"server_error","code":"upstream_error"}}`,
		prefix:            "data: ",
		translateUpstream: translate.AnthropicErrorAsOpenAI,
		classifiedBody:    openAIErrorFrameBody,
	}
)

func emitAnthropicSSEErrorEvent(sink http.ResponseWriter, err error) error {
	return emitSSEErrorEvent(sink, err, anthropicSSEErrorFrame)
}

func emitOpenAISSEErrorEvent(sink http.ResponseWriter, err error) error {
	return emitSSEErrorEvent(sink, err, openAISSEErrorFrame)
}

func emitAnthropicCommittedSSEErrorEvent(sink http.ResponseWriter, err error) error {
	return emitSSEErrorEventForCommittedOutcome(sink, err, anthropicSSEErrorFrame)
}

func emitOpenAICommittedSSEErrorEvent(sink http.ResponseWriter, err error) error {
	return emitSSEErrorEventForCommittedOutcome(sink, err, openAISSEErrorFrame)
}

func emitSSEErrorEvent(sink http.ResponseWriter, err error, frame sseErrorFrame) error {
	return emitSSEErrorEventWithOutcome(sink, err, frame, nil)
}

func emitSSEErrorEventForCommittedOutcome(sink http.ResponseWriter, err error, frame sseErrorFrame) error {
	if callerGone(err) {
		return emitSSEErrorEvent(sink, err, frame)
	}
	cls := committedOutcomeClass()
	return emitSSEErrorEventWithOutcome(sink, err, frame, &cls)
}

func emitSSEErrorEventWithOutcome(sink http.ResponseWriter, err error, frame sseErrorFrame, outcome *ingress.DispatchErrorClass) error {
	var resp *providers.UpstreamErrorResponse
	status := http.StatusBadGateway
	body, _ := jsonpath.SetBytes([]byte(frame.fallbackBody), "error.message", attributedStreamFailure(err))
	cls, classified := ClassifyDispatchError(err)
	keepBody := false
	switch {
	case errors.Is(err, dispatch.ErrAllCandidatesFailed):
		status = http.StatusServiceUnavailable
		body = frame.classifiedBody(capacityOrBusyClass(err))
		keepBody = true
	case classified && (cls.Kind == ingress.DispatchErrorContextWindowExceeded || cls.Kind == ingress.DispatchErrorCompactionUnservable):
		status = cls.Status
		body = frame.classifiedBody(cls)
		keepBody = true
	case errors.As(err, &resp):
		status = resp.Status
		candidate := attributedErrorBody(frame.translateUpstream(resp.Body), err)
		var singleLine bytes.Buffer
		if jsonpath.GetBytes(candidate, "error").IsObject() && json.Compact(&singleLine, candidate) == nil {
			body = singleLine.Bytes()
		}
	case classified:
		status = cls.Status
		body = frame.classifiedBody(cls)
	}
	if outcome != nil && !keepBody {
		body = frame.classifiedBody(*outcome)
	}
	_, _ = sink.Write([]byte(frame.prefix))
	_, _ = sse.WriteJSONChunk(sink, body)
	_, _ = sink.Write([]byte("\n\n"))
	if f, ok := sink.(http.Flusher); ok {
		f.Flush()
	}
	return &providers.UpstreamStatusError{Status: status, Cause: err}
}

func anthropicErrorFrameBody(cls ingress.DispatchErrorClass) []byte {
	fields := []string{"type", errorFrameType(cls), "message", cls.Message}
	if code := ingress.OpenAIErrorCode(cls.Kind); code != "" {
		fields = append(fields, "code", code)
	}
	return []byte(fmt.Sprintf(`{"type":"error","error":%s}`, classifiedErrorFields(cls, fields...)))
}

func openAIErrorFrameBody(cls ingress.DispatchErrorClass) []byte {
	code := ingress.OpenAIErrorCode(cls.Kind)
	if code == "" {
		code = "upstream_error"
	}
	fields := []string{"message", cls.Message, "type", errorFrameType(cls), "code", code}
	return []byte(fmt.Sprintf(`{"error":%s}`, classifiedErrorFields(cls, fields...)))
}

func classifiedErrorFields(cls ingress.DispatchErrorClass, kv ...string) string {
	body := make(map[string]any, len(kv)/2+1)
	if retryAfter := capacityFrameRetryAfter(cls); retryAfter != 0 {
		body["retry_after"] = retryAfter
	}
	for i := 0; i+1 < len(kv); i += 2 {
		body[kv[i]] = kv[i+1]
	}
	if cls.ContextOverflow != nil {
		body["context_overflow"] = cls.ContextOverflow
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return fmt.Sprintf("{%q:%q}", "message", cls.Message)
	}
	return string(encoded)
}

func errorFrameType(cls ingress.DispatchErrorClass) string {
	if cls.Kind.IsClientError() {
		return "invalid_request_error"
	}
	return "api_error"
}

func flushUpstreamErrorAsAnthropic(w http.ResponseWriter, err error) {
	var unservable *CompactionUnservableError
	if errors.As(err, &unservable) {
		return
	}
	if errors.Is(err, dispatch.ErrAllCandidatesFailed) {
		cls := capacityOrBusyClass(err)
		w.Header().Set("Content-Type", "application/json")
		setCapacityRetryHeaders(w, cls)
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = fmt.Fprintf(w, `%s`, anthropicErrorFrameBody(cls))
		return
	}
	var resp *providers.UpstreamErrorResponse
	if !errors.As(err, &resp) || isContextOverflow(err) {
		return
	}
	body := attributedErrorBody(translate.OpenAIToAnthropicError(resp.Body), err)
	copyReplayedErrorHeaders(w.Header(), resp.Headers, !bytes.Equal(body, resp.Body))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.Status)
	_, _ = w.Write(body)
}

func attemptIdxLabel(i int) string {
	return strconv.Itoa(i)
}
