package proxy

import (
	"log/slog"
	"net/http"

	"weave-os/router/internal/ingress"
	"weave-os/router/internal/sse"
	"weave-os/router/internal/translate"
)

func startStreamPrime(w http.ResponseWriter, streaming bool, frame []byte, formats ingress.Formats) *sse.PrimeWriter {
	if !streaming || formats.PrimeDelay <= 0 {
		return nil
	}
	prime := sse.NewPrimeWriter(w, frame, formats.PrimeDelay, formats.Keepalive)
	if prime == nil {
		return nil
	}
	prime.Start()
	return prime
}

func startChatStreamPrime(w http.ResponseWriter, streaming bool, formats ingress.Formats) *sse.PrimeWriter {
	if rw, ok := w.(*translate.ResponsesWriter); ok {
		var prime *sse.PrimeWriter
		rw.WrapInner(func(inner http.ResponseWriter) http.ResponseWriter {
			prime = startStreamPrime(inner, streaming, ingress.OpenAIPingFrame, formats)
			if prime == nil {
				return inner
			}
			return prime
		})
		return prime
	}
	return startStreamPrime(w, streaming, ingress.OpenAIPingFrame, formats)
}

func noteResponsesStreamCommitted(rw *translate.ResponsesWriter, prime *sse.PrimeWriter) {
	if rw != nil && prime.Primed() {
		rw.MarkInnerStreamCommitted()
	}
}

func noteStreamPrime(log *slog.Logger, prime *sse.PrimeWriter, formats ingress.Formats) {
	if prime == nil || !prime.Primed() {
		return
	}
	log.Info("Streaming turn primed with an early keepalive", "prime_delay_ms", formats.PrimeDelay.Milliseconds())
}

func flushPrimedRefusal(prime *sse.PrimeWriter, sink http.ResponseWriter, emit func(http.ResponseWriter, error) error, err error) {
	if prime == nil || emit == nil || err == nil {
		return
	}
	prime.Close()
	if !prime.Primed() {
		return
	}
	_ = emit(sink, err)
}
