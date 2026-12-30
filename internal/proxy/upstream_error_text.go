package proxy

import (
	"weave-os/router/internal/errorjournal"
	"weave-os/router/internal/observability"
	"weave-os/router/internal/observability/logsafe"
)

const maxRedactedUpstreamErrorTextBytes = 160

func redactedUpstreamErrorText(err error) string {
	text := upstreamErrorText(err)
	if text == "" {
		return ""
	}
	return observability.Preview(logsafe.String(errorjournal.Redact(text)), maxRedactedUpstreamErrorTextBytes)
}
