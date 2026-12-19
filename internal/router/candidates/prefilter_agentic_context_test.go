package candidates_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"weave-os/router/internal/credentials"
	"weave-os/router/internal/router/candidates"
	"weave-os/router/internal/translate"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The agentic turn this test sends: a third-party coding-agent CLI body with a
// large tool catalogue, deep tool_use/tool_result history, a 64000 max_tokens
// and indented JSON, aimed at a model with a one million token window.
const (
	agenticFixtureModel       = "qwen/qwen4-max" // 1,000,000 window, 32,000 max output
	agenticFixtureMaxTokens   = 64000
	agenticFixtureTools       = 360
	agenticFixtureTurns       = 31
	agenticFixtureResultLines = 300
)

// agenticFixtureUpstreamInputTokens is the token count an upstream reports for
// this exact body: measured once with a real BPE tokenizer (tiktoken
// o200k_base) over the compact request JSON, which is the prompt the provider
// builds from system, tools and messages. Re-measure it if the fixture changes.
const agenticFixtureUpstreamInputTokens = 919_487

// fixtureLCG is a tiny deterministic generator, so the fixture body — and with
// it the measured upstream token count — never changes between runs.
type fixtureLCG struct{ state uint64 }

func (r *fixtureLCG) next() uint64 {
	r.state = r.state*6364136223846793005 + 1442695040888963407
	return r.state >> 33
}

func (r *fixtureLCG) intn(n int) int { return int(r.next() % uint64(n)) }

// fixtureWords is ordinary English, so descriptions tokenize the way real
// prompt text does instead of compressing like a tiny vocabulary would.
var fixtureWords = []string{
	"the", "be", "to", "of", "and", "a", "in", "that", "have", "I", "it", "for", "not", "on", "with",
	"he", "as", "you", "do", "at", "this", "but", "his", "by", "from", "they", "we", "say", "her",
	"she", "or", "an", "will", "my", "one", "all", "would", "there", "their", "what", "so", "up",
	"out", "if", "about", "who", "get", "which", "go", "me", "when", "make", "can", "like", "time",
	"no", "just", "him", "know", "take", "people", "into", "year", "your", "good", "some", "could",
	"them", "see", "other", "than", "then", "now", "look", "only", "come", "its", "over", "think",
	"also", "back", "after", "use", "two", "how", "our", "work", "first", "well", "way", "even",
	"new", "want", "because", "any", "these", "give", "day", "most", "us", "man", "find", "here",
	"thing", "tell", "very", "ask", "need", "try", "leave", "call", "last", "long", "great", "little",
	"own", "right", "big", "high", "small", "large", "next", "early", "young", "important", "few",
	"public", "bad", "same", "able", "human", "local", "sure", "better", "economic", "strong",
	"possible", "whole", "free", "military", "true", "federal", "international", "full", "special",
	"easy", "clear", "recent", "certain", "personal", "open", "red", "difficult", "available",
	"likely", "short", "single", "medical", "current", "wrong", "private", "natural", "common",
	"poor", "simple", "various", "close", "dangerous", "router", "dispatch", "candidate", "window",
	"reserve", "estimate", "token", "stream", "provider", "credential", "fallback", "policy",
	"session", "handover", "turn", "context", "prefilter", "eligibility", "billing", "telemetry",
	"proxy", "translate", "catalog", "pin", "model", "prompt", "request", "response", "header",
	"body", "message", "content", "tool", "result", "schema", "property", "description", "required",
	"additional", "object", "array", "string", "number", "boolean", "null", "false", "error",
	"warning", "info", "debug", "trace", "metric", "latency", "throughput", "budget", "quota",
	"limit", "offset", "cursor", "page", "index", "cache", "memory", "disk", "network", "socket",
	"timeout", "retry", "backoff", "jitter", "circuit", "breaker", "queue", "worker", "thread",
	"goroutine", "channel", "mutex", "lock", "atomic", "buffer", "flush", "commit", "rollback",
	"transaction", "snapshot", "replica", "shard", "partition", "leader", "follower", "election",
	"quorum", "consistency", "durability", "isolation", "serializable", "deadlock", "starvation",
	"bottleneck", "saturation", "pressure",
}

var fixtureIdent = []string{
	"router", "dispatch", "candidate", "window", "reserve", "estimate", "token", "stream",
	"provider", "credential", "fallback", "policy", "session", "handover", "turn", "context",
	"prefilter", "eligibility", "billing", "telemetry", "proxy", "translate", "catalog", "pin",
}

func (r *fixtureLCG) ident() string {
	return fixtureIdent[r.intn(len(fixtureIdent))] + fmt.Sprint(r.intn(1000))
}

func (r *fixtureLCG) phrase(words int) string {
	parts := make([]string, 0, words)
	for i := 0; i < words; i++ {
		parts = append(parts, fixtureWords[r.intn(len(fixtureWords))])
	}
	return strings.Join(parts, " ")
}

func (r *fixtureLCG) codeLines(lines int) string {
	var b strings.Builder
	for i := 0; i < lines; i++ {
		name := r.ident()
		fmt.Fprintf(&b, "func (s *Service) %s%d(ctx context.Context, in *%sRequest) (*%sResult, error) {\n", name, i, name, name)
		fmt.Fprintf(&b, "\tif in.MaxTokens > %d {\n\t\treturn nil, fmt.Errorf(\"%s: window exceeded %%d\", in.MaxTokens)\n\t}\n", 1000+r.intn(9000), name)
		fmt.Fprintf(&b, "\tpath := filepath.Join(\"/var/lib/%s\", in.Name)\n", r.ident())
		b.WriteString("\treturn &Result{Path: path, OK: true}, nil\n}\n")
	}
	return b.String()
}

func (r *fixtureLCG) jsonRecords(records int) string {
	var b strings.Builder
	b.WriteString(`{"results":[`)
	for i := 0; i < records; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"id":"%s-%d","score":%d,"path":"/srv/%s/file%d.go","snippet":"%s"}`,
			r.ident(), i, r.intn(100), r.ident(), i, r.phrase(14))
	}
	b.WriteString("]}")
	return b.String()
}

func (r *fixtureLCG) tool(index int) map[string]any {
	properties := map[string]any{}
	for _, name := range []string{"path", "pattern", "limit", "offset", "recursive", "encoding", "include", "exclude", "depth", "glob"} {
		property := map[string]any{"type": "string", "description": r.phrase(22)}
		if name == "encoding" {
			property["enum"] = []string{"utf-8", "latin-1", "ascii"}
		}
		if name == "include" || name == "exclude" {
			// MCP-style nested schema: an array of objects with their own
			// properties, the shape that makes a tool catalogue indentation-heavy.
			property = map[string]any{
				"type":        "array",
				"description": r.phrase(18),
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"field":     map[string]any{"type": "string", "description": r.phrase(12)},
						"operator":  map[string]any{"type": "string", "enum": []string{"eq", "neq", "in", "contains"}},
						"value":     map[string]any{"type": "string", "description": r.phrase(10)},
						"negate":    map[string]any{"type": "boolean", "description": r.phrase(8)},
						"precision": map[string]any{"type": "number", "description": r.phrase(8)},
					},
					"required": []string{"field", "operator", "value"},
				},
			}
		}
		properties[name] = property
	}
	return map[string]any{
		"name":        fmt.Sprintf("tool_%s_%d", r.ident(), index),
		"description": r.phrase(45),
		"input_schema": map[string]any{
			"type":                 "object",
			"properties":           properties,
			"required":             []string{"path", "pattern"},
			"additionalProperties": false,
		},
	}
}

// agenticFixtureBody builds the inbound body: many tools, a long tool_use and
// tool_result history, and the 64000 max_tokens a third-party coding-agent CLI
// sends. It is indented, as such clients often send it.
func agenticFixtureBody() []byte {
	r := &fixtureLCG{state: 2026063}
	tools := make([]map[string]any, 0, agenticFixtureTools)
	for i := 0; i < agenticFixtureTools; i++ {
		tools = append(tools, r.tool(i))
	}

	messages := make([]map[string]any, 0, 2*agenticFixtureTurns+1)
	messages = append(messages, map[string]any{"role": "user", "content": r.phrase(160)})
	for i := 0; i < agenticFixtureTurns; i++ {
		toolName := fmt.Sprintf("tool_%s_%d", r.ident(), r.intn(agenticFixtureTools))
		messages = append(messages, map[string]any{
			"role": "assistant",
			"content": []map[string]any{
				{"type": "text", "text": r.phrase(30)},
				{"type": "tool_use", "id": fmt.Sprintf("toolu_%d", i), "name": toolName, "input": map[string]any{
					"path":    fmt.Sprintf("/srv/%s/file%d.go", r.ident(), i),
					"pattern": r.phrase(8),
					"limit":   100 + r.intn(900),
				}},
			},
		})
		content := r.codeLines(agenticFixtureResultLines)
		if i%2 == 1 {
			content = r.jsonRecords(agenticFixtureResultLines)
		}
		messages = append(messages, map[string]any{
			"role": "user",
			"content": []map[string]any{
				{"type": "tool_result", "tool_use_id": fmt.Sprintf("toolu_%d", i), "content": content},
			},
		})
	}

	body, err := json.MarshalIndent(map[string]any{
		"model":      agenticFixtureModel,
		"max_tokens": agenticFixtureMaxTokens,
		"system":     r.phrase(500),
		"tools":      tools,
		"messages":   messages,
	}, "", "    ")
	if err != nil {
		panic(err)
	}
	return body
}

// TestPrefilterAgenticTurnFitsOneMillionWindow is the regression for issue #63:
// an agentic turn that fits a one-million-token window was rejected as too long
// because the estimate counted raw JSON bytes and the output reserve followed
// the client's max_tokens. The turn must stay eligible, and the estimate the
// router reports must land within 20 percent of what the upstream counts.
func TestPrefilterAgenticTurnFitsOneMillionWindow(t *testing.T) {
	env, err := translate.ParseAnthropic(agenticFixtureBody())
	require.NoError(t, err)

	available := map[string]struct{}{
		agenticFixtureModel: {},
		"claude-haiku-4-5":  {}, // 200K-only, so the turn has a real overflow contrast
	}
	prefiltered := candidates.Prefilter(candidates.PrefilterRequest{
		Envelope:          env,
		RequestedModel:    agenticFixtureModel,
		OutputReserve:     agenticFixtureMaxTokens, // max(8000, client max_tokens)
		Eligibility:       credentials.Eligibility{},
		Available:         available,
		AdvisorExclusions: candidates.AdvisorExclusions(env, available),
	})

	assert.NotContains(t, prefiltered.ContextOverflowed, agenticFixtureModel,
		"a turn that fits a one-million-token window must not be pre-filtered as too long")
	_, excluded := prefiltered.Excluded[agenticFixtureModel]
	assert.False(t, excluded, "the one-million-token model must stay eligible")
	assert.Contains(t, prefiltered.ContextOverflowed, "claude-haiku-4-5",
		"the 200K-only model still overflows this turn")

	require.Positive(t, agenticFixtureUpstreamInputTokens, "the measured upstream token count must be recorded")
	assert.InDelta(t, agenticFixtureUpstreamInputTokens, prefiltered.OverflowEstimate,
		0.20*float64(agenticFixtureUpstreamInputTokens),
		"the reported estimate must stay within 20 percent of the upstream input token count")
}
