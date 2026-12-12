package proxy

import (
	"log/slog"
	"net/http"

	"weave-os/router/internal/ingress"
	"weave-os/router/internal/sse"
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

func noteStreamPrime(log *slog.Logger, prime *sse.PrimeWriter, formats ingress.Formats) {
	if prime == nil || !prime.Primed() {
		return
	}
	log.Info("Streaming turn primed with an early keepalive", "prime_delay_ms", formats.PrimeDelay.Milliseconds())
}
