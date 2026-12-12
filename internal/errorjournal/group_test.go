package errorjournal

import (
	"testing"
	"time"
)

func TestGroupCollapsesRepeatsAndKeepsExamples(t *testing.T) {
	start := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	events := []Event{
		{Timestamp: start, RequestID: "req-1", ErrorClass: ClassUpstream5xx, Provider: "openrouter", UpstreamStatus: 502, RequestedModel: "a", RoutedModel: "b", Message: "upstream failed for 1", ClientSaw: true},
		{Timestamp: start.Add(time.Minute), RequestID: "req-2", ErrorClass: ClassUpstream5xx, Provider: "openrouter", UpstreamStatus: 502, RequestedModel: "a", RoutedModel: "c", Message: "upstream failed for 2", ClientSaw: false},
		{Timestamp: start.Add(2 * time.Minute), RequestID: "req-3", ErrorClass: ClassUpstream5xx, Provider: "openrouter", UpstreamStatus: 502, RequestedModel: "a", Message: "upstream failed for 3", ClientSaw: true},
		{Timestamp: start.Add(3 * time.Minute), RequestID: "req-4", ErrorClass: ClassUpstream5xx, Provider: "openrouter", UpstreamStatus: 502, RequestedModel: "a", Message: "upstream failed for 4", ClientSaw: true},
		{Timestamp: start.Add(time.Hour), RequestID: "req-5", ErrorClass: ClassRateLimited, Provider: "minimax", UpstreamStatus: 429, RequestedModel: "d", Message: "rate limited"},
	}

	groups := Group(events)
	if len(groups) != 2 {
		t.Fatalf("expected 2 signature groups, got %d", len(groups))
	}
	top := groups[0]
	if top.Count != 4 {
		t.Fatalf("repeats must collapse into one signature, got count %d", top.Count)
	}
	if top.ClientSaw != 3 {
		t.Fatalf("client-saw count = %d, want 3", top.ClientSaw)
	}
	if !top.FirstSeen.Equal(start) || !top.LastSeen.Equal(start.Add(3*time.Minute)) {
		t.Fatalf("first/last seen = %s / %s", top.FirstSeen, top.LastSeen)
	}
	if len(top.RequestIDs) != exampleRequestIDsPerSignature {
		t.Fatalf("expected %d example request ids, got %d", exampleRequestIDsPerSignature, len(top.RequestIDs))
	}
	if top.RequestIDs[0] != "req-1" {
		t.Fatalf("example request ids must keep first occurrences, got %v", top.RequestIDs)
	}
	want := map[string]bool{"a": true, "b": true, "c": true}
	for _, model := range top.Models {
		if !want[model] {
			t.Fatalf("unexpected model %q in %v", model, top.Models)
		}
		delete(want, model)
	}
	if len(want) != 0 {
		t.Fatalf("missing affected models: %v", want)
	}
	if groups[1].Count != 1 {
		t.Fatalf("second group count = %d", groups[1].Count)
	}
}

func TestGroupOrdersByCountThenSignature(t *testing.T) {
	events := []Event{
		{ErrorClass: ClassOther, Provider: "a", Message: "rare"},
		{ErrorClass: ClassOther, Provider: "b", Message: "common"},
		{ErrorClass: ClassOther, Provider: "b", Message: "common"},
	}
	groups := Group(events)
	if len(groups) != 2 || groups[0].Count != 2 {
		t.Fatalf("groups must be ordered by descending count: %+v", groups)
	}
}

func TestGroupSignatureMatchesEventSignature(t *testing.T) {
	event := Event{ErrorClass: ClassTimeout, Provider: "openrouter", Message: "deadline exceeded"}
	groups := Group([]Event{event})
	if groups[0].Signature != Signature(event) {
		t.Fatalf("group signature %q != event signature %q", groups[0].Signature, Signature(event))
	}
}
