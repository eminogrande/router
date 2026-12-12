package dispatch

import (
	"sync"
	"time"
)

const DefaultProviderCooldownSeconds = 120

type ProviderCooldowns struct {
	seconds int

	mu    sync.Mutex
	until map[string]time.Time
}

func NewProviderCooldowns(seconds int) *ProviderCooldowns {
	return &ProviderCooldowns{seconds: seconds, until: make(map[string]time.Time)}
}

func (c *ProviderCooldowns) Window() time.Duration {
	if c == nil || c.seconds < 1 {
		return 0
	}
	return time.Duration(c.seconds) * time.Second
}

func (c *ProviderCooldowns) Record(provider string, now time.Time) bool {
	window := c.Window()
	if provider == "" || window <= 0 {
		return false
	}
	until := now.Add(window)
	c.mu.Lock()
	defer c.mu.Unlock()
	if current, found := c.until[provider]; found && current.After(until) {
		until = current
	} else {
		c.until[provider] = until
	}
	return true
}

func (c *ProviderCooldowns) Cooling(provider string, now time.Time) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.until[provider].After(now)
}

func (c *ProviderCooldowns) Active(now time.Time) map[string]struct{} {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var active map[string]struct{}
	for provider, until := range c.until {
		if !until.After(now) {
			delete(c.until, provider)
			continue
		}
		if active == nil {
			active = make(map[string]struct{}, len(c.until))
		}
		active[provider] = struct{}{}
	}
	return active
}
