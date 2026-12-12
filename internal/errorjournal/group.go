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
			first := event.Timestamp
			group = &SignatureGroup{Signature: signature, FirstSeen: first, LastSeen: first, Class: event.ErrorClass, Provider: event.Provider,
				Status: event.UpstreamStatus, Origin: Origin(event), Message: NormalizeMessage(event.Message)}
			groups[signature] = group
			order = append(order, signature)
		}
		group.Count++
		if event.ClientSaw {
			group.ClientSaw++
		}
		if !event.Timestamp.IsZero() {
			if group.FirstSeen.IsZero() || event.Timestamp.Before(group.FirstSeen) {
				group.FirstSeen = event.Timestamp
			}
			if event.Timestamp.After(group.LastSeen) {
				group.LastSeen = event.Timestamp
			}
		}
		for _, model := range []string{event.RequestedModel, event.RoutedModel} {
			if model != "" && !slices.Contains(group.Models, model) {
				group.Models = append(group.Models, model)
			}
		}
		if event.RequestID != "" && len(group.RequestIDs) < exampleRequestIDsPerSignature && !slices.Contains(group.RequestIDs, event.RequestID) {
			group.RequestIDs = append(group.RequestIDs, event.RequestID)
		}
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
