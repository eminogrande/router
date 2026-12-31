package proxy

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/credentials"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/candidates"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/escalation/floor"
	"weave-os/router/internal/router/policy"
	"weave-os/router/internal/routingpolicy"
	"weave-os/router/internal/subscriptions"
)

var errEntitlementCoolingTarget = errors.New("provider credential in entitlement cooldown")

func entitlementDeploymentPrincipal(client providers.Client) string {
	for client != nil {
		if dp, ok := client.(providers.DeploymentPrincipal); ok {
			return dp.DeploymentPrincipal()
		}
		wrapped, ok := client.(interface{ Unwrap() providers.Client })
		if !ok {
			return ""
		}
		client = wrapped.Unwrap()
	}
	return ""
}

func entitlementBindingForAttempt(provider string, client providers.Client, creds *requestcontext.Credentials, managed bool, accountID string) dispatch.EntitlementBinding {
	if managed {
		var baseURL string
		var secret []byte
		if creds != nil {
			baseURL = creds.BaseURL
			secret = creds.APIKey
		}
		return dispatch.EntitlementBinding{
			Provider:  provider,
			Source:    "managed_subscription",
			AccountID: accountID,
			BaseURL:   baseURL,
			Secret:    secret,
		}
	}
	if creds != nil {
		return dispatch.EntitlementBinding{
			Provider:      provider,
			Source:        creds.Source,
			ExternalKeyID: creds.ExternalKeyID,
			AccountID:     string(creds.AccountID),
			BaseURL:       creds.BaseURL,
			Secret:        creds.APIKey,
		}
	}
	return dispatch.EntitlementBinding{
		Provider:            provider,
		DeploymentPrincipal: entitlementDeploymentPrincipal(client),
	}
}

type entitlementAttempt struct {
	provider  string
	client    providers.Client
	committed bool
	err       error
	managed   bool
	accountID string
}

func observeBypassOutcome(ctx context.Context, s *Service, decision router.Decision, client providers.Client, responseCommitted bool, err error) {
	recordSubscriptionModelOutcome(s, ctx, decision.Provider, decision.Model, err)
	observeEntitlementOutcome(ctx, s, entitlementAttempt{
		provider:  decision.Provider,
		client:    client,
		committed: responseCommitted,
		err:       err,
	})
}

func observeEntitlementOutcome(ctx context.Context, s *Service, attempt entitlementAttempt) {
	if s == nil || s.throttling.Entitlement == nil {
		return
	}
	if attempt.err == nil {
		if !s.throttling.Entitlement.HasEntryForProvider(attempt.provider) {
			return
		}
	} else if attempt.committed || errors.Is(attempt.err, context.Canceled) || !providers.IsUpstreamEntitlementBlocked(attempt.err) {
		return
	}
	binding := entitlementBindingForAttempt(attempt.provider, attempt.client, credentials.CredentialsFromContext(ctx), attempt.managed, attempt.accountID)
	s.throttling.Entitlement.RecordOutcome(ctx, binding, attempt.committed, attempt.err)
}

func entitlementBindingForCheck(ctx context.Context, s *Service, headers http.Header, provider, currentProvider string) (dispatch.EntitlementBinding, bool) {
	if s == nil || s.engine == nil || s.throttling.Entitlement == nil || provider == "" {
		return dispatch.EntitlementBinding{}, false
	}
	subDisabled := credentials.SubscriptionRoutingDisabledForRequest(ctx) || credentials.SubscriptionFundingOutOfPlayForRequest(ctx)
	skip := credentials.Suppression{
		Claude: credentials.ClaudeSubscriptionSuppressed(ctx) || subDisabled,
		Codex:  credentials.CodexSubscriptionSuppressed(ctx) || credentials.CodexChatEndpoint(ctx) || subDisabled,
		Google: subDisabled,
	}
	creds := credentials.Resolve(credentials.RequestFactsFrom(ctx, headers), provider, skip).Credentials
	if creds == nil && headers == nil && provider == currentProvider {
		if carried := credentials.CredentialsFromContext(ctx); carried != nil && carried.Source == requestcontext.SourceClient {
			creds = carried
		}
	}
	if creds == nil {
		if pool, ok := subscriptions.PoolForUpstream(provider); ok &&
			s.supportsSubscriptionTransport(provider) &&
			s.credentials.ManagedSubscriptions != nil &&
			credentials.ManagedSubscriptionEnrolled(ctx, pool) {
			return dispatch.EntitlementBinding{}, false
		}
	}
	var client providers.Client
	if clients := s.Clients(); clients != nil {
		client, _ = clients.Client(provider)
	}
	return entitlementBindingForAttempt(provider, client, creds, false, ""), true
}

func isProviderEntitlementCooling(ctx context.Context, s *Service, headers http.Header, provider, currentProvider string) bool {
	if s == nil || s.throttling.Entitlement == nil || !s.throttling.Entitlement.HasEntryForProvider(provider) {
		return false
	}
	binding, ok := entitlementBindingForCheck(ctx, s, headers, provider, currentProvider)
	if !ok {
		return false
	}
	return s.throttling.Entitlement.IsCooling(ctx, binding)
}

func coolingEntitlementProviders(ctx context.Context, s *Service, headers http.Header, subset map[string]struct{}, currentProvider string) map[string]struct{} {
	if s == nil || s.engine == nil || s.throttling.Entitlement == nil {
		return nil
	}
	if subset == nil {
		if clients := s.Clients(); clients != nil {
			subset = clients.NameSet()
		}
	}
	var cooling map[string]struct{}
	for provider := range subset {
		if isProviderEntitlementCooling(ctx, s, headers, provider, currentProvider) {
			if cooling == nil {
				cooling = make(map[string]struct{})
			}
			cooling[provider] = struct{}{}
		}
	}
	return cooling
}

func withoutEntitlementCooldownProviders(ctx context.Context, s *Service, req router.Request, headers http.Header, forced bool, baseEnabled map[string]struct{}) (map[string]struct{}, bool) {
	if forced || req.ForceModel != "" || len(baseEnabled) < 2 || len(req.GatewayProviders) > 0 || s == nil || s.throttling.Entitlement == nil {
		return baseEnabled, false
	}
	if auth.RoutingPassthroughFrom(ctx) || credentials.SubscriptionAPIOnly(ctx) || credentials.SubscriptionAttemptOnly(ctx) {
		return baseEnabled, false
	}
	cooling := coolingEntitlementProviders(ctx, s, headers, baseEnabled, "")
	if len(cooling) == 0 {
		return baseEnabled, false
	}
	uncooled := candidates.WithoutProviders(baseEnabled, slices.Sorted(maps.Keys(cooling)))
	if len(uncooled) == 0 || !hasEligibleModelOnProviders(s, req, uncooled) {
		return baseEnabled, false
	}
	return uncooled, true
}

func hasEligibleModelOnProviders(s *Service, req router.Request, providersSet map[string]struct{}) bool {
	if len(providersSet) == 0 {
		return false
	}
	for model := range s.routableUniverse() {
		if eligibleModelOnProviders(req, model, providersSet) {
			return true
		}
	}
	for model := range req.CustomBindings {
		if eligibleModelOnProviders(req, model, providersSet) {
			return true
		}
	}
	return false
}

func eligibleModelOnProviders(req router.Request, model string, providersSet map[string]struct{}) bool {
	if _, blocked := req.Candidates.HardFilterViolation(model); blocked ||
		req.Candidates.AutomaticallyExcludes(model) ||
		!catalog.PermittedBy(req.ProductEligibility, model) {
		return false
	}
	bindings := catalog.EnumerateBindingsWithCustom(model, providersSet, req.CustomBindings)
	if req.ImageCount > 0 {
		for _, binding := range bindings {
			if binding.AcceptsImageCount(req.ImageCount) {
				return true
			}
		}
		return false
	}
	return len(bindings) > 0
}

func entitlementPoolEmptyErr(err error) bool {
	return errors.Is(err, policy.ErrNoRoutableModels) ||
		errors.Is(err, policy.ErrNoEligibleArm) ||
		errors.Is(err, router.ErrNoEligibleProvider)
}

func routeWithoutPinWithEntitlementCooldown(
	ctx context.Context,
	s *Service,
	strategy router.Strategy,
	req router.Request,
	res routingpolicy.TurnRoute,
	reqHeaders http.Header,
	forceModelFound bool,
) (routingpolicy.TurnRoute, error) {
	baseEnabled := automaticFundedProviders(ctx, s, req, reqHeaders, forceModelFound)
	filtered, withheld := withoutEntitlementCooldownProviders(ctx, s, req, reqHeaders, forceModelFound, baseEnabled)
	req.EnabledProviders = filtered
	decision, err := s.routeFor(ctx, strategy, req)
	if err != nil && withheld && entitlementPoolEmptyErr(err) {
		req.EnabledProviders = baseEnabled
		decision, err = s.routeFor(ctx, strategy, req)
	}
	if err != nil {
		return res, err
	}
	res.Decision = decision
	res.Fresh = decision
	return res, nil
}

type entitlementProviderScope struct {
	baseEnabled map[string]struct{}
	withheld    bool
}

type entitlementSessionTurnOptions struct {
	escalation *floor.Helper
	facts      floor.Facts
	res        routingpolicy.TurnRoute
	scope      entitlementProviderScope
}

func applyAutomaticEntitlementCooldown(ctx context.Context, s *Service, req *router.Request, headers http.Header, forced bool) entitlementProviderScope {
	baseEnabled := automaticFundedProviders(ctx, s, *req, headers, forced)
	filtered, withheld := withoutEntitlementCooldownProviders(ctx, s, *req, headers, forced, baseEnabled)
	req.EnabledProviders = filtered
	return entitlementProviderScope{baseEnabled: baseEnabled, withheld: withheld}
}

func routeSessionTurnWithEntitlementFallback(
	ctx context.Context,
	s *Service,
	turnInput sessionTurnInput,
	opts entitlementSessionTurnOptions,
) (routingpolicy.TurnRoute, error) {
	out, err := sessionTurnFor(ctx, s, turnInput).RouteEscalated(ctx, opts.escalation, opts.facts, opts.res)
	if err != nil && opts.scope.withheld && entitlementPoolEmptyErr(err) {
		turnInput.req.EnabledProviders = opts.scope.baseEnabled
		return sessionTurnFor(ctx, s, turnInput).RouteEscalated(ctx, opts.escalation, opts.facts, opts.res)
	}
	return out, err
}

func withEntitlementCooldownTargetCheck(ctx context.Context, s *Service, headers http.Header, currentProvider string, checkTarget func(provider string) error) func(provider string) error {
	return func(provider string) error {
		if checkTarget != nil {
			if err := checkTarget(provider); err != nil {
				return err
			}
		}
		if provider != currentProvider && isProviderEntitlementCooling(ctx, s, headers, provider, currentProvider) {
			return errEntitlementCoolingTarget
		}
		return nil
	}
}

type rescueEntitlementWalk struct {
	available          map[string]struct{}
	failed             router.Decision
	order              rescueOrder
	reason             string
	candidateProviders map[string]string
	imageCount         int
	preferredProvider  string
	planProviders      map[string]struct{}
}

func rescueWalkWithEntitlementOrder(ctx context.Context, s *Service, walk rescueEntitlementWalk) []router.Decision {
	providerFor := func(providersSet map[string]struct{}, allowCoolingEndpoints bool) func(id string) (string, bool) {
		return func(id string) (string, bool) {
			if endpoint := walk.order.endpoints[id]; endpoint != "" {
				if _, ok := providersSet[endpoint]; ok || allowCoolingEndpoints {
					return endpoint, true
				}
			}
			return siblingProvider(id, walk.candidateProviders, providersSet, walk.imageCount, catalog.PreferredProviderFor(id, walk.preferredProvider, walk.planProviders))
		}
	}
	excluded := s.rescueExcludedModels(ctx)
	fullProviderFor := providerFor(walk.available, true)
	cooling := coolingEntitlementProviders(ctx, s, nil, walk.available, "")
	if len(cooling) == 0 {
		return s.rescueWalkOrReadmitCooling(ctx, walk.failed, walk.order.models, walk.reason, excluded, fullProviderFor)
	}
	uncooled := candidates.WithoutProviders(walk.available, slices.Sorted(maps.Keys(cooling)))
	uncooledDecisions := s.rescueWalkOrReadmitCooling(ctx, walk.failed, walk.order.models, walk.reason, excluded, providerFor(uncooled, false))
	fullDecisions := s.rescueWalkOrReadmitCooling(ctx, walk.failed, walk.order.models, walk.reason, excluded, fullProviderFor)
	return appendUniqueDecisions(uncooledDecisions, fullDecisions)
}

func appendUniqueDecisions(base, extra []router.Decision) []router.Decision {
	if len(extra) == 0 {
		return base
	}
	seen := make(map[string]struct{}, len(base))
	out := make([]router.Decision, 0, len(base)+len(extra))
	for _, d := range base {
		seen[d.Provider+"\x00"+d.Model] = struct{}{}
		out = append(out, d)
	}
	for _, d := range extra {
		key := d.Provider + "\x00" + d.Model
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, d)
	}
	return out
}

type entitlementRepickRequest struct {
	headers   http.Header
	strategy  router.Strategy
	req       router.Request
	failed    router.Decision
	siblings  []router.Decision
	remaining map[string]struct{}
}

func repickWithEntitlementOrder(ctx context.Context, p rescueRoutingPort, repick entitlementRepickRequest) []router.Decision {
	cooling := coolingEntitlementProviders(ctx, p.s, repick.headers, repick.remaining, "")
	if len(cooling) == 0 {
		return p.repickAuto(ctx, repick.strategy, repick.req, repick.failed, repick.siblings, repick.remaining)
	}
	uncooled := candidates.WithoutProviders(repick.remaining, slices.Sorted(maps.Keys(cooling)))
	if len(uncooled) == 0 {
		return p.repickAuto(ctx, repick.strategy, repick.req, repick.failed, repick.siblings, repick.remaining)
	}
	targets := p.repickAuto(ctx, repick.strategy, repick.req, repick.failed, repick.siblings, uncooled)
	cooled := make(map[string]struct{}, len(cooling))
	for provider := range cooling {
		if _, ok := repick.remaining[provider]; ok {
			cooled[provider] = struct{}{}
		}
	}
	if len(cooled) == 0 {
		return targets
	}
	return appendUniqueDecisions(targets, p.repickAuto(ctx, repick.strategy, repick.req, repick.failed, repick.siblings, cooled))
}
