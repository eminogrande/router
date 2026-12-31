package translate

import "net/http"

func (t *ResponsesWriter) MarkInnerStreamCommitted() { t.innerStreamCommitted = true }

func (t *ResponsesWriter) FinalizeError(err error) error {
	if t.passthrough {
		return t.finalizePassthroughError(err)
	}
	return t.finalizeTranslatedError()
}

func (t *ResponsesWriter) finalizePassthroughError(err error) error {
	if !t.streaming && !t.innerStreamCommitted {
		return t.flushBufferedNativeBody(err)
	}
	if t.completedEmitted {
		return nil
	}
	if !t.nativeStreamStarted && !t.nativePreludeCreated {
		if !t.innerStreamCommitted {
			return nil
		}
		if err := t.startCommittedFailure(); err != nil {
			return err
		}
	}
	t.sealInner()
	env := t.responseEnvelope("failed")
	if t.nativeResponseID != "" {
		env["id"] = t.nativeResponseID
	}
	env["output"] = t.nativeNoticeItems
	if len(t.nativeNoticeItems) == 0 {
		env["output"] = []any{}
	}
	env["error"] = t.failureError()
	sequence := int64(1) + t.nativeSequenceShift
	if t.nativeLastSequenceSet {
		sequence = t.nativeLastSequence + 1
	}
	if err := t.writeNativeEvent("response.failed", sequence, map[string]any{"response": env}); err != nil {
		return err
	}
	t.completedEmitted = true
	return t.bw.Flush()
}

func (t *ResponsesWriter) finalizeTranslatedError() error {
	if t.completedEmitted {
		return nil
	}
	if !t.streaming || !t.headersEmitted {
		if !t.innerStreamCommitted {
			return nil
		}
		if err := t.startCommittedFailure(); err != nil {
			return err
		}
	}
	t.sealInner()
	if t.lifecycle.State() == StreamStarted {
		if err := t.lifecycle.Fail(); err != nil {
			return err
		}
	}
	closeErr := t.closeOpenItems()
	if err := t.emitFailed(); err != nil {
		return err
	}
	t.completedEmitted = true
	if err := t.bw.Flush(); err != nil {
		return err
	}
	return closeErr
}

func (t *ResponsesWriter) startCommittedFailure() error {
	t.streaming = true
	t.statusCode = http.StatusOK
	t.httpHeadersSent = true
	if t.passthrough {
		if err := t.writeNativeEvent("response.created", 0, map[string]any{"response": t.responseEnvelope("in_progress")}); err != nil {
			return err
		}
		t.nativePreludeCreated = true
		return nil
	}
	t.headersEmitted = true
	if err := t.lifecycle.Start(); err != nil {
		return err
	}
	return t.emitCreated()
}
