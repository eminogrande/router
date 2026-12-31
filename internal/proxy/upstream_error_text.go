package proxy

import (
	"errors"
	"strings"

	"weave-os/router/internal/errorjournal"
	"weave-os/router/internal/jsonpath"
	"weave-os/router/internal/observability"
	"weave-os/router/internal/observability/logsafe"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/telemetry/capture"
)

const maxRedactedUpstreamErrorTextBytes = 160

func redactedUpstreamErrorText(err error) string {
	text := upstreamErrorText(err)
	if text == "" {
		return ""
	}
	return observability.Preview(logsafe.String(errorjournal.Redact(text)), maxRedactedUpstreamErrorTextBytes)
}

func upstreamErrorType(err error) string {
	return upstreamErrorTypeFromBody(upstreamErrorBody(err))
}

func upstreamErrorTypeFromBody(body []byte) string {
	if !jsonpath.ValidBytes(body) {
		return ""
	}
	for _, path := range []string{"error.type", "type"} {
		value := jsonpath.GetBytes(body, path)
		if value.Type != jsonpath.String {
			continue
		}
		if known, ok := providers.KnownProviderErrorType(strings.TrimSpace(value.String())); ok {
			return string(known)
		}
	}
	return ""
}

func upstreamErrorBody(err error) []byte {
	var resp *providers.UpstreamErrorResponse
	var statusErr *providers.UpstreamStatusError
	switch {
	case errors.As(err, &resp):
		return resp.Body
	case errors.As(err, &statusErr):
		return statusErr.Body
	}
	return nil
}

func upstreamErrorLogValues(mode capture.Mode, err error) (errType string, body string) {
	errType = upstreamErrorType(err)
	if mode != capture.Off {
		body = redactedUpstreamErrorText(err)
	}
	return errType, body
}

func journalUpstreamErrorSuffix(err error) string {
	if errType := upstreamErrorType(err); errType != "" {
		return " type=" + errType
	}
	return ""
}
