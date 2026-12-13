package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"weave-os/router/internal/config"
	"weave-os/router/internal/errorjournal"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	defaultRepo     = "eminogrande/router"
	defaultAPIBase  = "https://api.github.com"
	defaultJSONLDir = "/var/log/nuri-router"
	maxIssueBodyLen = 60000
)

type digestOptions struct {
	since      time.Time
	until      time.Time
	out        string
	jsonlDir   string
	repo       string
	apiBase    string
	tokenStdin bool
	token      string
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "nuri-error-digest:", err)
		os.Exit(1)
	}
}

func run() error {
	opts, err := parseOptions()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	events, dbErr := loadDatabaseEvents(ctx, opts.since, opts.until)
	jsonlEvents, jsonlErr := errorjournal.ReadJSONL(opts.jsonlDir)
	if jsonlErr != nil {
		fmt.Fprintln(os.Stderr, "nuri-error-digest: jsonl read failed:", jsonlErr)
	}
	events = append(events, filterWindow(jsonlEvents, opts.since, opts.until)...)
	if len(events) == 0 && dbErr != nil {
		return fmt.Errorf("no events available: %w", dbErr)
	}
	if dbErr != nil {
		fmt.Fprintln(os.Stderr, "nuri-error-digest: database unavailable, JSONL only:", dbErr)
	}

	firstSeen := loadFirstSeen(ctx, dbErr == nil)
	groups := errorjournal.Group(events)
	newSignatures := newSignatureSet(groups, firstSeen, opts.since)

	report := renderReport(opts, groups, newSignatures, len(events), dbErr)
	if err := writeReport(opts.out, report); err != nil {
		return err
	}
	if opts.repo != "" && opts.token != "" {
		created, updated, issueErr := syncIssues(ctx, opts, groups, newSignatures)
		if issueErr != nil {
			fmt.Fprintln(os.Stderr, "nuri-error-digest: issue sync failed:", issueErr)
		}
		fmt.Fprintf(os.Stderr, "issues: created=%d updated=%d\n", created, updated)
	} else if opts.repo != "" {
		fmt.Fprintln(os.Stderr, "issues: skipped (no GitHub token)")
	}
	fmt.Fprintf(os.Stderr, "events=%d signatures=%d new=%d upstream=%d\n",
		len(events), len(groups), len(newSignatures), countOrigin(groups, errorjournal.OriginUpstream))
	return nil
}

func parseOptions() (digestOptions, error) {
	var opts digestOptions
	now := time.Now().UTC()
	since := flag.String("since", now.Add(-24*time.Hour).Format(time.RFC3339), "window start (RFC3339)")
	until := flag.String("until", now.Format(time.RFC3339), "window end (RFC3339)")
	out := flag.String("out", "-", "report path, - for stdout")
	jsonlDir := flag.String("jsonl-dir", config.GetOr("NURI_ERROR_JOURNAL_DIR", defaultJSONLDir), "JSONL fallback directory")
	repo := flag.String("github-repo", defaultRepo, "owner/name for issue creation; empty disables")
	apiBase := flag.String("github-api", defaultAPIBase, "GitHub API base URL")
	tokenStdin := flag.Bool("github-token-stdin", false, "read the GitHub token from stdin")
	flag.Parse()

	parsedSince, err := parseTime(*since)
	if err != nil {
		return opts, fmt.Errorf("parse --since: %w", err)
	}
	parsedUntil, err := parseTime(*until)
	if err != nil {
		return opts, fmt.Errorf("parse --until: %w", err)
	}
	opts.since, opts.until = parsedSince, parsedUntil
	opts.out, opts.jsonlDir, opts.repo, opts.apiBase, opts.tokenStdin = *out, *jsonlDir, *repo, *apiBase, *tokenStdin
	opts.token = os.Getenv("GITHUB_TOKEN")
	if opts.tokenStdin {
		payload, err := io.ReadAll(os.Stdin)
		if err != nil {
			return opts, fmt.Errorf("read token from stdin: %w", err)
		}
		opts.token = strings.TrimSpace(string(payload))
	}
	return opts, nil
}

func parseTime(raw string) (time.Time, error) {
	trimmed := strings.TrimSpace(raw)
	for _, layout := range []string{time.RFC3339, "2006-01-02", "2006-01-02T15:04:05"} {
		if parsed, err := time.Parse(layout, trimmed); err == nil {
			return parsed.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("unsupported time %q", raw)
}

func loadDatabaseEvents(ctx context.Context, since, until time.Time) ([]errorjournal.Event, error) {
	dsn, err := databaseDSN()
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	defer pool.Close()
	rows, err := pool.Query(ctx, `
SELECT occurred_at, request_id, session_key, api_key_id, ingress, requested_model, routed_model, provider,
       error_class, failure_owner, upstream_status, client_saw, duration_ms, message
FROM router.nuri_error_events
WHERE occurred_at >= $1 AND occurred_at <= $2
ORDER BY occurred_at`, since, until)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []errorjournal.Event
	for rows.Next() {
		var event errorjournal.Event
		if err := rows.Scan(&event.Timestamp, &event.RequestID, &event.SessionKey, &event.APIKeyID, &event.Ingress,
			&event.RequestedModel, &event.RoutedModel, &event.Provider, &event.ErrorClass, &event.FailureOwner,
			&event.UpstreamStatus, &event.ClientSaw, &event.DurationMs, &event.Message); err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return events, rows.Err()
}

func loadFirstSeen(ctx context.Context, databaseAvailable bool) map[string]time.Time {
	firstSeen := map[string]time.Time{}
	if !databaseAvailable {
		return firstSeen
	}
	dsn, err := databaseDSN()
	if err != nil {
		return firstSeen
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return firstSeen
	}
	defer pool.Close()
	rows, err := pool.Query(ctx, `SELECT signature, MIN(occurred_at) FROM router.nuri_error_events GROUP BY signature`)
	if err != nil {
		return firstSeen
	}
	defer rows.Close()
	for rows.Next() {
		var signature string
		var at time.Time
		if err := rows.Scan(&signature, &at); err != nil {
			return firstSeen
		}
		firstSeen[signature] = at.UTC()
	}
	return firstSeen
}

func databaseDSN() (string, error) {
	if strings.TrimSpace(os.Getenv("DATABASE_URL")) != "" ||
		(os.Getenv("POSTGRES_USER") != "" && os.Getenv("POSTGRES_PASSWORD") != "" && os.Getenv("POSTGRES_DB") != "") {
		return config.PostgresDSN(), nil
	}
	return "", errors.New("no Postgres DSN configured")
}

func filterWindow(events []errorjournal.Event, since, until time.Time) []errorjournal.Event {
	var kept []errorjournal.Event
	for _, event := range events {
		if event.Timestamp.Before(since) || event.Timestamp.After(until) {
			continue
		}
		kept = append(kept, event)
	}
	return kept
}

func newSignatureSet(groups []errorjournal.SignatureGroup, firstSeen map[string]time.Time, since time.Time) map[string]bool {
	newSignatures := map[string]bool{}
	for _, group := range groups {
		earliest, known := firstSeen[group.Signature]
		if !known || earliest.IsZero() {
			earliest = group.FirstSeen
		}
		if earliest.IsZero() || !earliest.Before(since) {
			newSignatures[group.Signature] = true
		}
	}
	return newSignatures
}

func countOrigin(groups []errorjournal.SignatureGroup, origin string) int {
	count := 0
	for _, group := range groups {
		if group.Origin == origin {
			count++
		}
	}
	return count
}

func renderReport(opts digestOptions, groups []errorjournal.SignatureGroup, newSignatures map[string]bool, eventCount int, dbErr error) string {
	var out strings.Builder
	fmt.Fprintf(&out, "# Nuri error digest — %s\n\n", opts.until.Format("2006-01-02"))
	fmt.Fprintf(&out, "- Window: %s → %s (UTC)\n", opts.since.Format(time.RFC3339), opts.until.Format(time.RFC3339))
	fmt.Fprintf(&out, "- Events: %d · Signatures: %d · New signatures: %d\n", eventCount, len(groups), len(newSignatures))
	fmt.Fprintf(&out, "- Origin split: ours=%d upstream=%d external=%d\n",
		countOrigin(groups, errorjournal.OriginOurs), countOrigin(groups, errorjournal.OriginUpstream), countOrigin(groups, errorjournal.OriginExternal))
	if dbErr != nil {
		fmt.Fprintf(&out, "- Warning: database unavailable, JSONL fallback only (%v)\n", dbErr)
	}
	if len(groups) == 0 {
		out.WriteString("\nNo errors recorded in this window.\n")
		return out.String()
	}
	out.WriteString("\n| Signature | Count | Client saw | Class | Provider | Status | Origin | New | First seen | Last seen | Models |\n")
	out.WriteString("| --- | ---: | ---: | --- | --- | ---: | --- | --- | --- | --- | --- |\n")
	for _, group := range groups {
		fmt.Fprintf(&out, "| `%s` | %d | %d | %s | %s | %d | %s | %s | %s | %s | %s |\n",
			group.Signature, group.Count, group.ClientSaw, emptyDash(group.Class), emptyDash(group.Provider), group.Status,
			group.Origin, yesNo(newSignatures[group.Signature]), group.FirstSeen.Format(time.RFC3339), group.LastSeen.Format(time.RFC3339),
			emptyDash(strings.Join(group.Models, ", ")))
	}
	out.WriteString("\n## Signatures\n")
	for _, group := range groups {
		fmt.Fprintf(&out, "\n### `%s` — %s · %s · %d (origin: %s)\n\n", group.Signature, emptyDash(group.Class), emptyDash(group.Provider), group.Status, group.Origin)
		fmt.Fprintf(&out, "- Count: %d (client saw: %d)\n", group.Count, group.ClientSaw)
		fmt.Fprintf(&out, "- First seen: %s · Last seen: %s\n", group.FirstSeen.Format(time.RFC3339), group.LastSeen.Format(time.RFC3339))
		fmt.Fprintf(&out, "- Affected models: %s\n", emptyDash(strings.Join(group.Models, ", ")))
		fmt.Fprintf(&out, "- Example request ids: %s\n", emptyDash(strings.Join(group.RequestIDs, ", ")))
		fmt.Fprintf(&out, "- Message: `%s`\n", group.Message)
		if group.Origin == errorjournal.OriginUpstream {
			out.WriteString("- Upstream PR candidate: the fault is in weave-os/router code, not in our fork additions.\n")
		}
	}
	return out.String()
}

func writeReport(path, report string) error {
	if path == "" || path == "-" {
		_, err := io.WriteString(os.Stdout, report)
		return err
	}
	return os.WriteFile(path, []byte(report), 0o600)
}

func syncIssues(ctx context.Context, opts digestOptions, groups []errorjournal.SignatureGroup, newSignatures map[string]bool) (int, int, error) {
	client := &http.Client{Timeout: 30 * time.Second}
	created, updated := 0, 0
	var failures []string
	for _, group := range groups {
		if !newSignatures[group.Signature] {
			continue
		}
		title := "[nuri-error] " + group.Title()
		body := issueBody(group)
		number, err := findIssue(ctx, client, opts, group.Signature)
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", group.Signature, err))
			continue
		}
		if number == 0 {
			if err := createIssue(ctx, client, opts, title, body); err != nil {
				failures = append(failures, fmt.Sprintf("%s: %v", group.Signature, err))
				continue
			}
			created++
			continue
		}
		if err := updateIssue(ctx, client, opts, number, body); err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", group.Signature, err))
			continue
		}
		updated++
	}
	if len(failures) > 0 {
		return created, updated, errors.New(strings.Join(failures, "; "))
	}
	return created, updated, nil
}

func issueBody(group errorjournal.SignatureGroup) string {
	var body strings.Builder
	body.WriteString("Automated nuri error journal entry.\n\n")
	fmt.Fprintf(&body, "- Signature: `%s`\n", group.Signature)
	fmt.Fprintf(&body, "- Origin: **%s**\n", group.Origin)
	fmt.Fprintf(&body, "- Class: %s · Provider: %s · Upstream status: %d\n", emptyDash(group.Class), emptyDash(group.Provider), group.Status)
	fmt.Fprintf(&body, "- First seen: %s · Last seen: %s\n", group.FirstSeen.Format(time.RFC3339), group.LastSeen.Format(time.RFC3339))
	fmt.Fprintf(&body, "- Occurrences in digest window: %d (client saw: %d)\n", group.Count, group.ClientSaw)
	fmt.Fprintf(&body, "- Affected models: %s\n", emptyDash(strings.Join(group.Models, ", ")))
	fmt.Fprintf(&body, "- Example request ids: %s\n", emptyDash(strings.Join(group.RequestIDs, ", ")))
	fmt.Fprintf(&body, "- Redacted message: `%s`\n", group.Message)
	if group.Origin == errorjournal.OriginUpstream {
		body.WriteString("\nUpstream PR candidate: the fault lives in weave-os/router code, so fix it here and send the patch upstream.\n")
	}
	if group.Origin == errorjournal.OriginOurs {
		body.WriteString("\nOur code: paymentedge, nuri-scorer/nuri-embedder or our catalog/config owns this failure.\n")
	}
	rendered := body.String()
	if len(rendered) > maxIssueBodyLen {
		rendered = rendered[:maxIssueBodyLen]
	}
	return rendered
}

func findIssue(ctx context.Context, client *http.Client, opts digestOptions, signature string) (int, error) {
	query := fmt.Sprintf("repo:%s in:title %s", opts.repo, signature)
	endpoint := fmt.Sprintf("%s/search/issues?q=%s&per_page=5", opts.apiBase, urlQueryEscape(query))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+opts.token)
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return 0, err
	}
	if resp.StatusCode >= 300 {
		return 0, fmt.Errorf("search issues: %s", strings.TrimSpace(string(payload)))
	}
	var result struct {
		Items []struct {
			Number int    `json:"number"`
			Title  string `json:"title"`
		} `json:"items"`
	}
	if err := json.Unmarshal(payload, &result); err != nil {
		return 0, err
	}
	for _, item := range result.Items {
		if strings.Contains(item.Title, signature) {
			return item.Number, nil
		}
	}
	return 0, nil
}

func createIssue(ctx context.Context, client *http.Client, opts digestOptions, title, body string) error {
	return sendIssue(ctx, client, opts, http.MethodPost, fmt.Sprintf("%s/repos/%s/issues", opts.apiBase, opts.repo), title, body)
}

func updateIssue(ctx context.Context, client *http.Client, opts digestOptions, number int, body string) error {
	return sendIssue(ctx, client, opts, http.MethodPatch, fmt.Sprintf("%s/repos/%s/issues/%d", opts.apiBase, opts.repo, number), "", body)
}

func sendIssue(ctx context.Context, client *http.Client, opts digestOptions, method, endpoint, title, body string) error {
	payload := map[string]string{"body": body}
	if title != "" {
		payload["title"] = title
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+opts.token)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	response, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("%s %s: %s", method, endpoint, strings.TrimSpace(string(response)))
	}
	return nil
}

func urlQueryEscape(value string) string {
	var out strings.Builder
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.', r == '~':
			out.WriteRune(r)
		default:
			fmt.Fprintf(&out, "%%%02X", r)
		}
	}
	return out.String()
}

func emptyDash(value string) string {
	if strings.TrimSpace(value) == "" {
		return "—"
	}
	return value
}

func yesNo(value bool) string {
	if value {
		return "yes"
	}
	return "no"
}
