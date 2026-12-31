package continuity

import (
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/planner"
	"weave-os/router/internal/router/sessionpin"
)

type Turn struct {
	IsToolResult         bool
	Escalated            bool
	AuthoritativePerTurn bool
}

type Config struct {
	PlannerEnabled       bool
	ScoreToolResultTurns bool
	Planner              planner.EVConfig
}

func ToolResultSticky(session router.SessionView, turn Turn, cfg Config) bool {
	return !turn.Escalated && !turn.AuthoritativePerTurn &&
		!cfg.ScoreToolResultTurns &&
		turn.IsToolResult && session.Pin.Found
}

func CanReusePin(session router.SessionView, turn Turn, cfg Config) bool {
	return !turn.Escalated && !turn.AuthoritativePerTurn && !cfg.PlannerEnabled && session.Pin.Found &&
		!TemporaryRescueReason(session.Pin.Reason)
}

type PlanInputs struct {
	EstimatedInputTokens  int
	CacheablePrefixTokens int
	CachePrefixKnown      bool
	PinCacheCold          bool
	AvailableModels       map[string]struct{}
}

func Plan(session router.SessionView, fresh router.Decision, in PlanInputs, cfg planner.EVConfig) planner.Decision {
	pin := sessionpin.Pin{}
	if session.Pin.Found {
		pin = sessionpin.Pin{
			Provider:        session.Pin.Provider,
			Model:           session.Pin.Model,
			Reason:          session.Pin.Reason,
			LastTurnEndedAt: session.Pin.LastTurnEndedAt,
		}
	}
	if TemporaryRescue(pin) && freshNamesAnotherRoute(pin, fresh) {
		return planner.Decision{Outcome: planner.OutcomeSwitch, Reason: planner.ReasonRescueRecovery}
	}
	return planner.Decide(planner.Inputs{
		Pin:                   pin,
		Fresh:                 fresh,
		EstimatedInputTokens:  in.EstimatedInputTokens,
		CacheablePrefixTokens: in.CacheablePrefixTokens,
		CachePrefixKnown:      in.CachePrefixKnown,
		PriorOutputTokens:     session.Pin.LastOutputTokens,
		AvailableModels:       in.AvailableModels,
		PinCacheCold:          session.Pin.Found && in.PinCacheCold,
	}, cfg)
}

func freshNamesAnotherRoute(pin sessionpin.Pin, fresh router.Decision) bool {
	if fresh.Model == "" {
		return false
	}
	if fresh.Model != pin.Model {
		return true
	}
	return pin.Provider != "" && fresh.Provider != "" && fresh.Provider != pin.Provider
}
