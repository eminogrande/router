package errorjournal

import (
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

const exampleRequestIDsPerSignature = 3

type SignatureGroup struct {
	Signature  string
	Count      int
	ClientSaw  int
	FirstSeen  time.Time
	LastSeen   time.Time
	Class      string
	Provider   string
	Status     int
	Origin     string
	Message    string
	Models     []string
	RequestIDs []string
}

func Group(events []Event) []SignatureGroup {
	groups := make(map[string]*SignatureGroup, len(events))
	order := make([]string, 0, len(events))
	for _, event := range events {
		signature := Signature(event)
		group, ok := groups[signature]
		if !ok {
			group = newSignatureGroup(signature, event)
			groups[signature] = group
			order = append(order, signature)
		}
		group.add(event)
	}
	result := make([]SignatureGroup, 0, len(order))
	for _, signature := range order {
		group := groups[signature]
		slices.Sort(group.Models)
		result = append(result, *group)
	}
	sort.SliceStable(result, func(i, j int) bool {
		if result[i].Count != result[j].Count {
			return result[i].Count > result[j].Count
		}
		return result[i].Signature < result[j].Signature
	})
	return result
}

func newSignatureGroup(signature string, event Event) *SignatureGroup {
	return &SignatureGroup{Signature: signature, FirstSeen: event.Timestamp, LastSeen: event.Timestamp, Class: event.ErrorClass, Provider: event.Provider,
		Status: event.UpstreamStatus, Origin: Origin(event), Message: NormalizeMessage(event.Message)}
}

func (g *SignatureGroup) add(event Event) {
	g.Count++
	if event.ClientSaw {
		g.ClientSaw++
	}
	if !event.Timestamp.IsZero() {
		if g.FirstSeen.IsZero() || event.Timestamp.Before(g.FirstSeen) {
			g.FirstSeen = event.Timestamp
		}
		if event.Timestamp.After(g.LastSeen) {
			g.LastSeen = event.Timestamp
		}
	}
	for _, model := range []string{event.RequestedModel, event.RoutedModel} {
		if model != "" && !slices.Contains(g.Models, model) {
			g.Models = append(g.Models, model)
		}
	}
	if event.RequestID != "" && len(g.RequestIDs) < exampleRequestIDsPerSignature && !slices.Contains(g.RequestIDs, event.RequestID) {
		g.RequestIDs = append(g.RequestIDs, event.RequestID)
	}
}

func (g SignatureGroup) Title() string {
	parts := make([]string, 0, 5)
	for _, part := range []string{g.Class, g.Provider, statusLabel(g.Status)} {
		if part != "" {
			parts = append(parts, part)
		}
	}
	return g.Signature + " " + strings.Join(parts, " ")
}

func statusLabel(status int) string {
	if status == 0 {
		return ""
	}
	return "http" + strconv.Itoa(status)
}
