package translate

import (
	"encoding/json"
	"fmt"
	"strings"

	"weave-os/router/internal/jsonpath"
)

const replyGuidancePreserve = "Keep the requested language, complete answers, every explicit task requirement, every needed tool call and every safety check."

const (
	ReplyGuidanceActionFirst    = "Lead with the answer or the next action, before any preamble. For prose, use at most five short numbered steps and keep progress visible. When blocked, state the current state and one next step. Skip filler and restatement. " + replyGuidancePreserve
	ReplyGuidanceTerse          = "Use terse language that keeps every detail: short sentences, no filler, no restatement. Keep code, identifiers, commands, error text and exact values verbatim. " + replyGuidancePreserve
	ReplyGuidanceMinimalChanges = "Change as little code as possible: prefer deleting or simplifying to adding, keep edits reversible and scoped to the request. Include the smallest check that would fail if the change breaks, and keep existing tests, style and checks intact. " + replyGuidancePreserve
)

func AppendReplyGuidance(body []byte, format Format, fragments []string) ([]byte, error) {
	text := replyGuidanceText(body, format, fragments)
	if text == "" {
		return body, nil
	}
	var (
		out []byte
		err error
	)
	switch format {
	case FormatAnthropic:
		out, err = appendAnthropicGuidance(body, text)
	case FormatOpenAI:
		out, err = appendChatGuidance(body, text)
	case FormatOpenAIResponses:
		out, err = appendResponsesGuidance(body, text)
	case FormatGemini:
		out, err = appendGeminiGuidance(body, text)
	default:
		return body, nil
	}
	if err != nil {
		return body, err
	}
	if out == nil {
		return body, nil
	}
	return out, nil
}

func WithReplyGuidance(body []byte, format Format, fragments []string) []byte {
	if len(body) == 0 || len(fragments) == 0 {
		return body
	}
	out, err := AppendReplyGuidance(body, format, fragments)
	if err != nil {
		return body
	}
	return out
}

func replyGuidanceText(body []byte, format Format, fragments []string) string {
	if len(fragments) == 0 {
		return ""
	}
	existing := strings.ToLower(replyGuidanceSystemText(body, format))
	kept := make([]string, 0, len(fragments))
	for _, fragment := range fragments {
		fragment = strings.TrimSpace(fragment)
		if fragment == "" || strings.Contains(existing, strings.ToLower(fragment)) {
			continue
		}
		kept = append(kept, fragment)
	}
	return strings.Join(kept, "\n\n")
}

func replyGuidanceSystemText(body []byte, format Format) string {
	switch format {
	case FormatAnthropic:
		return systemTextGJSON(jsonpath.GetBytes(body, "system"))
	case FormatOpenAI:
		return strings.Join(openAISystemTextParts(jsonpath.GetBytes(body, "messages")), "\n")
	case FormatOpenAIResponses:
		return replyGuidanceResponsesText(body)
	case FormatGemini:
		return replyGuidanceGeminiText(body)
	}
	return ""
}

func replyGuidanceResponsesText(body []byte) string {
	var parts []string
	if instructions := jsonpath.GetBytes(body, "instructions"); instructions.Type == jsonpath.String {
		parts = append(parts, instructions.String())
	}
	input := jsonpath.GetBytes(body, "input")
	if !input.IsArray() {
		return strings.Join(parts, "\n")
	}
	input.ForEach(func(_, item jsonpath.Result) bool {
		if role := item.Get("role").String(); role != "system" && role != "developer" {
			return true
		}
		parts = append(parts, responsesInputTextParts(item.Get("content"))...)
		return true
	})
	return strings.Join(parts, "\n")
}

func responsesInputTextParts(content jsonpath.Result) []string {
	if content.Type == jsonpath.String {
		if text := content.String(); text != "" {
			return []string{text}
		}
		return nil
	}
	if !content.IsArray() {
		return nil
	}
	var parts []string
	content.ForEach(func(_, part jsonpath.Result) bool {
		if kind := part.Get("type").String(); kind != "input_text" && kind != "text" {
			return true
		}
		if text := part.Get("text").String(); text != "" {
			parts = append(parts, text)
		}
		return true
	})
	return parts
}

func replyGuidanceGeminiText(body []byte) string {
	system := jsonpath.GetBytes(body, geminiSystemKey(body))
	if !system.IsObject() {
		return ""
	}
	if parts := system.Get("parts"); parts.IsArray() {
		return geminiPartsText(parts)
	}
	if text := system.Get("text"); text.Type == jsonpath.String {
		return text.String()
	}
	return ""
}

func geminiSystemKey(body []byte) string {
	if replyGuidancePresent(jsonpath.GetBytes(body, "systemInstruction")) {
		return "systemInstruction"
	}
	if replyGuidancePresent(jsonpath.GetBytes(body, "system_instruction")) {
		return "system_instruction"
	}
	return "systemInstruction"
}

func replyGuidancePresent(result jsonpath.Result) bool {
	return result.Exists() && result.Type != jsonpath.Null
}

func appendAnthropicGuidance(body []byte, text string) ([]byte, error) {
	system := jsonpath.GetBytes(body, "system")
	switch {
	case system.IsArray():
		blocks := system.Array()
		last := -1
		for index := range blocks {
			if blocks[index].Get("type").String() == "text" && blocks[index].Get("text").Type == jsonpath.String {
				last = index
			}
		}
		if last >= 0 {
			out, err := jsonpath.SetBytes(body, fmt.Sprintf("system.%d.text", last), blocks[last].Get("text").String()+"\n\n"+text)
			if err != nil {
				return nil, fmt.Errorf("append anthropic guidance block: %w", err)
			}
			return out, nil
		}
		block, err := jsonpath.SetBytes([]byte(`{"type":"text"}`), "text", text)
		if err != nil {
			return nil, fmt.Errorf("build anthropic guidance block: %w", err)
		}
		out, err := jsonpath.SetRawBytes(body, "system.-1", block)
		if err != nil {
			return nil, fmt.Errorf("append anthropic guidance block: %w", err)
		}
		return out, nil
	case system.Type == jsonpath.String:
		next := text
		if system.String() != "" {
			next = system.String() + "\n\n" + text
		}
		out, err := jsonpath.SetBytes(body, "system", next)
		if err != nil {
			return nil, fmt.Errorf("append anthropic guidance text: %w", err)
		}
		return out, nil
	case !replyGuidancePresent(system):
		out, err := jsonpath.SetBytes(body, "system", text)
		if err != nil {
			return nil, fmt.Errorf("set anthropic guidance text: %w", err)
		}
		return out, nil
	default:
		return body, nil
	}
}

func appendChatGuidance(body []byte, text string) ([]byte, error) {
	messages := jsonpath.GetBytes(body, "messages")
	if !messages.IsArray() {
		return body, nil
	}
	first := jsonpath.GetBytes(body, "messages.0")
	if first.Exists() && !first.IsObject() {
		return body, nil
	}
	if first.Exists() && chatSystemRole(first.Get("role").String()) {
		content := first.Get("content")
		switch {
		case content.Type == jsonpath.String:
			next := text
			if content.String() != "" {
				next = content.String() + "\n\n" + text
			}
			out, err := jsonpath.SetBytes(body, "messages.0.content", next)
			if err != nil {
				return nil, fmt.Errorf("append chat guidance text: %w", err)
			}
			return out, nil
		case content.IsArray():
			part, err := jsonpath.SetBytes([]byte(`{"type":"text"}`), "text", text)
			if err != nil {
				return nil, fmt.Errorf("build chat guidance part: %w", err)
			}
			out, err := jsonpath.SetRawBytes(body, "messages.0.content.-1", part)
			if err != nil {
				return nil, fmt.Errorf("append chat guidance part: %w", err)
			}
			return out, nil
		case !replyGuidancePresent(content):
			out, err := jsonpath.SetBytes(body, "messages.0.content", text)
			if err != nil {
				return nil, fmt.Errorf("set chat guidance text: %w", err)
			}
			return out, nil
		default:
			return body, nil
		}
	}
	return prependChatSystemMessage(body, text)
}

func chatSystemRole(role string) bool {
	return role == "system" || role == "developer"
}

func prependChatSystemMessage(body []byte, text string) ([]byte, error) {
	message, err := json.Marshal(struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}{Role: "system", Content: text})
	if err != nil {
		return nil, fmt.Errorf("build chat guidance message: %w", err)
	}
	messages := jsonpath.GetBytes(body, "messages")
	if !messages.IsArray() {
		return body, nil
	}
	raw := "[" + string(message) + "]"
	inner := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(messages.Raw), "["), "]"))
	if strings.TrimSpace(inner) != "" {
		raw = "[" + string(message) + "," + inner + "]"
	}
	out, err := jsonpath.SetRawBytes(body, "messages", []byte(raw))
	if err != nil {
		return nil, fmt.Errorf("prepend chat guidance message: %w", err)
	}
	return out, nil
}

func appendResponsesGuidance(body []byte, text string) ([]byte, error) {
	instructions := jsonpath.GetBytes(body, "instructions")
	if instructions.Type != jsonpath.String && replyGuidancePresent(instructions) {
		return body, nil
	}
	next := text
	if instructions.Type == jsonpath.String && instructions.String() != "" {
		next = instructions.String() + "\n\n" + text
	}
	out, err := jsonpath.SetBytes(body, "instructions", next)
	if err != nil {
		return nil, fmt.Errorf("set responses guidance: %w", err)
	}
	return out, nil
}

func appendGeminiGuidance(body []byte, text string) ([]byte, error) {
	key := geminiSystemKey(body)
	system := jsonpath.GetBytes(body, key)
	if !replyGuidancePresent(system) {
		return setGeminiGuidance(body, key, text)
	}
	if !system.IsObject() {
		return body, nil
	}
	parts := system.Get("parts")
	switch {
	case parts.IsArray():
		part, err := jsonpath.SetBytes([]byte(`{"text":""}`), "text", text)
		if err != nil {
			return nil, fmt.Errorf("build gemini guidance part: %w", err)
		}
		out, err := jsonpath.SetRawBytes(body, key+".parts.-1", part)
		if err != nil {
			return nil, fmt.Errorf("append gemini guidance part: %w", err)
		}
		return out, nil
	case replyGuidancePresent(parts):
		return body, nil
	}
	existing := system.Get("text")
	if existing.Type != jsonpath.String {
		return body, nil
	}
	next := text
	if existing.String() != "" {
		next = existing.String() + "\n\n" + text
	}
	out, err := jsonpath.SetBytes(body, key+".text", next)
	if err != nil {
		return nil, fmt.Errorf("append gemini guidance text: %w", err)
	}
	return out, nil
}

func setGeminiGuidance(body []byte, key, text string) ([]byte, error) {
	part, err := jsonpath.SetBytes([]byte(`{"text":""}`), "text", text)
	if err != nil {
		return nil, fmt.Errorf("build gemini guidance part: %w", err)
	}
	out, err := jsonpath.SetRawBytes(body, key, []byte(`{"parts":[`+string(part)+`]}`))
	if err != nil {
		return nil, fmt.Errorf("set gemini guidance: %w", err)
	}
	return out, nil
}
