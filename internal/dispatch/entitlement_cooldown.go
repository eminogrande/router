package dispatch

import (
	"context"
	"errors"
	"hash/maphash"
	"maps"
	"sync"
	"time"

	"weave-os/router/internal/observability"
	"weave-os/router/internal/providers"
)

const DefaultEntitlementCooldown = 5 * time.Minute

const defaultEntitlementCredentialSource = "deployment"

type EntitlementBinding struct {
	Provider            string
	Source              string
	DeploymentPrincipal string
	ExternalKeyID       string
	AccountID           string
	BaseURL             string
	Secret              []byte
}

type entitlementCooldownKey struct {
	provider string
	source   string
	credHash uint64
}

type entitlementCooldownEntry struct {
	expiresAt time.Time
	source    string
}

type EntitlementCooldown struct {
	mu      sync.Mutex
	seed    maphash.Seed
	now     func() time.Time
	ttl     time.Duration
	entries map[entitlementCooldownKey]entitlementCooldownEntry
}

func NewEntitlementCooldown(now func() time.Time, ttl time.Duration) *EntitlementCooldown {
	return &EntitlementCooldown{
		seed:    maphash.MakeSeed(),
		now:     now,
		ttl:     ttl,
		entries: make(map[entitlementCooldownKey]entitlementCooldownEntry),
	}
}

func (c *EntitlementCooldown) currentTime() time.Time {
	if c != nil && c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *EntitlementCooldown) duration() time.Duration {
	if c != nil && c.ttl > 0 {
		return c.ttl
	}
	return DefaultEntitlementCooldown
}

func (c *EntitlementCooldown) initLocked() {
	if c.entries == nil {
		c.seed = maphash.MakeSeed()
		c.entries = make(map[entitlementCooldownKey]entitlementCooldownEntry)
	}
}

func (c *EntitlementCooldown) hashKeyLocked(b EntitlementBinding) (entitlementCooldownKey, string) {
	source := b.Source
	if source == "" {
		source = defaultEntitlementCredentialSource
	}
	var h maphash.Hash
	h.SetSeed(c.seed)
	writeHashField(&h, b.Provider)
	writeHashField(&h, source)
	if source == defaultEntitlementCredentialSource {
		writeHashField(&h, b.DeploymentPrincipal)
	} else {
		writeHashField(&h, b.ExternalKeyID)
		writeHashField(&h, b.AccountID)
		writeHashField(&h, b.BaseURL)
		_, _ = h.Write(b.Secret)
	}
	return entitlementCooldownKey{
		provider: b.Provider,
		source:   source,
		credHash: h.Sum64(),
	}, source
}

func writeHashField(h *maphash.Hash, s string) {
	_, _ = h.WriteString(s)
	_ = h.WriteByte(0)
}

func (c *EntitlementCooldown) HasEntryForProvider(provider string) bool {
	if c == nil || provider == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for key := range c.entries {
		if key.provider == provider {
			return true
		}
	}
	return false
}

func (c *EntitlementCooldown) IsCooling(ctx context.Context, b EntitlementBinding) bool {
	if c == nil || b.Provider == "" {
		return false
	}
	now := c.currentTime()
	c.mu.Lock()
	c.initLocked()
	key, source := c.hashKeyLocked(b)
	entry, ok := c.entries[key]
	if !ok {
		c.mu.Unlock()
		return false
	}
	if now.Before(entry.expiresAt) {
		c.mu.Unlock()
		return true
	}
	delete(c.entries, key)
	c.mu.Unlock()
	observability.FromContext(ctx).Warn("Provider credential clearing entitlement cooldown",
		"provider", b.Provider,
		"credential_source", source,
		"reason", "expired",
	)
	return false
}

func (c *EntitlementCooldown) RecordOutcome(ctx context.Context, b EntitlementBinding, committed bool, err error) {
	if c == nil || b.Provider == "" {
		return
	}
	if err == nil {
		c.clear(ctx, b)
		return
	}
	if committed || errors.Is(err, context.Canceled) || !providers.IsUpstreamEntitlementBlocked(err) {
		return
	}
	c.enter(ctx, b, err)
}

func (c *EntitlementCooldown) enter(ctx context.Context, b EntitlementBinding, err error) {
	now := c.currentTime()
	ttl := c.duration()
	until := now.Add(ttl)

	c.mu.Lock()
	c.initLocked()
	if len(c.entries) >= 256 {
		maps.DeleteFunc(c.entries, func(_ entitlementCooldownKey, entry entitlementCooldownEntry) bool {
			return !entry.expiresAt.After(now)
		})
	}
	key, source := c.hashKeyLocked(b)
	prev, exists := c.entries[key]
	newlyCooling := !exists || !prev.expiresAt.After(now)
	c.entries[key] = entitlementCooldownEntry{expiresAt: until, source: source}
	c.mu.Unlock()

	if newlyCooling {
		observability.FromContext(ctx).Warn("Provider credential entering entitlement cooldown",
			"provider", b.Provider,
			"credential_source", source,
			"reason", "entitlement_blocked",
			"status", providers.UpstreamStatus(err),
			"cooldown_seconds", int(ttl.Seconds()),
		)
	}
}

func (c *EntitlementCooldown) clear(ctx context.Context, b EntitlementBinding) {
	now := c.currentTime()

	c.mu.Lock()
	c.initLocked()
	key, source := c.hashKeyLocked(b)
	prev, ok := c.entries[key]
	if !ok {
		c.mu.Unlock()
		return
	}
	delete(c.entries, key)
	c.mu.Unlock()

	reason := "healthy_response"
	if !now.Before(prev.expiresAt) {
		reason = "expired"
	}
	observability.FromContext(ctx).Warn("Provider credential clearing entitlement cooldown",
		"provider", b.Provider,
		"credential_source", source,
		"reason", reason,
	)
}
