package handover

import (
	"context"
	"errors"
	"strings"

	"weave-os/router/internal/router"
	"weave-os/router/internal/router/policy"
	"weave-os/router/internal/translate"
)

var ErrNoReducibleHistory = errors.New("handover: no reducible plain-text history")

var ErrNoShrink = errors.New("handover: reduction did not shrink the estimate")

const DefaultMaxReductionLevels = 6

type Reducer struct {
	Summarizer Summarizer
	Access     SummarizerAccess
	MaxLevels  int
}

type Reduction struct {
	Envelope *translate.RequestEnvelope
	Usages   []Usage
	Levels   int
}

func (r Reducer) Reduce(ctx context.Context, env *translate.RequestEnvelope, scope router.Request) (Reduction, error) {
	if env == nil || r.Summarizer == nil {
		return Reduction{}, ErrNoReducibleHistory
	}
	input, apply := env.OverflowHistory()
	if input == nil || apply == nil {
		return Reduction{}, ErrNoReducibleHistory
	}
	maxLevels := r.MaxLevels
	if maxLevels <= 0 {
		maxLevels = DefaultMaxReductionLevels
	}

	previous := env.ContextOverflowTokenEstimate()
	payload := input
	var usages []Usage
	for level := 1; level <= maxLevels; level++ {
		if err := ctx.Err(); err != nil {
			return Reduction{Usages: usages}, err
		}
		text, levelUsages, err := r.summarizeSplit(ctx, payload, scope)
		usages = append(usages, levelUsages...)
		if err != nil {
			return Reduction{Usages: usages}, err
		}
		reduced := apply(text)
		if reduced == nil {
			return Reduction{Usages: usages}, ErrNoShrink
		}
		estimate := reduced.ContextOverflowTokenEstimate()
		if estimate >= previous {
			return Reduction{Usages: usages}, ErrNoShrink
		}
		if r.Summarizer.Admits(ctx, reduced, scope) {
			return Reduction{Envelope: reduced, Usages: usages, Levels: level}, nil
		}
		payload = env.SummaryPayload(text)
		if payload == nil {
			return Reduction{Usages: usages}, ErrNoShrink
		}
		previous = estimate
	}
	return Reduction{Usages: usages}, ErrNoShrink
}

func (r Reducer) summarizeSplit(ctx context.Context, payload *translate.RequestEnvelope, scope router.Request) (string, []Usage, error) {
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	text, usage, err := r.Summarizer.Summarize(ctx, payload, scope, r.Access)
	if err == nil {
		return text, []Usage{usage}, nil
	}
	if !errors.Is(err, policy.ErrContextWindowExceeded) {
		return "", nil, err
	}
	chunks := payload.SplitPlainTail(2)
	if len(chunks) < 2 {
		chunks = payload.SplitSummaryPayload(2)
	}
	if len(chunks) < 2 {
		return "", nil, err
	}
	parts := make([]string, 0, len(chunks))
	var usages []Usage
	for _, chunk := range chunks {
		part, chunkUsages, chunkErr := r.summarizeSplit(ctx, chunk, scope)
		usages = append(usages, chunkUsages...)
		if chunkErr != nil {
			return "", usages, chunkErr
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, "\n\n"), usages, nil
}
