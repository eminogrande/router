package translate

import (
	"bytes"
	"encoding/json"
	"io"

	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// decodedPromptReference is the encoding/json.Decoder implementation the
// zero-copy scanner replaced; it stays here as the differential oracle.
func decodedPromptReference(body []byte) (decodedPromptStats, bool) {
	var stats decodedPromptStats
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var stack []promptContainer
	for {
		tok, err := dec.Token()
		if err != nil {
			return stats, err == io.EOF
		}
		delim, isDelim := tok.(json.Delim)
		if !isDelim {
			isKey := isPromptKey(&stack)
			addPromptToken(tok, isKey, &stats)
			advancePromptContainer(&stack, isKey)
			continue
		}
		if !closePromptContainer(delim, &stack, &stats) {
			return decodedPromptStats{}, false
		}
	}
}

func TestDecodedPromptMatchesReference(t *testing.T) {
	corpus := decodedPromptCorpus()
	cases := 0
	for _, body := range corpus {
		for prefix := 0; prefix <= len(body); prefix++ {
			cases++
			sub := body[:prefix]
			want, wantOK := decodedPromptReference(sub)
			got, gotOK := decodedPrompt(sub)
			if gotOK != wantOK || got != want {
				t.Fatalf("prefix %d: got (%+v, %v) want (%+v, %v)\nbody: %q", prefix, got, gotOK, want, wantOK, sub)
			}
		}
		cases++
		want, wantOK := decodedPromptReference(body)
		got, gotOK := decodedPrompt(body)
		if gotOK != wantOK || got != want {
			t.Fatalf("whole body: got (%+v, %v) want (%+v, %v)\nbody: %q", got, gotOK, want, wantOK, body)
		}
	}
	if cases < 4000 {
		t.Fatalf("corpus must exercise at least 4000 truncations, got %d", cases)
	}
}

// decodedPromptCorpus is a deterministic spread of the JSON shapes the router
// estimates: real tool-call histories, every escape form, surrogate pairs,
// invalid UTF-8, deep nesting and malformed/truncated bodies.
func decodedPromptCorpus() [][]byte {
	toolOutput := strings.Repeat("ok  weave-os/router/internal/translate 1.2s ", 4)
	var chat []string
	for i := range 12 {
		id := "call_" + strconv.Itoa(i)
		chat = append(chat,
			`{"role":"assistant","content":null,"tool_calls":[{"id":"`+id+`","type":"function","function":{"name":"exec","arguments":"{\"c\":1}"}}]}`,
			`{"role":"tool","tool_call_id":"`+id+`","content":"`+toolOutput+`"}`)
	}
	return [][]byte{
		[]byte(`{"messages":[` + strings.Join(chat, ",") + `]}`),
		[]byte(`{"input":[{"type":"function_call","call_id":"c","name":"exec","arguments":"{}"},{"type":"function_call_output","call_id":"c","output":"ok"}]}`),
		[]byte(`{"a":"\u00e9\ud83d\ude00\ud800\b\f\r\/\\\"\u0000","b":0.0e0,"c":-0,"d":1E-9}`),
		[]byte(`{"a":[1,{"b":"x\ny"},true,null,-1.5e+3],"c":"z"}`),
		[]byte(`[true,305,null,{"nested":[[[]],{"deep":{"deeper":[1,2,3]}}]}]`),
		[]byte(`"plain\t\"\t"`),
		[]byte("\"\xff\xc0\x80\xed\xa0\x80\xe2\x82\xf0\x9f\x98\""),
		[]byte("\"é中文\""),
		[]byte(`{}`), []byte(`[]`), []byte(`0`), []byte(`01`), []byte(`1 2`), []byte(`{} {}`),
		[]byte(`{"a":1,}`), []byte(`[1,]`), []byte(`[1 2]`), []byte(`{"a" 1}`), []byte(`{"a":}`),
		[]byte(`nul`), []byte(`tru`), []byte(`-`), []byte(`1.`), []byte(`1e`), []byte(`+1`), []byte(`--1`),
		[]byte(`1.5.5`), []byte(`1e1e1`), []byte(`1,2`), []byte(`1:2`), []byte(`1]`), []byte(`1}`),
		[]byte(`"unterminated`), []byte(`"\uZZZZ"`), []byte(`"\x"`), []byte(`"a\u00"`), []byte(`{`), []byte(`{"a":`), []byte(`[1,2`), []byte(`"}"`), []byte(``),
		[]byte(strings.Repeat("[", 64) + strings.Repeat("]", 64)),
		[]byte(strings.Repeat("{", 8) + strings.Repeat("}", 8)),
	}
}

func TestDecodedPromptDoesNotCopyTheBody(t *testing.T) {
	output := strings.Repeat("ok  weave-os/router/internal/translate 1.2s ", 1<<10)
	var chat []string
	for i := range 40 {
		id := "call_" + strconv.Itoa(i)
		chat = append(chat,
			`{"role":"assistant","content":null,"tool_calls":[{"id":"`+id+`","type":"function","function":{"name":"exec","arguments":"{\"c\":1}"}}]}`,
			`{"role":"tool","tool_call_id":"`+id+`","content":"`+output+`"}`)
	}
	body := []byte(`{"messages":[` + strings.Join(chat, ",") + `]}`)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if _, ok := decodedPrompt(body); !ok {
		t.Fatal("body must decode")
	}
	runtime.ReadMemStats(&after)
	assert.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(len(body)/4), "decodedPrompt must not materialize the history")
}

func TestDecodedPromptRejectsMalformedBodies(t *testing.T) {
	for _, body := range []string{`{"a":1,}`, `[1,]`, `nul`, `tru`, `{,}`, `[1 2]`, `{"a" 1}`, `{"a":}`, `{1:2}`, `]`, `}`, `1,2`, `1:2`, `1]`, `1}`, `"unterminated`, `-`, `1.`, `1e`, `+1`, `--1`, `1.5.5`, `1e1e1`, `01.`, `"\uZZZZ"`, `"\x"`} {
		if _, ok := decodedPrompt([]byte(body)); ok {
			t.Errorf("expected %q to be rejected", body)
		}
	}
	for _, body := range []string{``, `0`, `-1.5e+3`, `true`, `null`, `{"a":[1,{"b":null}]}`, ` "x" `, `"\ud800"`, `01`, `1 2`, `{} {}`, `[] []`, `{"a":`, `[1,2`, `{`, `"}"`, `"/"`} {
		if _, ok := decodedPrompt([]byte(body)); !ok {
			t.Errorf("expected %q to decode", body)
		}
	}
}

// The token-based helpers below mirror what encoding/json hands back, so the
// oracle in decodedPromptReference stays byte-accurate.

func addPromptToken(tok json.Token, isKey bool, stats *decodedPromptStats) {
	if s, isString := tok.(string); isString {
		if isKey {
			stats.keyBytes += len(s)
		} else {
			stats.contentBytes += len(s)
		}
		stats.escapeBytes += jsonEscapedBytes(s)
		return
	}
	stats.contentBytes += promptLiteralBytes(tok)
	stats.structuralTokens += literalStructuralTokens
}

func promptLiteralBytes(tok json.Token) int {
	switch v := tok.(type) {
	case json.Number:
		return len(v.String())
	case bool:
		if v {
			return len("true")
		}
		return len("false")
	case nil:
		return len("null")
	default:
		return 0
	}
}

func jsonEscapedBytes(s string) int {
	extra := 0
	for i := 0; i < len(s); i++ {
		if c := s[i]; c == '"' || c == '\\' || c < 0x20 {
			extra++
		}
	}
	return extra
}
