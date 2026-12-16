package requestcontext

import (
	"context"
	"slices"
	"sync/atomic"
	"time"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/router/catalog"
)

type ChatSponsorship struct {
	models     []string
	claimed    atomic.Bool
	retryNanos atomic.Int64
}

func WithChatSponsor(ctx context.Context, models []string) context.Context {
	id := ClientIdentityFrom(ctx)
	id.sponsor = &ChatSponsorship{models: slices.Clone(models)}
	return WithClientIdentity(ctx, id)
}

func ChatSponsor(ctx context.Context) *ChatSponsorship {
	return ClientIdentityFrom(ctx).sponsor
}

func (s *ChatSponsorship) Models() []string { return slices.Clone(s.models) }

func (s *ChatSponsorship) Provider() string { return providers.ProviderCodeFastUnlimitedOpenAI }

func (s *ChatSponsorship) Allows(model, provider string) bool {
	binding, known := catalog.BindingFor(model, provider)
	return known && provider == s.Provider() && binding.CodeFastIncluded && slices.Contains(s.models, model)
}

func (s *ChatSponsorship) NoteRateLimit(delay time.Duration) {
	if delay <= 0 {
		delay = 2 * time.Second
	}
	s.retryNanos.Store(int64(min(delay, time.Hour)))
}

func (s *ChatSponsorship) RetryAfter() time.Duration { return time.Duration(s.retryNanos.Load()) }

func (s *ChatSponsorship) Claim(ctx context.Context, model, provider string) bool {
	return s.Allows(model, provider) && CredentialsFromContext(ctx) == nil && s.claimed.CompareAndSwap(false, true)
}
