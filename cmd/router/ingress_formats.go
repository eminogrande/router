package main

import (
	"strconv"
	"time"

	"weave-os/router/internal/config"
	"weave-os/router/internal/ingress"
	"weave-os/router/internal/observability"
	"weave-os/router/internal/websearch"
)

func ingressFormatsFor(allowedModelsHeader, scopedSearchRequirement bool, searchRequirementDecayTurns int, webSearch websearch.Executor) ingress.Formats {
	formats := ingress.New(sseKeepaliveInterval())
	formats.PrimeDelay = ssePrimeDelay()
	formats.AllowedModelsHeader = allowedModelsHeader
	formats.ScopedSearchRequirement = scopedSearchRequirement
	if searchRequirementDecayTurns > 0 {
		formats.SearchRequirementDecayTurns = searchRequirementDecayTurns
	}
	formats.WebSearch = webSearch
	return formats
}

func ssePrimeDelay() time.Duration {
	const defaultMS = 2000
	raw := config.GetOr("ROUTER_SSE_PRIME_DELAY_MS", "")
	if raw == "" {
		return defaultMS * time.Millisecond
	}
	ms, err := strconv.Atoi(raw)
	if err != nil || ms < 0 {
		observability.Get().Warn("Invalid env var; using default", "key", "ROUTER_SSE_PRIME_DELAY_MS", "value", raw, "default_ms", defaultMS)
		return defaultMS * time.Millisecond
	}
	return time.Duration(ms) * time.Millisecond
}
