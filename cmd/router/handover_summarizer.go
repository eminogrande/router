package main

import (
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/policy"
)

func handoverSummarizerStrategy(hmmRouter router.Router, specs []policy.StrategySpec) (router.Strategy, bool) {
	if hmmRouter != nil {
		return router.StrategyHMM, true
	}
	for _, spec := range specs {
		if spec.Router != nil {
			return spec.Strategy, true
		}
	}
	return "", false
}
