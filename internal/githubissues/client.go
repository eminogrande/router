package githubissues

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const MaxBodyLength = 60000

type Issue struct {
	Number int
	Title  string
	State  string
	Body   string
}

type Client struct {
	repo    string
	apiBase string
	token   string
	http    *http.Client
}

func NewClient(repo, apiBase, token string) *Client {
	return &Client{
		repo:    repo,
		apiBase: strings.TrimRight(apiBase, "/"),
		token:   token,
		http:    &http.Client{Timeout: 30 * time.Second},
	}
}

func (c *Client) SearchByTitle(ctx context.Context, fragment string) ([]Issue, error) {
	query := fmt.Sprintf("repo:%s in:title %s", c.repo, fragment)
	endpoint := fmt.Sprintf("%s/search/issues?q=%s&per_page=50", c.apiBase, url.QueryEscape(query))
	payload, err := c.send(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("search issues: %w", err)
	}
	var result struct {
		Items []struct {
			Number      int             `json:"number"`
			Title       string          `json:"title"`
			State       string          `json:"state"`
			Body        string          `json:"body"`
			PullRequest json.RawMessage `json:"pull_request"`
		} `json:"items"`
	}
	if err := json.Unmarshal(payload, &result); err != nil {
		return nil, fmt.Errorf("search issues: %w", err)
	}
	issues := make([]Issue, 0, len(result.Items))
	for _, item := range result.Items {
		if len(item.PullRequest) > 0 {
			continue
		}
		issues = append(issues, Issue{Number: item.Number, Title: item.Title, State: item.State, Body: item.Body})
	}
	return issues, nil
}

func (c *Client) Create(ctx context.Context, title, body string, labels ...string) error {
	payload := map[string]any{"title": title, "body": TruncateBody(body)}
	if len(labels) > 0 {
		payload["labels"] = labels
	}
	_, err := c.send(ctx, http.MethodPost, fmt.Sprintf("%s/repos/%s/issues", c.apiBase, c.repo), payload)
	return err
}

func (c *Client) UpdateBody(ctx context.Context, number int, body string) error {
	payload := map[string]string{"body": TruncateBody(body)}
	_, err := c.send(ctx, http.MethodPatch, fmt.Sprintf("%s/repos/%s/issues/%d", c.apiBase, c.repo, number), payload)
	return err
}

func (c *Client) Close(ctx context.Context, number int, body string) error {
	payload := map[string]string{"state": "closed", "body": TruncateBody(body)}
	_, err := c.send(ctx, http.MethodPatch, fmt.Sprintf("%s/repos/%s/issues/%d", c.apiBase, c.repo, number), payload)
	return err
}

func TruncateBody(body string) string {
	if len(body) <= MaxBodyLength {
		return body
	}
	note := "\n\n(Truncated: the rest is in the report the run wrote.)"
	cut := strings.LastIndex(body[:MaxBodyLength-len(note)], "\n")
	if cut <= 0 {
		cut = MaxBodyLength - len(note)
		return body[:cut] + note
	}
	return body[:cut+1] + note
}

func (c *Client) send(ctx context.Context, method, endpoint string, payload any) ([]byte, error) {
	var entity io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		entity = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, entity)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	response, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%s %s: %s", method, endpoint, strings.TrimSpace(string(response)))
	}
	return response, nil
}
