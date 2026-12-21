package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"weave-os/router/internal/githubissues"
)

const (
	unboundIssueTitle = "[model-discovery] Models offered without a catalog binding"
	droppedIssueTitle = "[model-discovery] Catalog bindings the providers no longer offer"
	issueSearchTerm   = "model-discovery"
	issueLabel        = "model-discovery"
	autoClosedMarker  = "Closed automatically by model discovery: no configured provider currently reports such a model."
)

type issueStore interface {
	SearchByTitle(ctx context.Context, fragment string) ([]githubissues.Issue, error)
	Create(ctx context.Context, title, body string, labels ...string) error
	UpdateBody(ctx context.Context, number int, body string) error
	Close(ctx context.Context, number int, body string) error
}

type syncSummary struct {
	created int
	updated int
	closed  int
}

type syncAction int

const (
	actionNone syncAction = iota
	actionCreated
	actionUpdated
	actionClosed
)

func syncFindings(ctx context.Context, store issueStore, results []providerResult) (syncSummary, error) {
	var summary syncSummary
	var failures []string
	for _, wanted := range []struct {
		title string
		body  string
	}{
		{title: unboundIssueTitle, body: renderUnboundIssue(results)},
		{title: droppedIssueTitle, body: renderDroppedIssue(results)},
	} {
		action, err := syncIssue(ctx, store, wanted.title, wanted.body)
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", wanted.title, err))
			continue
		}
		summary.add(action)
	}
	if len(failures) > 0 {
		return summary, errors.New(strings.Join(failures, "; "))
	}
	return summary, nil
}

func (summary *syncSummary) add(action syncAction) {
	switch action {
	case actionCreated:
		summary.created++
	case actionUpdated:
		summary.updated++
	case actionClosed:
		summary.closed++
	case actionNone:
	}
}

func syncIssue(ctx context.Context, store issueStore, title, body string) (syncAction, error) {
	existing, err := latestIssue(ctx, store, title)
	if err != nil {
		return actionNone, err
	}
	trimmed := strings.TrimSpace(body)
	switch {
	case existing == nil && trimmed == "":
		return actionNone, nil
	case existing == nil:
		return actionCreated, store.Create(ctx, title, body, issueLabel)
	case trimmed == "" && existing.State == "open":
		return actionClosed, store.Close(ctx, existing.Number, closedNote(existing.Body))
	case trimmed == "":
		return actionNone, nil
	case existing.State == "open" && strings.TrimSpace(existing.Body) == trimmed:
		return actionNone, nil
	case existing.State == "open":
		return actionUpdated, store.UpdateBody(ctx, existing.Number, body)
	case strings.TrimSpace(existing.Body) == trimmed:
		return actionNone, nil
	default:
		return actionCreated, store.Create(ctx, title, body, issueLabel)
	}
}

func closedNote(body string) string {
	if strings.Contains(body, autoClosedMarker) {
		return body
	}
	return strings.TrimSpace(body) + "\n\n---\n" + autoClosedMarker
}

func latestIssue(ctx context.Context, store issueStore, title string) (*githubissues.Issue, error) {
	issues, err := store.SearchByTitle(ctx, issueSearchTerm)
	if err != nil {
		return nil, err
	}
	var latest *githubissues.Issue
	for index := range issues {
		issue := issues[index]
		if issue.Title != title {
			continue
		}
		if latest == nil || issue.Number > latest.Number {
			latest = &issue
		}
	}
	return latest, nil
}
