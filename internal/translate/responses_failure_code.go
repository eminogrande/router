package translate

func (t *ResponsesWriter) SetUpstreamFailure(code, message string) {
	if t.failureCode == "" && code != "" {
		t.failureCode, t.failureMessage = code, message
	}
}
