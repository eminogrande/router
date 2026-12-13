package paymentedge

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

type WalletReader interface {
	PaidWallet(context.Context, string) (PaidWallet, bool, error)
}

const (
	walletChallengeCookie = "__Host-router-sign-in"
	walletSessionCookie   = "__Host-router-wallet"
	walletSessionLimit    = 4096
)

type walletLogin struct {
	address, message string
	expires          time.Time
}

type walletAccounts struct {
	reader    WalletReader
	contracts ContractVerifier
	origin    string
	limit     chatLimit
	mu        sync.Mutex
	sessions  map[string]walletLogin
}

func RegisterAccountRoutes(engine *gin.Engine, reader WalletReader, origin string, contracts ContractVerifier) {
	a := &walletAccounts{reader: reader, origin: origin, contracts: contracts, sessions: make(map[string]walletLogin)}
	group := engine.Group("/v1/account", func(c *gin.Context) {
		c.Header("Cache-Control", "private, no-store")
		r := c.Request
		from := r.Header.Get("Origin")
		if "https://"+r.Host != origin || (from != origin && (from != "" || r.Method != http.MethodGet)) {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		if r.Method == http.MethodPost {
			t, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if err != nil || t != "application/json" {
				c.AbortWithStatus(http.StatusUnsupportedMediaType)
				return
			}
			r.Body = http.MaxBytesReader(c.Writer, r.Body, 10<<10)
		}
	})
	group.POST("/challenge", a.challenge)
	group.POST("/session", a.signIn)
	group.GET("", a.self)
	group.DELETE("/session", a.signOut)
}

func walletCookie(c *gin.Context, name, value string, ttl time.Duration) {
	http.SetCookie(c.Writer, &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: int(ttl / time.Second), Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
}

func (a *walletAccounts) issue(c *gin.Context, name, address, message string, ttl time.Duration) bool {
	now := time.Now()
	token := rand.Text()
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.sessions) >= walletSessionLimit {
		for key, entry := range a.sessions {
			if !now.Before(entry.expires) {
				delete(a.sessions, key)
			}
		}
		if len(a.sessions) >= walletSessionLimit {
			c.AbortWithStatus(http.StatusTooManyRequests)
			return false
		}
	}
	a.sessions[token] = walletLogin{address: address, message: message, expires: now.Add(ttl)}
	walletCookie(c, name, token, ttl)
	return true
}

func (a *walletAccounts) read(c *gin.Context, name string, consume bool) walletLogin {
	cookie, err := c.Request.Cookie(name)
	if err != nil {
		return walletLogin{}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	entry := a.sessions[cookie.Value]
	if (entry.message != "") != (name == walletChallengeCookie) {
		return walletLogin{}
	}
	if consume || !time.Now().Before(entry.expires) {
		delete(a.sessions, cookie.Value)
		walletCookie(c, name, "", -time.Second)
	}
	if !time.Now().Before(entry.expires) {
		return walletLogin{}
	}
	return entry
}

func (a *walletAccounts) challenge(c *gin.Context) {
	if !a.limit.allow(c.Request.RemoteAddr) {
		c.Header("Retry-After", "60")
		c.AbortWithStatus(http.StatusTooManyRequests)
		return
	}
	var input struct {
		Address string `json:"address"`
	}
	err := decodeOneJSON(c.Request.Body, &input)
	address, ok := normalizePayer(input.Address)
	if err != nil || !ok || address == "0x"+strings.Repeat("0", 40) {
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}
	a.read(c, walletChallengeCookie, true)
	const ttl = 3 * time.Minute
	msg := signInMessage(a.origin, address, time.Now().UTC(), ttl)
	if a.issue(c, walletChallengeCookie, address, msg, ttl) {
		c.JSON(http.StatusOK, gin.H{"message": msg})
	}
}

func (a *walletAccounts) signIn(c *gin.Context) {
	challenge := a.read(c, walletChallengeCookie, true)
	var input struct {
		Signature string `json:"signature"`
	}
	if challenge.message == "" || decodeOneJSON(c.Request.Body, &input) != nil || !strings.HasPrefix(input.Signature, "0x") {
		c.AbortWithStatus(http.StatusUnauthorized)
		return
	}
	sig, err := hex.DecodeString(input.Signature[2:])
	if err != nil || len(sig) == 0 || len(sig) > 4096 {
		c.AbortWithStatus(http.StatusUnauthorized)
		return
	}
	verified, err := verifyWallet(c.Request.Context(), a.contracts, challenge, sig)
	if err != nil {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	if !verified || !time.Now().Before(challenge.expires) {
		c.AbortWithStatus(http.StatusUnauthorized)
		return
	}
	a.read(c, walletSessionCookie, true)
	if a.issue(c, walletSessionCookie, challenge.address, "", 15*time.Minute) {
		a.summary(c, challenge.address)
	}
}

func (a *walletAccounts) self(c *gin.Context) {
	entry := a.read(c, walletSessionCookie, false)
	if entry.address == "" {
		c.AbortWithStatus(http.StatusUnauthorized)
		return
	}
	a.summary(c, entry.address)
}

func (a *walletAccounts) summary(c *gin.Context, address string) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
	defer cancel()
	wallet, found, err := a.reader.PaidWallet(ctx, address)
	if err != nil || (found && wallet.Address != address) {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	var last *time.Time
	if found {
		utc := wallet.LastPaid.UTC()
		last = &utc
	}
	c.JSON(http.StatusOK, gin.H{"address": address, "payments": wallet.Payments, "last_paid": last})
}

func (a *walletAccounts) signOut(c *gin.Context) {
	a.read(c, walletChallengeCookie, true)
	a.read(c, walletSessionCookie, true)
	c.Status(http.StatusNoContent)
}
