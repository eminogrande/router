package main

import (
	"strings"
	"testing"
	"time"

	"weave-os/router/internal/errorjournal"
)

func TestNewSignatureSetMarksOnlySignaturesFirstSeenInWindow(t *testing.T) {
	since := time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)
	groups := []errorjournal.SignatureGroup{
		{Signature: "err-old", FirstSeen: since.Add(-48 * time.Hour)},
		{Signature: "err-new", FirstSeen: since.Add(time.Hour)},
	}
	firstSeen := map[string]time.Time{
		"err-old": since.Add(-72 * time.Hour),
		"err-new": since.Add(time.Hour),
	}

	newSignatures := newSignatureSet(groups, firstSeen, since)

	if newSignatures["err-old"] {
		t.Fatal("a signature seen before the window must not be new")
	}
	if !newSignatures["err-new"] {
		t.Fatal("a signature first seen inside the window must be new")
	}
}

func TestNewSignatureSetTreatsUnknownHistoryAsNew(t *testing.T) {
	since := time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)
	groups := []errorjournal.SignatureGroup{{Signature: "err-unknown", FirstSeen: since.Add(time.Hour)}}

	if !newSignatureSet(groups, map[string]time.Time{}, since)["err-unknown"] {
		t.Fatal("signatures without stored history must be treated as new")
	}
}

func TestRenderReportGroupsCountsModelsAndExamples(t *testing.T) {
	start := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	events := []errorjournal.Event{
		{Timestamp: start, RequestID: "req-1", ErrorClass: errorjournal.ClassStreamCut, Provider: "openrouter", UpstreamStatus: 502,
			RequestedModel: "gpt-5.6", RoutedModel: "openrouter/x", FailureOwner: "router", ClientSaw: true, Message: "stream terminal missing after 12s"},
		{Timestamp: start.Add(time.Minute), RequestID: "req-2", ErrorClass: errorjournal.ClassStreamCut, Provider: "openrouter", UpstreamStatus: 502,
			RequestedModel: "gpt-5.6", RoutedModel: "openrouter/y", FailureOwner: "router", ClientSaw: false, Message: "stream terminal missing after 44s"},
	}
	groups := errorjournal.Group(events)
	opts := digestOptions{since: start.Add(-time.Hour), until: start.Add(time.Hour)}

	report := renderReport(opts, groups, map[string]bool{groups[0].Signature: true}, len(events), nil)

	for _, want := range []string{
		"# Nuri error digest",
		"Events: 2 · Signatures: 1 · New signatures: 1",
		"ours=0 upstream=1 external=0",
		groups[0].Signature,
		"stream_cut",
		"Example request ids: req-1, req-2",
		"gpt-5.6",
		"Upstream PR candidate",
	} {
		if !strings.Contains(report, want) {
			t.Fatalf("report missing %q:\n%s", want, report)
		}
	}
}

func TestIssueBodyCarriesOriginGuidance(t *testing.T) {
	upstream := issueBody(errorjournal.SignatureGroup{Signature: "err-1", Origin: errorjournal.OriginUpstream, Class: errorjournal.ClassStreamCut})
	if !strings.Contains(upstream, "Upstream PR candidate") {
		t.Fatalf("upstream body must flag the PR candidate: %s", upstream)
	}
	ours := issueBody(errorjournal.SignatureGroup{Signature: "err-2", Origin: errorjournal.OriginOurs, Class: errorjournal.ClassTimeout})
	if !strings.Contains(ours, "Our code") {
		t.Fatalf("our-code body must name our components: %s", ours)
	}
}

func TestTitleCarriesSignatureForDeduplication(t *testing.T) {
	group := errorjournal.SignatureGroup{Signature: "err-abc", Class: errorjournal.ClassRateLimited, Provider: "openrouter", Status: 429}
	title := group.Title()
	if !strings.Contains(title, "err-abc") || !strings.Contains(title, "rate_limited") || !strings.Contains(title, "http429") {
		t.Fatalf("title must carry signature, class and status: %q", title)
	}
}
