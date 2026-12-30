package dispatch

import (
	"bytes"
	"net/http"

	"weave-os/router/internal/ingress"
	"weave-os/router/internal/jsonpath"
)

func (o *StreamTerminalObserver) observeChatFrame(payload []byte) {
	if len(payload) == 0 {
		return
	}
	if string(bytes.TrimSpace(payload)) == ingress.OpenAIChatDoneSentinel {
		o.observeChatDone()
		return
	}
	o.state.MarkStarted()
	if !jsonpath.ValidBytes(payload) {
		return
	}
	frame := jsonpath.ParseBytes(payload)
	if !frame.IsObject() {
		return
	}
	if isOpenAIChatTerminalError(frame.Get("error")) {
		o.observeChatError(frame)
		return
	}
	o.observeChatChoices(frame)
}

func (o *StreamTerminalObserver) observeChatError(frame jsonpath.Result) {
	o.state.MarkEnded()
	if o.recoverChatError && !o.released && !o.hasOutput && (o.status == 0 || o.status == http.StatusOK) {
		o.chatErr = chatProviderError(frame, o.Header())
	}
	o.hasOutput = true
}

func isOpenAIChatTerminalError(upstreamErr jsonpath.Result) bool {
	return upstreamErr.Exists() && (upstreamErr.IsObject() || (upstreamErr.Type == jsonpath.String && upstreamErr.Str != ""))
}
