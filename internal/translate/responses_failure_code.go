package translate

func (t *ResponsesWriter) SetUpstreamFailure(code, message string, retryAfterSeconds int) {
	if t.failureCode == "" && code != "" {
		t.failureCode, t.failureMessage = code, message
		t.failureRetryAfter = retryAfterSeconds
	}
}

func (t *ResponsesWriter) SetUpstreamFailureMessage(message string) {
	if t.failureCode == "" && message != "" {
		t.failureCode, t.failureMessage = "upstream_error", message
	}
}
