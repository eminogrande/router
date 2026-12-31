package paymentedge

import (
	"crypto/sha256"
	"sync"
	"time"

	lru "github.com/hashicorp/golang-lru/v2"
)

const (
	verifiedKeyTTL      = 30 * time.Second
	verifiedKeyCapacity = 4096
)

type verifiedKeyEntry struct {
	token     Token
	expiresAt time.Time
}

type verifiedKeyCache struct {
	mu      sync.Mutex
	now     func() time.Time
	ttl     time.Duration
	entries *lru.Cache[[sha256.Size]byte, verifiedKeyEntry]
}

func newVerifiedKeyCache(ttl time.Duration, capacity int, now func() time.Time) *verifiedKeyCache {
	if ttl <= 0 {
		ttl = verifiedKeyTTL
	}
	if capacity <= 0 {
		capacity = verifiedKeyCapacity
	}
	if now == nil {
		now = time.Now
	}
	entries, err := lru.New[[sha256.Size]byte, verifiedKeyEntry](capacity)
	if err != nil {
		panic("verified key cache requires a positive capacity")
	}
	return &verifiedKeyCache{now: now, ttl: ttl, entries: entries}
}

func (c *verifiedKeyCache) remember(token string, record Token) {
	if c == nil || record.RevokedAt != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries.Add(tokenHash(token), verifiedKeyEntry{token: record, expiresAt: c.now().Add(c.ttl)})
}

func (c *verifiedKeyCache) lookup(token string) (Token, bool) {
	if c == nil {
		return Token{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries.Get(tokenHash(token))
	if !ok {
		return Token{}, false
	}
	if !c.now().Before(entry.expiresAt) || entry.token.RevokedAt != nil {
		c.entries.Remove(tokenHash(token))
		return Token{}, false
	}
	return entry.token, true
}

func (c *verifiedKeyCache) forget(token string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries.Remove(tokenHash(token))
}
