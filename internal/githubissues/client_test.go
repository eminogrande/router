package githubissues_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/githubissues"
)

type recordedRequest struct {
	method  string
	path    string
	query   string
	auth    string
	payload map[string]any
}

func recordingServer(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) (*httptest.Server, *[]recordedRequest) {
	t.Helper()
	var recorded []recordedRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		payload := map[string]any{}
		if len(body) > 0 {
			_ = json.Unmarshal(body, &payload)
		}
		recorded = append(recorded, recordedRequest{
			method:  r.Method,
			path:    r.URL.Path,
			query:   r.URL.Query().Get("q"),
			auth:    r.Header.Get("Authorization"),
			payload: payload,
		})
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, &recorded
}

func TestSearchByTitleSkipsPullRequests(t *testing.T) {
	srv, recorded := recordingServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"items":[
			{"number":7,"title":"[nuri-error] err-abc","state":"open","body":"old"},
			{"number":9,"title":"a pull request","state":"open","pull_request":{"url":"x"}}
		]}`))
	})

	issues, err := githubissues.NewClient("owner/repo", srv.URL, "token").SearchByTitle(context.Background(), "err-abc")

	require.NoError(t, err)
	require.Len(t, issues, 1)
	assert.Equal(t, 7, issues[0].Number)
	assert.Equal(t, "open", issues[0].State)
	assert.Equal(t, "old", issues[0].Body)
	require.Len(t, *recorded, 1)
	assert.Equal(t, http.MethodGet, (*recorded)[0].method)
	assert.Equal(t, "/search/issues", (*recorded)[0].path)
	assert.Equal(t, "repo:owner/repo in:title err-abc", (*recorded)[0].query)
	assert.Equal(t, "Bearer token", (*recorded)[0].auth)
}

func TestCreateSendsTitleAndBody(t *testing.T) {
	srv, recorded := recordingServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"number":11}`))
	})

	err := githubissues.NewClient("owner/repo", srv.URL+"/", "token").Create(context.Background(), "title", "body")

	require.NoError(t, err)
	require.Len(t, *recorded, 1)
	assert.Equal(t, http.MethodPost, (*recorded)[0].method)
	assert.Equal(t, "/repos/owner/repo/issues", (*recorded)[0].path)
	assert.Equal(t, map[string]any{"title": "title", "body": "body"}, (*recorded)[0].payload)
}

func TestCreateSendsLabelsOnlyWhenGiven(t *testing.T) {
	srv, recorded := recordingServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"number":11}`))
	})
	client := githubissues.NewClient("owner/repo", srv.URL, "token")

	require.NoError(t, client.Create(context.Background(), "title", "body", "model-discovery"))
	require.NoError(t, client.Create(context.Background(), "title", "body"))

	require.Len(t, *recorded, 2)
	assert.Equal(t, map[string]any{"title": "title", "body": "body", "labels": []any{"model-discovery"}}, (*recorded)[0].payload)
	assert.NotContains(t, (*recorded)[1].payload, "labels")
}

func TestUpdateBodyAndClosePatchTheIssue(t *testing.T) {
	srv, recorded := recordingServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	})
	client := githubissues.NewClient("owner/repo", srv.URL, "token")

	require.NoError(t, client.UpdateBody(context.Background(), 12, "fresh"))
	require.NoError(t, client.Close(context.Background(), 12, "resolved"))

	require.Len(t, *recorded, 2)
	assert.Equal(t, http.MethodPatch, (*recorded)[0].method)
	assert.Equal(t, "/repos/owner/repo/issues/12", (*recorded)[0].path)
	assert.Equal(t, map[string]any{"body": "fresh"}, (*recorded)[0].payload)
	assert.Equal(t, map[string]any{"state": "closed", "body": "resolved"}, (*recorded)[1].payload)
}

func TestSendReportsUpstreamFailure(t *testing.T) {
	srv, _ := recordingServer(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
	})

	err := githubissues.NewClient("owner/repo", srv.URL, "token").Create(context.Background(), "title", "body")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "Bad credentials")
	assert.NotContains(t, err.Error(), "token")
}

func TestTruncateBodyKeepsTheIssueWithinTheLimit(t *testing.T) {
	long := strings.Repeat("x", githubissues.MaxBodyLength+10)

	truncated := githubissues.TruncateBody(long)
	assert.LessOrEqual(t, len(truncated), githubissues.MaxBodyLength)
	assert.Contains(t, truncated, "Truncated")
	assert.Equal(t, "short", githubissues.TruncateBody("short"))
}

func TestTruncateBodyNeverEndsMidRow(t *testing.T) {
	rows := strings.Repeat("| `vendor/model` | `nearest` |\n", 3000)
	require.Greater(t, len(rows), githubissues.MaxBodyLength)

	truncated := githubissues.TruncateBody(rows)

	assert.LessOrEqual(t, len(truncated), githubissues.MaxBodyLength)
	head, _, found := strings.Cut(truncated, "\n\n(Truncated")
	require.True(t, found)
	assert.True(t, strings.HasSuffix(head, "|\n"), "the body must end at a row boundary: %q", head[len(head)-40:])
}
