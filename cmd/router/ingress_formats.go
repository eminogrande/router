package main

import (
	"time"

	"weave-os/router/internal/ingress"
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
	return time.Duration(parseEnvNonNegativeInt("ROUTER_SSE_PRIME_DELAY_MS", 2000)) * time.Millisecond
}
