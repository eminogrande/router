package translate

import "github.com/tidwall/gjson"

func (e *RequestEnvelope) RequestedMaxTokens() int {
	for _, key := range []string{"max_tokens", "max_completion_tokens", "max_output_tokens", "maxOutputTokens"} {
		if n := gjson.GetBytes(e.body, key).Int(); n > 0 {
			return int(n)
		}
	}
	return 0
}
