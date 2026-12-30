package proxy

import (
	"errors"
	"regexp"
	"strings"

	"weave-os/router/internal/errorjournal"
	"weave-os/router/internal/jsonpath"
	"weave-os/router/internal/observability"
	"weave-os/router/internal/observability/logsafe"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/telemetry/capture"
)

const maxRedactedUpstreamErrorTextBytes = 160

var upstreamErrorTokenPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

func redactedUpstreamErrorText(err error) string {
	text := upstreamErrorText(err)
	if text == "" {
		return ""
	}
	return observability.Preview(logsafe.String(errorjournal.Redact(text)), maxRedactedUpstreamErrorTextBytes)
}

func upstreamErrorCode(err error) string {
	return upstreamErrorToken(err, "error.code", "code")
}

func upstreamErrorType(err error) string {
	return upstreamErrorToken(err, "error.type", "type")
}

func upstreamErrorToken(err error, paths ...string) string {
	var body []byte
	var resp *providers.UpstreamErrorResponse
	var statusErr *providers.UpstreamStatusError
	switch {
	case errors.As(err, &resp):
		body = resp.Body
	case errors.As(err, &statusErr):
		body = statusErr.Body
	default:
		return ""
	}
	if !jsonpath.ValidBytes(body) {
		return ""
	}
	for _, path := range paths {
		field := jsonpath.GetBytes(body, path)
		if field.Type != jsonpath.String {
			continue
		}
		token := logsafe.String(errorjournal.Redact(strings.TrimSpace(field.String())))
		if upstreamErrorTokenPattern.MatchString(token) {
			return token
		}
	}
	return ""
}

func upstreamErrorLogValues(mode capture.Mode, err error) (code string, errType string, body string) {
	code = upstreamErrorCode(err)
	errType = upstreamErrorType(err)
	if mode != capture.Off {
		body = redactedUpstreamErrorText(err)
	}
	return code, errType, body
}

func journalUpstreamErrorSuffix(err error) string {
	var suffix strings.Builder
	if code := upstreamErrorCode(err); code != "" {
		suffix.WriteString(" code=" + code)
	}
	if typ := upstreamErrorType(err); typ != "" {
		suffix.WriteString(" type=" + typ)
	}
	return suffix.String()
}
