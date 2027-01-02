package proxy

import (
	"net/http"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/translate"
)

type chatStreamHolders struct {
	sink           http.ResponseWriter
	terminal       *dispatch.StreamTerminalObserver
	seed           *translate.SeedToolCallChatWriter
	seedBeforeHold bool
}

func newChatStreamHolders(deps chatAttemptDeps, surface openAISurface, sink http.ResponseWriter, prep providers.PreparedRequest) chatStreamHolders {
	holders := chatStreamHolders{sink: sink}
	if surface != surfaceChat {
		return holders
	}
	names := deps.env.SeedToolCallNames(prep.ResponseToolNames)
	if len(names) == 0 {
		return holders
	}
	holders.seed = translate.NewSeedToolCallChatWriter(sink, names)
	holders.sink = holders.seed
	if *deps.requireToolCall && deps.env.Stream() {
		holders.terminal = newObserver(sink, dispatch.NativeStreamOpenAIChat, true)
		holders.seed = translate.NewSeedToolCallChatWriter(holders.terminal, names)
		holders.sink = holders.seed
		holders.seedBeforeHold = true
	}
	return holders
}

func (h chatStreamHolders) holdChatOutput(deps chatAttemptDeps, surface openAISurface, proxyWriter http.ResponseWriter) (*dispatch.StreamTerminalObserver, http.ResponseWriter) {
	if surface == surfaceResponsesTranslated {
		if *deps.requireToolCall && deps.env.Stream() {
			if names, ok := proxyWriter.(*translate.ToolNameWriter); ok {
				names.WrapInner(func(inner http.ResponseWriter) http.ResponseWriter {
					return dispatch.NewResponsesRequiredToolHold(inner)
				})
			}
		}
		return nil, proxyWriter
	}
	if h.terminal != nil || surface != surfaceChat || !deps.env.Stream() || deps.isResponses && !*deps.requireToolCall {
		return h.terminal, proxyWriter
	}
	terminal := newObserver(proxyWriter, dispatch.NativeStreamOpenAIChat, *deps.requireToolCall)
	return terminal, terminal
}

func holdNativeResponsesToolCall(deps chatAttemptDeps, sink http.ResponseWriter) (http.ResponseWriter, *dispatch.ResponsesRequiredToolHold) {
	if !*deps.requireToolCall || !deps.env.Stream() {
		return sink, nil
	}
	hold := dispatch.NewResponsesRequiredToolHold(sink)
	return hold, hold
}
