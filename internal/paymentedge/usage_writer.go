package paymentedge

import (
	"bytes"
	"net/http"
	"strconv"
	"strings"
	"time"

	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/sse"
	"weave-os/router/internal/usage"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const maxSniffedBodyBytes = 2 << 20

type usageWriter struct {
	gin.ResponseWriter
	facts   usage.Facts
	stream  bool
	decided bool
	pending bytes.Buffer
	framing sse.Scanner
	body    bytes.Buffer
}

func (w *usageWriter) Write(p []byte) (int, error) {
	w.sniff(p)
	return w.ResponseWriter.Write(p)
}

func (w *usageWriter) WriteString(s string) (int, error) {
	return w.Write([]byte(s))
}

func (w *usageWriter) sniff(p []byte) {
	if !w.decided {
		w.decided = true
		w.stream = strings.HasPrefix(w.Header().Get("Content-Type"), "text/event-stream")
	}
	if w.stream {
		w.pending.Write(p)
		for {
			event, consumed := w.framing.Next(w.pending.Bytes())
			if consumed == 0 {
				break
			}
			w.observeEvent(event)
			w.pending.Next(consumed)
		}
		return
	}
	if w.body.Len() < maxSniffedBodyBytes {
		remaining := maxSniffedBodyBytes - w.body.Len()
		if len(p) > remaining {
			p = p[:remaining]
		}
		w.body.Write(p)
	}
}

func (w *usageWriter) observeEvent(event []byte) {
	eventType, data := sse.ParseEvent(event)
	switch string(eventType) {
	case "message_start":
		w.facts.Merge(usage.ParseAnthropic(gjson.GetBytes(data, "message.usage")))
	case "message_delta":
		w.facts.Merge(usage.ParseAnthropic(gjson.GetBytes(data, "usage")))
	default:
		w.observeJSON(data)
	}
}

func (w *usageWriter) observeJSON(data []byte) {
	if object := gjson.GetBytes(data, "usage"); object.IsObject() {
		if object.Get("input_tokens").Exists() {
			w.facts.Merge(usage.ParseAnthropic(object))
		} else {
			w.facts.Merge(usage.ParseOpenAI(object))
		}
	}
	if object := gjson.GetBytes(data, "response.usage"); object.IsObject() {
		w.facts.Merge(usage.ParseOpenAI(object))
	}
	if object := gjson.GetBytes(data, "usageMetadata"); object.IsObject() {
		w.facts.Merge(usage.ParseGemini(object))
	}
}

func (w *usageWriter) finish() {
	if !w.stream && w.body.Len() > 0 {
		w.observeJSON(w.body.Bytes())
	}
}

func (w *usageWriter) turn(status int, header http.Header) AccountTurn {
	w.finish()
	cost, _ := strconv.ParseFloat(header.Get(requestcontext.HeaderRouterCostUSD), 64)
	return AccountTurn{
		Time:         time.Now().UTC(),
		Model:        header.Get(requestcontext.HeaderRouterModel),
		Provider:     header.Get(requestcontext.HeaderRouterProvider),
		InputTokens:  int64(w.facts.Input.Value),
		OutputTokens: int64(w.facts.Output.Value),
		CostUSD:      cost,
		ErrorClass:   errorClassForStatus(status),
		Status:       status,
	}
}

func errorClassForStatus(status int) string {
	switch {
	case status < 400:
		return ""
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return "unauthorized"
	case status == http.StatusPaymentRequired:
		return "payment_required"
	case status == http.StatusTooManyRequests:
		return "rate_limited"
	case status < 500:
		return "client_error"
	default:
		return "upstream_error"
	}
}
