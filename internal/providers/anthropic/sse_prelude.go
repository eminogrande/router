package anthropic

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"weave-os/router/internal/jsonpath"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/httputil"
	"weave-os/router/internal/sse"
	"weave-os/router/internal/timing"
)

const anthropicOverloadedStatus = 529

func inspectSSEPrelude(
	ctx context.Context,
	cancel context.CancelCauseFunc,
	idleTimeout time.Duration,
	body io.Reader,
	t *timing.Timing,
) (io.Reader, error) {
	mark, stop := httputil.StartIdleWatchdog(ctx, cancel, idleTimeout)
	defer stop()

	var buffered bytes.Buffer
	var framing sse.Scanner
	var scanned int
	readBuf := make([]byte, httputil.FlushChunk)
	for buffered.Len() < providers.MaxBufferedErrorBytes {
		n, readErr := body.Read(readBuf)
		if n > 0 {
			mark()
			t.StampUpstreamFirstByte()
			_, _ = buffered.Write(readBuf[:n])

			for {
				event, consumed := framing.Next(buffered.Bytes()[scanned:])
				if consumed == 0 {
					break
				}
				scanned += consumed
				done, err := inspectPreludeEvent(event)
				if err != nil {
					return nil, err
				}
				if done {
					return io.MultiReader(bytes.NewReader(buffered.Bytes()), body), nil
				}
			}
		}

		if readErr == io.EOF {
			t.StampUpstreamEOF()
			return bytes.NewReader(bytes.Clone(buffered.Bytes())), nil
		}
		if readErr != nil {
			if cause := context.Cause(ctx); providers.IsUpstreamWatchdogError(cause) {
				return nil, cause
			}
			return nil, readErr
		}
	}

	return io.MultiReader(bytes.NewReader(bytes.Clone(buffered.Bytes())), body), nil
}

func inspectPreludeEvent(event []byte) (bool, error) {
	eventType, data := sse.ParseJSONEvent(event)
	kind := string(eventType)
	if kind == "" {
		kind = jsonpath.GetBytes(data, "type").String()
	}
	switch kind {
	case "":
		return len(data) != 0, nil
	case "ping":
		return false, nil
	case "message_start":
		return jsonpath.GetBytes(data, "message.content.0").Exists(), nil
	case "content_block_start":
		block := jsonpath.GetBytes(data, "content_block")
		return block.Get("type").String() != "text" || block.Get("text").Raw != `""`, nil
	case "error":
		return false, &providers.UpstreamErrorResponse{Status: anthropicSSEErrorStatus(data), Body: bytes.Clone(data)}
	default:
		return true, nil
	}
}

func anthropicSSEErrorStatus(data []byte) int {
	var envelope struct {
		Error struct {
			Type string `json:"type"`
		} `json:"error"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return http.StatusInternalServerError
	}
	switch envelope.Error.Type {
	case "overloaded_error":
		return anthropicOverloadedStatus
	case "rate_limit_error":
		return http.StatusTooManyRequests
	case "authentication_error":
		return http.StatusUnauthorized
	case "permission_error":
		return http.StatusForbidden
	case "not_found_error":
		return http.StatusNotFound
	case "invalid_request_error":
		return http.StatusBadRequest
	default:
		return http.StatusInternalServerError
	}
}
