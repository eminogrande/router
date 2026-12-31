package conversation

import (
	"weave-os/router/internal/router/handover"
)

type SummarizerAccess = handover.SummarizerAccess

func EstimateSummaryTokens(s string) int {
	return len(s) / 4
}
