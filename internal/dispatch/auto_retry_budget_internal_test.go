package dispatch

import (
	"context"
	"testing"
	"time"
)

func TestAutoRetryWaitGrantsTheAttemptAtTheBudgetBoundary(t *testing.T) {
	clock := &autoRetryClock{now: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)}
	wait := newAutoRetryWait(AutoRetryWindow{Enabled: true, Now: clock.Now, Sleep: clock.Sleep})
	wait.budget = 3 * time.Second
	wait.delay = 2 * time.Second

	if !wait.wait(context.Background()) {
		t.Fatal("first wait must leave budget for another attempt")
	}
	if !wait.wait(context.Background()) {
		t.Fatal("a wait that spends the last of the budget must still earn its attempt")
	}
	if wait.wait(context.Background()) {
		t.Fatal("after the boundary attempt the budget is spent; no further waits")
	}
	var spent time.Duration
	for _, d := range clock.slept {
		spent += d
	}
	if spent != 3*time.Second {
		t.Fatalf("slept %v, want exactly the 3s budget", spent)
	}
}

// The budget is configurable so an installation can hold a recoverable turn
// across a longer upstream outage instead of cutting the caller with a 503.
func TestSetAutoRetryBudgetIsHonouredAndNonPositiveRestoresDefault(t *testing.T) {
	original := AutoRetryBudget()
	t.Cleanup(func() { SetAutoRetryBudget(original) })

	SetAutoRetryBudget(90 * time.Second)
	if got := AutoRetryBudget(); got != 90*time.Second {
		t.Fatalf("budget = %v, want the configured 90s", got)
	}
	wait := newAutoRetryWait(AutoRetryWindow{Enabled: true})
	if wait.budget != 90*time.Second {
		t.Fatalf("new wait budget = %v, want the configured 90s", wait.budget)
	}

	SetAutoRetryBudget(0)
	if got := AutoRetryBudget(); got != DefaultAutoRetryBudget {
		t.Fatalf("budget = %v, want default %v after a non-positive override", got, DefaultAutoRetryBudget)
	}
}
