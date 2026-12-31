package proxy

import (
	"context"

	"weave-os/router/internal/translate"
)

func (deps chatAttemptDeps) streamCommitted() bool {
	return deps.env.Stream() && deps.preludeBuf.Committed()
}

func (deps chatAttemptDeps) finalizeCommittedStreamAttempt(err error, actx context.Context, provider string, translator any, finalize func() error) error {
	committed := deps.streamCommitted()
	if err != nil && committed {
		_ = emitOpenAICommittedSSEErrorEvent(deps.sink, attributeStreamError(actx, provider, err))
	}
	markCommittedTranslatorFailure(translator, committed, err)
	return finalizeAfterProxy(err, finalize)
}

func (deps chatAttemptDeps) finalizeCommittedToolStreamAttempt(err error, actx context.Context, provider string, toolNames *translate.ToolNameWriter, translator any, finalize func() error, summarize func() translate.ResponseSummary) error {
	committed := deps.streamCommitted()
	if err != nil && committed {
		_ = emitOpenAICommittedSSEErrorEvent(deps.sink, attributeStreamError(actx, provider, err))
	}
	markCommittedTranslatorFailure(translator, committed, err)
	err = finalizeAfterProxy(finalizeAfterProxy(err, toolNames.Finalize), finalize)
	*deps.respSummary = summarize()
	*deps.nativeRespSummary = false
	return err
}

func (deps messagesAttemptDeps) streamCommitted() bool {
	return deps.env.Stream() && deps.preludeBuf.Committed()
}

func (deps messagesAttemptDeps) finalizeCommittedToolStreamAttempt(err error, actx context.Context, provider string, toolNames *translate.ToolNameWriter, translator any, finalize func() error, summarize func() translate.ResponseSummary) error {
	committed := deps.streamCommitted()
	if err != nil && committed {
		deps.streamCut.NoteCut(err)
		err = emitAnthropicCommittedSSEErrorEvent(deps.sink, attributeStreamError(actx, provider, err))
	}
	markCommittedTranslatorFailure(translator, committed, err)
	finErr := finalizeAfterProxy(finalizeAfterProxy(err, toolNames.Finalize), finalize)
	*deps.respSummary = summarize()
	return finErr
}

type markedTranslatorStage struct {
	translator any
	finalize   func() error
}

func (deps messagesAttemptDeps) finalizeCommittedTranslatorChain(err error, actx context.Context, provider string, chain []markedTranslatorStage, summarize func() translate.ResponseSummary) error {
	committed := deps.streamCommitted()
	if err != nil && committed {
		deps.streamCut.NoteCut(err)
		err = emitAnthropicCommittedSSEErrorEvent(deps.sink, attributeStreamError(actx, provider, err))
	}
	for _, stage := range chain {
		markCommittedTranslatorFailure(stage.translator, committed, err)
		err = finalizeAfterProxy(err, stage.finalize)
	}
	*deps.respSummary = summarize()
	return err
}
