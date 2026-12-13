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
	client providers.Client
}

func NewUpstream(client providers.Client) Upstream {
	return Upstream{client: client}
}

func (u Upstream) Proxy(ctx context.Context, decision router.Decision, prep providers.PreparedRequest, w http.ResponseWriter, r *http.Request) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sponsor := requestcontext.ChatSponsor(ctx)
	if sponsor != nil && !sponsor.Claim(ctx, decision.Model, decision.Provider) {
		return ErrAuthorizationDenied
	}
	err := u.client.Proxy(ctx, decision, prep, w, r)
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
