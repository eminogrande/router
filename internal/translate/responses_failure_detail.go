package translate

func (t *ResponsesWriter) SetContextOverflowDetail(detail any) {
	t.failureDetail = detail
}

func (t *ResponsesWriter) failureErrorObject(code, message string) map[string]any {
	err := map[string]any{"code": code, "message": message}
	if t.failureDetail != nil {
		err["context_overflow"] = t.failureDetail
	}
	if t.failureRetryAfter > 0 {
		err["retry_after"] = t.failureRetryAfter
	}
	return err
}

func (t *ResponsesWriter) contextOverflowErrorObject(code, message string) map[string]any {
	err := t.failureErrorObject(code, message)
	err["type"], err["param"] = "invalid_request_error", nil
	return err
}
