package provideraccounts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"weave-os/router/internal/telemetry/turnrecord"
)

const (
	cacheTTL         = 5 * time.Minute
	probeTimeout     = 4 * time.Second
	maxResponseBytes = 1 << 20
	modelsPath       = "models"
	recentTurnLimit  = 100
	codexProvider    = "codex"
	codexAccount     = "codex_subscription"
	codexBaseHost    = "chatgpt.com"
)

type Usage struct {
	Requests      int64   `json:"requests"`
	Tokens        int64   `json:"tokens"`
	EstimatedCost float64 `json:"estimated_cost"`
	ShareOfTotal  float64 `json:"share_of_total"`
}

type Health struct {
	Result     string     `json:"result"`
	CheckedAt  *time.Time `json:"checked_at"`
	ErrorClass string     `json:"error_class,omitempty"`
}

type Credits struct {
	Status             string   `json:"status"`
	Remaining          *float64 `json:"remaining,omitempty"`
	Currency           string   `json:"currency,omitempty"`
	AllowanceRemaining *float64 `json:"allowance_remaining_percent,omitempty"`
	ErrorClass         string   `json:"error_class,omitempty"`
}

type RecentTurn struct {
	Timestamp      time.Time `json:"timestamp"`
	RequestID      string    `json:"request_id"`
	RequestedModel string    `json:"requested_model"`
	Model          string    `json:"model"`
	Provider       string    `json:"provider"`
}

type Account struct {
	Provider   string  `json:"provider"`
	BaseHost   string  `json:"base_host"`
	Configured bool    `json:"configured"`
	Health     Health  `json:"health"`
	Credits    Credits `json:"credits"`
	Usage24H   Usage   `json:"usage_24h"`
	Usage7D    Usage   `json:"usage_7d"`
}

type Response struct {
	Accounts    []Account    `json:"accounts"`
	RecentTurns []RecentTurn `json:"recent_turns"`
}

type Source interface {
	ProviderAccountUsage(context.Context, time.Time, time.Time) ([]turnrecord.ProviderUsage, error)
	ProviderAccountRecentTurns(context.Context, time.Time, time.Time, int32) ([]turnrecord.ProviderRecentTurn, error)
	MetricsSubscriptionPool(context.Context, string, time.Time, time.Time) ([]turnrecord.TelemetrySubscriptionSeat, error)
}

type Config struct {
	Provider   string
	BaseURL    string
	APIKey     string
	CreditPath string
}

type Settings struct {
	Accounts             []Config
	SubscriptionProvider string
}

type probe struct {
	Health  Health
	Credits Credits
}

type cachedProbe struct {
	value     probe
	expiresAt time.Time
}

type Service struct {
	source   Source
	settings Settings
	client   *http.Client
	now      func() time.Time
	mu       sync.Mutex
	cache    map[string]cachedProbe
}

func New(source Source, settings Settings, client *http.Client, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{source: source, settings: settings, client: client, now: now, cache: make(map[string]cachedProbe)}
}

func (s *Service) Get(ctx context.Context) (Response, error) {
	now := s.now()
	usage24, usage7, recent, seats, err := s.readUsage(ctx, now)
	if err != nil {
		return Response{}, err
	}
	total24 := totalCost(usage24)
	total7 := totalCost(usage7)
	probes := s.probeAll(ctx)
	accounts := make([]Account, 0, len(s.settings.Accounts)+1)
	for _, cfg := range s.settings.Accounts {
		result := probes[cfg.Provider]
		accounts = append(accounts, Account{
			Provider:   cfg.Provider,
			BaseHost:   baseHost(cfg.BaseURL),
			Configured: cfg.APIKey != "" && cfg.BaseURL != "",
			Health:     result.Health,
			Credits:    result.Credits,
			Usage24H:   usageFor(usage24, cfg.Provider, false, total24),
			Usage7D:    usageFor(usage7, cfg.Provider, false, total7),
		})
	}
	if account, ok := s.subscriptionAccount(seats, usage24, usage7, total24, total7); ok {
		accounts = append(accounts, account)
	}
	turns := make([]RecentTurn, 0, len(recent))
	for _, row := range recent {
		turns = append(turns, RecentTurn{
			Timestamp:      row.Timestamp,
			RequestID:      row.RequestID,
			RequestedModel: row.RequestedModel,
			Model:          row.Model,
			Provider:       row.Provider,
		})
	}
	return Response{Accounts: accounts, RecentTurns: turns}, nil
}

func (s *Service) readUsage(ctx context.Context, now time.Time) ([]turnrecord.ProviderUsage, []turnrecord.ProviderUsage, []turnrecord.ProviderRecentTurn, []turnrecord.TelemetrySubscriptionSeat, error) {
	if s.source == nil {
		return nil, nil, nil, nil, nil
	}
	usage24, err := s.source.ProviderAccountUsage(ctx, now.Add(-24*time.Hour), now)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	usage7, err := s.source.ProviderAccountUsage(ctx, now.Add(-7*24*time.Hour), now)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	recent, err := s.source.ProviderAccountRecentTurns(ctx, now.Add(-7*24*time.Hour), now, recentTurnLimit)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	seats, err := s.source.MetricsSubscriptionPool(ctx, "", now.Add(-7*24*time.Hour), now.Add(-8*24*time.Hour))
	return usage24, usage7, recent, seats, err
}

func (s *Service) probeAll(ctx context.Context) map[string]probe {
	results := make(map[string]probe, len(s.settings.Accounts))
	var mu sync.Mutex
	var group sync.WaitGroup
	for _, cfg := range s.settings.Accounts {
		group.Add(1)
		go func() {
			defer group.Done()
			result := s.probe(ctx, cfg)
			mu.Lock()
			results[cfg.Provider] = result
			mu.Unlock()
		}()
	}
	group.Wait()
	return results
}

func (s *Service) probe(ctx context.Context, cfg Config) probe {
	if cfg.APIKey == "" || cfg.BaseURL == "" {
		return probe{
			Health:  Health{Result: "unknown", ErrorClass: "not_configured"},
			Credits: Credits{Status: "unknown", ErrorClass: "not_configured"},
		}
	}
	now := s.now()
	s.mu.Lock()
	cached, ok := s.cache[cfg.Provider]
	s.mu.Unlock()
	if ok && now.Before(cached.expiresAt) {
		return cached.value
	}
	value := s.fetchProbe(ctx, cfg, now)
	s.mu.Lock()
	s.cache[cfg.Provider] = cachedProbe{value: value, expiresAt: now.Add(cacheTTL)}
	s.mu.Unlock()
	return value
}

func (s *Service) fetchProbe(ctx context.Context, cfg Config, now time.Time) probe {
	health := Health{Result: "unknown", CheckedAt: &now}
	if _, class := s.get(ctx, cfg, modelsPath); class != "" {
		health.Result = "error"
		health.ErrorClass = class
	} else {
		health.Result = "ok"
	}
	credits := Credits{Status: "unknown", ErrorClass: "not_exposed"}
	if cfg.CreditPath != "" {
		credits = s.fetchCredits(ctx, cfg)
	}
	return probe{Health: health, Credits: credits}
}

func (s *Service) fetchCredits(ctx context.Context, cfg Config) Credits {
	body, class := s.get(ctx, cfg, cfg.CreditPath)
	if class != "" {
		return Credits{Status: "unknown", ErrorClass: class}
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return Credits{Status: "unknown", ErrorClass: "invalid_response"}
	}
	remaining, ok := creditRemaining(payload)
	if !ok {
		return Credits{Status: "unknown", ErrorClass: "unsupported_response"}
	}
	currency := stringValue(payload, "currency")
	if currency == "" {
		currency = "USD"
	}
	return Credits{Status: "known", Remaining: &remaining, Currency: currency}
}

func (s *Service) get(ctx context.Context, cfg Config, path string) ([]byte, string) {
	endpoint, err := endpointURL(cfg.BaseURL, path)
	if err != nil {
		return nil, "invalid_endpoint"
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, "invalid_endpoint"
	}
	req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	req.Header.Set("Accept", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, "timeout"
		}
		return nil, "network"
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil || len(body) > maxResponseBytes {
		return nil, "invalid_response"
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Sprintf("http_%d", resp.StatusCode)
	}
	return body, ""
}

func endpointURL(baseURL, path string) (string, error) {
	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return "", errors.New("invalid endpoint")
	}
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return url.JoinPath(parsed.String(), path)
}

func creditRemaining(payload map[string]any) (float64, bool) {
	if data, ok := payload["data"].(map[string]any); ok {
		payload = data
	}
	for _, key := range []string{"remaining", "balance", "credits_remaining"} {
		if value, ok := numberValue(payload[key]); ok {
			return value, true
		}
	}
	total, totalOK := numberValue(payload["total_credits"])
	used, usedOK := numberValue(payload["total_usage"])
	return total - used, totalOK && usedOK
}

func numberValue(value any) (float64, bool) {
	number, ok := value.(float64)
	return number, ok
}

func stringValue(payload map[string]any, key string) string {
	value, _ := payload[key].(string)
	return value
}

func usageFor(rows []turnrecord.ProviderUsage, provider string, subscription bool, total float64) Usage {
	var out Usage
	for _, row := range rows {
		if row.Provider != provider || row.SubscriptionServed != subscription {
			continue
		}
		out.Requests += row.Requests
		out.Tokens += row.Tokens
		out.EstimatedCost += row.EstimatedCostUSD
	}
	if total > 0 {
		out.ShareOfTotal = out.EstimatedCost / total
	}
	return out
}

func totalCost(rows []turnrecord.ProviderUsage) float64 {
	var total float64
	for _, row := range rows {
		total += row.EstimatedCostUSD
	}
	return total
}

func (s *Service) subscriptionAccount(seats []turnrecord.TelemetrySubscriptionSeat, usage24, usage7 []turnrecord.ProviderUsage, total24, total7 float64) (Account, bool) {
	configured := false
	health := Health{Result: "unknown"}
	var allowance *float64
	for _, seat := range seats {
		if seat.Provider != codexProvider {
			continue
		}
		configured = configured || seat.Enabled
		health = Health{Result: seat.State, CheckedAt: seat.LimitsObservedAt}
		if value := codexAllowance(seat.CodexLimitHeaders); value != nil {
			allowance = value
		}
	}
	if !configured {
		return Account{}, false
	}
	credits := Credits{Status: "unknown", ErrorClass: "no_reading"}
	if allowance != nil {
		credits = Credits{Status: "known", AllowanceRemaining: allowance}
	}
	return Account{
		Provider:   codexAccount,
		BaseHost:   codexBaseHost,
		Configured: configured,
		Health:     health,
		Credits:    credits,
		Usage24H:   usageFor(usage24, s.settings.SubscriptionProvider, true, total24),
		Usage7D:    usageFor(usage7, s.settings.SubscriptionProvider, true, total7),
	}, true
}

func codexAllowance(headers map[string]string) *float64 {
	for _, key := range []string{"x-codex-primary-used-percent", "x-codex-secondary-used-percent"} {
		raw, ok := headers[key]
		if !ok {
			continue
		}
		var used float64
		if _, err := fmt.Sscanf(strings.TrimSpace(raw), "%f", &used); err != nil {
			continue
		}
		remaining := max(0, min(100, 100-used))
		return &remaining
	}
	return nil
}

func baseHost(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return parsed.Hostname()
}
