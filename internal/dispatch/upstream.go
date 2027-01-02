package dispatch

import (
	"context"
	"net/http"
	"time"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
)

type Upstream struct {
	client            providers.Client
	requireChatOutput bool
}

func NewUpstream(client providers.Client) Upstream {
	return Upstream{client: client}
}

func chatStreamObserverBehindWriters(w http.ResponseWriter) *StreamTerminalObserver {
	for range 16 {
		if stream, ok := w.(*StreamTerminalObserver); ok {
			if stream.protocol == NativeStreamOpenAIChat {
				return stream
			}
			return nil
		}
		unwrapper, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return nil
		}
		next := unwrapper.Unwrap()
		if next == nil || next == w {
			return nil
		}
		w = next
	}
	return nil
}

func (u Upstream) Proxy(ctx context.Context, decision router.Decision, prep providers.PreparedRequest, w http.ResponseWriter, r *http.Request) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sponsor := requestcontext.ChatSponsor(ctx)
	if sponsor != nil && !sponsor.Claim(ctx, decision.Model, decision.Provider) {
		return ErrAuthorizationDenied
	}
	var terminal *StreamTerminalObserver
	if u.requireChatOutput && prep.Endpoint == providers.EndpointChatCompletions {
		if stream := chatStreamObserverBehindWriters(w); stream != nil {
			stream.recoverChatError = true
		} else {
			terminal = NewStreamTerminalObserver(w, NativeNonStreamOpenAIChat)
			w = terminal
		}
	}
	err := u.client.Proxy(ctx, decision, prep, w, r)
	if err == nil && terminal != nil {
		err = terminal.Finalize()
	}
	if sponsor != nil && providers.IsUpstreamRateLimited(err) {
		delay, _ := providers.RetryAfter(err, time.Now())
		sponsor.NoteRateLimit(delay)
	}
	return err
}

func (u Upstream) Passthrough(ctx context.Context, prep providers.PreparedRequest, w http.ResponseWriter, r *http.Request) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if requestcontext.ChatSponsor(ctx) != nil {
		return ErrAuthorizationDenied
	}
	return u.client.Passthrough(ctx, prep, w, r)
}
