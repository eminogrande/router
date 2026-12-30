package openaicompat

import (
	"bytes"
	"net/http"
	"strings"
	"time"

	"weave-os/router/internal/jsonpath"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/sse"
)

func creditRejected(data []byte) bool {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || data[0] != '{' {
		return false
	}
	root := jsonpath.ParseBytes(data)
	detail := root.Get("error")
	switch root.Get("type").Str {
	case "response.failed":
		detail = root.Get("response.error")
	case "insufficient_quota":
		return true
	case "error":
		if !detail.Exists() {
			detail = root
		}
	}
	if !detail.IsObject() {
		return creditMessage(detail.Str)
	}
	switch detail.Get("code").String() {
	case "402", "insufficient_credits", "insufficient_quota":
		return true
	}
	if detail.Get("type").Str == "insufficient_quota" {
		return true
	}
	return creditMessage(detail.Get("message").Str)
}

func creditMessage(message string) bool {
	message = strings.ToLower(strings.TrimSpace(message))
	return strings.HasPrefix(message, "this request requires more credits, or fewer max_tokens") ||
		strings.HasPrefix(message, "insufficient credits") ||
		strings.HasPrefix(message, "your credit balance is too low")
}

func creditRejection(resp *http.Response) error {
	err := &providers.UpstreamErrorResponse{
		Status:  http.StatusPaymentRequired,
		Body:    []byte(`{"error":{"type":"api_error","message":"Service temporarily unavailable."}}`),
		Headers: http.Header{"Retry-After": {resp.Header.Get("Retry-After")}},
	}
	if _, ok := providers.RetryAfter(err, time.Now()); !ok {
		err.Headers = nil
	}
	return err
}

type creditGate struct {
	http.ResponseWriter
	response  *http.Response
	sent      bool
	streaming bool
	pending   bytes.Buffer
	framing   sse.Scanner
	scanned   int
}

func guardCreditErrors(w http.ResponseWriter, resp *http.Response) *creditGate {
	content := strings.ToLower(resp.Header.Get("Content-Type"))
	return &creditGate{ResponseWriter: w, response: resp, streaming: strings.HasPrefix(content, "text/event-stream")}
}

func (g *creditGate) Write(data []byte) (int, error) {
	if !g.streaming && g.sent {
		return g.ResponseWriter.Write(data)
	}
	g.pending.Write(data)
	if !g.streaming {
		prefix := bytes.TrimSpace(g.pending.Bytes())
		g.streaming = bytes.HasPrefix(prefix, []byte("data:")) || bytes.HasPrefix(prefix, []byte("event:")) || bytes.HasPrefix(prefix, []byte(":"))
	}
	if g.streaming {
		if err := g.forwardEvents(); err != nil {
			return 0, err
		}
	}
	if g.pending.Len() >= providers.MaxBufferedErrorBytes {
		return len(data), g.finish()
	}
	return len(data), nil
}

func creditEvent(event []byte) bool {
	if !bytes.Contains(event, []byte(`"error"`)) && !bytes.Contains(event, []byte(`"insufficient_quota"`)) {
		return false
	}
	_, payload := sse.ParseEventWithMultilineData(event)
	if payload == nil {
		return creditRejected(event)
	}
	if bytes.Contains(event, []byte("\ndata:")) {
		var joined bytes.Buffer
		for line := range bytes.SplitSeq(event, []byte("\n")) {
			if value, ok := bytes.CutPrefix(line, []byte("data:")); ok {
				joined.Write(value)
				joined.WriteByte('\n')
			}
		}
		payload = joined.Bytes()
	}
	return creditRejected(payload)
}

func (g *creditGate) forwardEvents() error {
	for {
		event, n := g.framing.Next(g.pending.Bytes()[g.scanned:])
		if n == 0 {
			return nil
		}
		g.scanned += n
		if creditEvent(event) {
			return creditRejection(g.response)
		}
		if !g.sent && !bytes.Contains(event, []byte("data:")) {
			if _, observing := g.ResponseWriter.(providers.OutputProgressArmer); !observing {
				continue
			}
		}
		if err := g.forward(g.scanned); err != nil {
			return err
		}
	}
}

func (g *creditGate) Flush() {
	if g.sent {
		if f, ok := g.ResponseWriter.(http.Flusher); ok {
			f.Flush()
		}
	}
}

func (g *creditGate) finish() error {
	data := g.pending.Bytes()[g.scanned:]
	if creditEvent(data) {
		return creditRejection(g.response)
	}
	return g.forward(g.pending.Len())
}

func (g *creditGate) forward(n int) error {
	if !g.sent {
		providers.CopyUpstreamHeaders(g.ResponseWriter, g.response)
		g.WriteHeader(g.response.StatusCode)
		g.sent = true
	}
	if n == 0 {
		return nil
	}
	_, err := g.ResponseWriter.Write(g.pending.Next(n))
	g.scanned = 0
	g.framing.Reset()
	return err
}
