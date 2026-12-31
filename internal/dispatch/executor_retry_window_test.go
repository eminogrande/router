package dispatch_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/inference"
	"weave-os/router/internal/providers"
)

// The in-place retry of a binding is optional: it is a second try at the same
// route, not a route of its own. When it cannot start, only that retry ends.
// The walk still moves on to the next planned route while the request lives,
// and it still ends when the caller cancelled or the answer was committed.
const (
	windowPrepareFails   = "the retry preparation fails"
	windowPrepareOverrun = "the retry preparation consumes the retry deadline"
	windowBackoffOverrun = "the backoff consumes the retry deadline"
)

type retryWindowCase struct {
	name       string
	window     string
	sole       bool
	cancel     bool
	commit     bool
	wantServed inference.Target
	wantErr    error
	wantReason string
}

func TestRunWalksOnWhenTheOptionalSameBindingRetryCannotStart(t *testing.T) {
	empty := &providers.UpstreamErrorResponse{Status: http.StatusBadGateway, Cause: providers.ErrUpstreamEmptyCompletion}
	for _, tc := range []retryWindowCase{
		{
			name: "the retry preparation fails", window: windowPrepareFails,
			wantServed: backup,
		},
		{
			name: "the retry preparation consumes the retry deadline", window: windowPrepareOverrun,
			wantServed: backup,
		},
		{
			name: "the backoff consumes the retry deadline", window: windowBackoffOverrun,
			wantServed: backup,
		},
		{
			name: "the caller cancels while the retry waits", window: windowBackoffOverrun, cancel: true,
			wantErr: context.Canceled, wantReason: dispatch.FailureReasonCanceled,
		},
		{
			name: "the answer is committed while the retry waits", window: windowBackoffOverrun, commit: true,
			wantErr: empty, wantReason: dispatch.FailureReasonCommitted,
		},
		{
			name: "the only planned route fails", window: windowPrepareFails, sole: true,
			wantErr: empty, wantReason: dispatch.FailureReasonUpstreamStatus,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkRetryWindow(t, tc, empty)
		})
	}
}

func checkRetryWindow(t *testing.T, tc retryWindowCase, empty error) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	now := time.Unix(100, 0)
	fw := &fakeUpstream{errs: []error{empty}}
	or := &fakeUpstream{}
	events := &recorder{}
	committed := false
	executor, err := dispatch.NewExecutor(
		dispatch.NewClients(map[string]providers.Client{
			providers.ProviderFireworks: fw, providers.ProviderOpenRouter: or,
		}),
		dispatch.WithClock(func() time.Time { return now }),
		dispatch.WithAttemptSink(events),
		dispatch.WithSleep(func(_ context.Context, delay time.Duration) error {
			now = now.Add(delay)
			if tc.window == windowBackoffOverrun {
				now = now.Add(11 * time.Second)
			}
			if tc.cancel {
				cancel()
			}
			committed = tc.commit
			return nil
		}),
	)
	require.NoError(t, err)
	plan := fakePlan{selected: primary}
	if !tc.sole {
		plan.alternatives = []inference.Target{backup}
	}
	result, err := executor.Run(ctx, inference.InvocationRequest{}, plan, dispatch.Transport{
		Prepare: func(ctx context.Context, a dispatch.Attempt) (context.Context, error) {
			if a.SameBindingRetry == 0 {
				return ctx, nil
			}
			switch tc.window {
			case windowPrepareFails:
				return ctx, errors.New("retry preparation failed")
			case windowPrepareOverrun:
				now = now.Add(11 * time.Second)
			}
			return ctx, nil
		},
		Attempt: func(ctx context.Context, a dispatch.Attempt, client providers.Client) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			return attemptWith([]byte(`{"model":"kimi-k2.5"}`))(ctx, a, client)
		},
		Committed: func() bool { return committed },
	})

	if tc.wantErr != nil {
		require.ErrorIs(t, err, tc.wantErr)
		assert.Equal(t, tc.wantReason, result.Summary.FallbackReason)
		assert.Equal(t, inference.Target{}, result.Outcome.ServedTarget)
	} else {
		require.NoError(t, err)
		assert.Equal(t, tc.wantServed, result.Outcome.ServedTarget)
		assert.True(t, result.Outcome.FallbackUsed)
	}
	assert.Equal(t, tc.commit, result.Outcome.ResponseCommitted)
	assert.Len(t, fw.models, 1, "the optional retry never reaches the upstream")
	if tc.sole || tc.commit {
		assert.False(t, attemptedTarget(events.events, backup), "the walk must not call another route")
		return
	}
	assert.True(t, attemptedTarget(events.events, backup), "the walk must reach the next planned route")
	if !tc.cancel {
		assert.Len(t, or.models, 1, "the next planned route must serve the turn")
	}
}

// attemptedTarget reports whether the walk reached a target at all. A route
// whose caller is gone is still attempted, so the attempt trail is the
// evidence, not the number of upstream calls.
func attemptedTarget(events []inference.AttemptEvent, target inference.Target) bool {
	for _, event := range events {
		if event.Target == target {
			return true
		}
	}
	return false
}
