package translate

import "weave-os/router/internal/jsonpath"

func (e *RequestEnvelope) RequestedMaxTokens() int {
	for _, key := range []string{"max_tokens", "max_completion_tokens", "max_output_tokens", "maxOutputTokens"} {
		if n := jsonpath.GetBytes(e.body, key).Int(); n > 0 {
			return int(n)
		}
	}
	return 0
}
