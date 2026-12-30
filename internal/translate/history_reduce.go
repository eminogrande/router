package translate

import (
	"encoding/json"

	"weave-os/router/internal/jsonpath"
)

func (e *RequestEnvelope) SplitPlainTail(parts int) []*RequestEnvelope {
	if e == nil || parts < 2 {
		return nil
	}
	messages := jsonpath.GetBytes(e.body, "messages").Array()
	if len(messages) < parts+1 {
		return nil
	}
	raw := rawMessageList(messages)
	for _, message := range raw[1:] {
		if !plainHistoryMessage(jsonpath.Parse(message)) {
			return nil
		}
	}
	out := make([]*RequestEnvelope, 0, parts)
	for i := range parts {
		lo := 1 + (len(raw)-1)*i/parts
		hi := 1 + (len(raw)-1)*(i+1)/parts
		chunk := e.deriveWithMessages(append([]string{raw[0]}, raw[lo:hi]...))
		if chunk == nil {
			return nil
		}
		out = append(out, chunk)
	}
	return out
}

func (e *RequestEnvelope) SummaryPayload(text string) *RequestEnvelope {
	if e == nil {
		return nil
	}
	var body []byte
	var err error
	if e.format == FormatGemini {
		body, err = json.Marshal(map[string]any{
			"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": text}}}},
		})
	} else {
		body, err = json.Marshal(map[string]any{
			"messages": []any{map[string]any{"role": "user", "content": text}},
		})
	}
	if err != nil {
		return nil
	}
	return &RequestEnvelope{body: body, format: e.format, threadDiscriminator: e.threadDiscriminator}
}

func (e *RequestEnvelope) SplitSummaryPayload(parts int) []*RequestEnvelope {
	if e == nil || parts < 2 {
		return nil
	}
	text, ok := e.singleUserText()
	if !ok || len(text) < parts {
		return nil
	}
	pieces := splitText(text, parts)
	if len(pieces) != parts {
		return nil
	}
	out := make([]*RequestEnvelope, 0, parts)
	for _, piece := range pieces {
		chunk := e.SummaryPayload(piece)
		if chunk == nil {
			return nil
		}
		out = append(out, chunk)
	}
	return out
}

func splitText(text string, parts int) []string {
	cuts := make([]int, parts+1)
	cuts[0], cuts[parts] = 0, len(text)
	for i := 1; i < parts; i++ {
		raw := len(text) * i / parts
		if raw <= cuts[i-1] {
			raw = cuts[i-1] + 1
		}
		if raw >= cuts[i+1] {
			raw = cuts[i+1] - 1
		}
		cut := raw
		for j := raw; j < cuts[i+1]; j++ {
			if text[j] == ' ' || text[j] == '\n' {
				cut = j + 1
				break
			}
		}
		if cut <= cuts[i-1] {
			cut = raw
		}
		cuts[i] = cut
	}
	pieces := make([]string, 0, parts)
	for i := range parts {
		if cuts[i] >= cuts[i+1] {
			return nil
		}
		pieces = append(pieces, text[cuts[i]:cuts[i+1]])
	}
	return pieces
}

func (e *RequestEnvelope) singleUserText() (string, bool) {
	if e.format == FormatGemini {
		contents := jsonpath.GetBytes(e.body, "contents")
		if contents.Get("#").Int() != 1 {
			return "", false
		}
		text := contents.Get("0.parts.0.text")
		if !text.Exists() || text.Type != jsonpath.String {
			return "", false
		}
		return text.String(), true
	}
	messages := jsonpath.GetBytes(e.body, "messages")
	if messages.Get("#").Int() != 1 {
		return "", false
	}
	content := messages.Get("0.content")
	if !content.Exists() || content.Type != jsonpath.String {
		return "", false
	}
	return content.String(), true
}
