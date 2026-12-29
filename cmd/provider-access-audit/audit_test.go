package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

func fixture(t *testing.T, name string) snapshot {
	t.Helper()
	doc, err := loadSnapshot(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("load %s: %v", name, err)
	}
	return doc
}

func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

func TestAuditAddedRemovedAndChanged(t *testing.T) {
	report := audit(fixture(t, "before.json"), fixture(t, "after.json"))
	if !report.HasChanges {
		t.Fatal("expected changes")
	}
	// Two protocols on one included plan are both visible before the removal.
	if len(report.Routes.Removed) != 4 {
		t.Fatalf("removed routes = %d, want 4: %+v", len(report.Routes.Removed), report.Routes.Removed)
	}
	var protocols []string
	for _, r := range report.Routes.Removed {
		if r.Model == "shared/model-alpha" && r.Provenance == provenanceIncluded && r.Plan == planSubscription {
			protocols = append(protocols, r.Protocol)
		}
	}
	sort.Strings(protocols)
	if !reflect.DeepEqual(protocols, []string{"anthropic", "openai"}) {
		t.Fatalf("included protocols removed = %v", protocols)
	}
	// Deliberate endpoint removal is reported as removal, not outage.
	if len(report.Endpoints.Removed) != 2 {
		t.Fatalf("removed endpoints = %+v", report.Endpoints.Removed)
	}
	if len(report.Routes.UnverifiedOutage) != 0 || len(report.Endpoints.ListingFailed) != 0 {
		t.Fatalf("removal misreported as outage: %+v", report)
	}
	// Metered-only transition is flagged for review.
	if !contains(report.Models.NewlyMeteredOnly, "shared/model-alpha") || !contains(report.Review, "paid transition: model was included before and is now available only through metered or unknown-price routes: shared/model-alpha") {
		t.Fatalf("missing paid transition: models=%v review=%v", report.Models.NewlyMeteredOnly, report.Review)
	}
	// Different builds stay distinct: no folding by substring or suffix.
	if !contains(report.Models.LostLastRoute, "build/model-1017") || !contains(report.Models.GainedAccess, "build/model-1214") {
		t.Fatalf("builds mishandled: lost=%v gained=%v", report.Models.LostLastRoute, report.Models.GainedAccess)
	}
	// Missing, estimated and explicit zero are distinct and never treated as free.
	joined := strings.Join(report.Unknowns, "\n")
	for _, want := range []string{
		"added/model-delta via ep-new-estimated: price estimated, not a verified rate",
		"added/model-zeta via ep-new-zero: explicit zero incremental price",
		"missing/model-epsilon via ep-missing: price missing, not treated as free",
		"kept/model-iota via included-anthropic: subscription inclusion has limits: shared weekly token window",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("unknowns missing %q:\n%s", want, joined)
		}
	}
	if len(report.Models.NewlyExplicitZero) != 0 {
		t.Fatalf("newly explicit-zero transition should be empty: %v", report.Models.NewlyExplicitZero)
	}
	// Changed route reports build change, and forced-only transition flags Auto loss.
	if len(report.Routes.Changed) != 2 {
		t.Fatalf("changed routes = %d: %+v", len(report.Routes.Changed), report.Routes.Changed)
	}
	if !contains(report.Models.LostAutoStillForced, "flagged/model-kappa") || !contains(report.Review, "Auto eligibility lost; remaining available routes are forced-only or overflow-only: flagged/model-kappa") {
		t.Fatalf("Auto loss missing: %v %v", report.Models.LostAutoStillForced, report.Review)
	}
	if report.Unchanged.Models != 3 || report.Unchanged.Routes != 5 {
		t.Fatalf("unchanged = %+v", report.Unchanged)
	}
}

func TestAuditOutageIsNotRemoval(t *testing.T) {
	report := audit(fixture(t, "outage-before.json"), fixture(t, "outage-after.json"))
	if len(report.Endpoints.Removed) != 0 {
		t.Fatalf("outage reported as endpoint removal: %+v", report.Endpoints.Removed)
	}
	if len(report.Routes.Removed) != 0 || len(report.Models.LostLastRoute) != 0 {
		t.Fatalf("outage reported as access loss: %+v", report)
	}
	if len(report.Endpoints.ListingFailed) != 1 || report.Endpoints.ListingFailed[0].ID != "ep-flaky" {
		t.Fatalf("listing failure not reported: %+v", report.Endpoints.ListingFailed)
	}
	if len(report.Routes.UnverifiedOutage) != 1 || report.Routes.UnverifiedOutage[0].Before == nil {
		t.Fatalf("outage route unverified missing: %+v", report.Routes.UnverifiedOutage)
	}
	if !contains(report.Models.UnknownDueToOutage, "outage/model-eta") {
		t.Fatalf("model outage unknown missing: %+v", report.Models)
	}
	if !strings.Contains(strings.Join(report.Unknowns, "\n"), "listing failed, access unknown (not a deliberate removal)") {
		t.Fatalf("outage note missing: %v", report.Unknowns)
	}
}

func TestIdenticalReplayNoChanges(t *testing.T) {
	before := fixture(t, "before.json")
	same := fixture(t, "before.json")
	same.CapturedAt = "2030-01-01T00:00:00Z"
	report := audit(before, same)
	if report.HasChanges {
		t.Fatalf("identical snapshots reported changes: %+v", report)
	}
	if !strings.Contains(report.text(), "No changes.") {
		t.Fatalf("missing no changes line:\n%s", report.text())
	}
	var buf bytes.Buffer
	if err := run([]string{"-before", filepath.Join("testdata", "before.json"), "-after", filepath.Join("testdata", "before.json"), "-json"}, &buf); err != nil {
		t.Fatal(err)
	}
	var decoded auditReport
	if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil {
		t.Fatalf("json report: %v", err)
	}
	if decoded.HasChanges || decoded.SchemaVersion != reportSchema {
		t.Fatalf("json replay = %+v", decoded)
	}
}

func TestRenameAndReorderIsGeneric(t *testing.T) {
	before := fixture(t, "before.json")
	after := fixture(t, "after.json")
	renamed := func(s snapshot, endpointLabels, modelLabels map[string]string) snapshot {
		out := s
		out.Endpoints = append([]endpoint(nil), s.Endpoints...)
		out.Bindings = append([]binding(nil), s.Bindings...)
		for i := range out.Endpoints {
			out.Endpoints[i].ID = endpointLabels[out.Endpoints[i].ID]
			out.Endpoints[i].Provider = "opaque-" + endpointLabels[out.Endpoints[i].ID]
		}
		for i := range out.Bindings {
			out.Bindings[i].Endpoint = endpointLabels[out.Bindings[i].Endpoint]
			out.Bindings[i].Model = modelLabels[out.Bindings[i].Model]
		}
		// Reorder both slices to prove order does not matter.
		for i, j := 0, len(out.Endpoints)-1; i < j; i, j = i+1, j-1 {
			out.Endpoints[i], out.Endpoints[j] = out.Endpoints[j], out.Endpoints[i]
		}
		for i, j := 0, len(out.Bindings)-1; i < j; i, j = i+1, j-1 {
			out.Bindings[i], out.Bindings[j] = out.Bindings[j], out.Bindings[i]
		}
		return out
	}
	original := audit(before, after)
	originalText := original.text()

	// Rename endpoints and models with opaque labels while keeping source order
	// separately for text comparison of the same input.
	endpointLabels := map[string]string{}
	for i, ep := range before.Endpoints {
		endpointLabels[ep.ID] = "e-" + string(rune('z'-i)) + "-opaque"
	}
	for _, ep := range after.Endpoints {
		if _, ok := endpointLabels[ep.ID]; !ok {
			endpointLabels[ep.ID] = "e-new-" + ep.ID
		}
	}
	modelLabels := map[string]string{}
	models := map[string]bool{}
	for _, b := range append(before.Bindings, after.Bindings...) {
		models[b.Model] = true
	}
	modelNames := make([]string, 0, len(models))
	for model := range models {
		modelNames = append(modelNames, model)
	}
	sort.Strings(modelNames)
	for i, model := range modelNames {
		modelLabels[model] = "model-opaque-" + string(rune('a'+i))
	}
	got := audit(renamed(before, endpointLabels, modelLabels), renamed(after, endpointLabels, modelLabels))
	if len(got.Endpoints.Added) != len(original.Endpoints.Added) ||
		len(got.Endpoints.Removed) != len(original.Endpoints.Removed) ||
		len(got.Routes.Added) != len(original.Routes.Added) ||
		len(got.Routes.Removed) != len(original.Routes.Removed) ||
		len(got.Routes.Changed) != len(original.Routes.Changed) ||
		len(got.Models.NewlyMeteredOnly) != len(original.Models.NewlyMeteredOnly) ||
		len(got.Models.LostLastRoute) != len(original.Models.LostLastRoute) ||
		len(got.Unknowns) != len(original.Unknowns) ||
		len(got.Review) != len(original.Review) ||
		got.HasChanges != original.HasChanges {
		t.Fatalf("rename/reorder changed report shape:\noriginal:\n%s\nrenamed:\n%s", originalText, got.text())
	}
	if strings.Contains(got.text(), "shared/model-alpha") || !strings.Contains(got.text(), "model-opaque-") {
		t.Fatalf("renamed report leaked original labels:\n%s", got.text())
	}
	if strings.Contains(got.text(), "plan_pool_openai") {
		t.Fatalf("renamed report leaked original provider:\n%s", got.text())
	}
}

func TestNoSubstringInferenceFromProviderNames(t *testing.T) {
	doc := snapshot{
		SchemaVersion: snapshotSchema,
		Endpoints: []endpoint{
			{ID: "z", Provider: "codefast_unlimited_decoy", Protocol: "openai", Plan: planPayg, Status: statusAvailable},
			{ID: "a", Provider: "totally_metered_decoy", Protocol: "anthropic", Plan: planSubscription, Status: statusAvailable},
		},
		Bindings: []binding{
			{Model: "m-decoy", Endpoint: "z", UpstreamID: "m", Price: price{Provenance: provenancePayg}},
			{Model: "m-included", Endpoint: "a", UpstreamID: "m", Price: price{Provenance: provenanceIncluded}},
		},
	}
	if err := doc.validate(); err != nil {
		t.Fatal(err)
	}
	report := audit(doc, doc)
	if report.HasChanges {
		t.Fatalf("decoy identical snapshot changed: %+v", report)
	}
	if len(report.Review) != 0 || len(report.Unknowns) != 0 {
		t.Fatalf("provider substrings leaked into plan inference: review=%v unknowns=%v", report.Review, report.Unknowns)
	}
}

func TestFixturesReadOnly(t *testing.T) {
	paths := []string{
		filepath.Join("testdata", "before.json"),
		filepath.Join("testdata", "after.json"),
		filepath.Join("testdata", "outage-before.json"),
		filepath.Join("testdata", "outage-after.json"),
	}
	before := map[string][32]byte{}
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		before[path] = sha256.Sum256(raw)
	}
	_ = audit(fixture(t, "before.json"), fixture(t, "after.json"))
	_ = audit(fixture(t, "outage-before.json"), fixture(t, "outage-after.json"))
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if before[path] != sha256.Sum256(raw) {
			t.Fatalf("%s mutated by audit", path)
		}
	}
}

func TestExportCatalogSnapshotReusesCatalogAndProviderMetadata(t *testing.T) {
	first := exportCatalogSnapshot(time.Unix(1, 0))
	if err := first.validate(); err != nil {
		t.Fatalf("exported snapshot invalid: %v", err)
	}
	second := exportCatalogSnapshot(time.Unix(2, 0))
	if !reflect.DeepEqual(first.Endpoints, second.Endpoints) || !reflect.DeepEqual(first.Bindings, second.Bindings) {
		t.Fatal("catalog export is not deterministic across captured_at values")
	}
	report := audit(first, second)
	if report.HasChanges {
		t.Fatalf("same catalog exported twice reported changes: %+v", report)
	}
	endpoints := map[string]endpoint{}
	for _, ep := range first.Endpoints {
		endpoints[ep.ID] = ep
	}
	unlimitedPlan := endpoints["codefast_unlimited_openai"].Plan
	paygPlan := endpoints["codefast_payg_openai"].Plan
	if unlimitedPlan != planSubscription || paygPlan != planPayg {
		t.Fatalf("billing pool mapping: unlimited=%q payg=%q", unlimitedPlan, paygPlan)
	}
	seenIncluded, seenPayg, seenCatalog := false, false, false
	for _, b := range first.Bindings {
		switch b.Price.Provenance {
		case provenanceIncluded:
			if b.Endpoint != "codefast_unlimited_openai" && b.Endpoint != "codefast_unlimited_anthropic" {
				t.Fatalf("included provenance on unexpected endpoint %q", b.Endpoint)
			}
			seenIncluded = true
		case provenancePayg:
			if providersPlan := endpoints[b.Endpoint].Plan; providersPlan != planPayg {
				t.Fatalf("payg provenance on %s plan endpoint %q", providersPlan, b.Endpoint)
			}
			seenPayg = true
		case provenanceCatalog:
			seenCatalog = true
		}
	}
	if !seenIncluded || !seenPayg || !seenCatalog {
		t.Fatalf("expected included/payg/catalog provenance in catalog export: included=%v payg=%v catalog=%v",
			seenIncluded, seenPayg, seenCatalog)
	}
	var out bytes.Buffer
	if err := run([]string{"-snapshot", filepath.Join(t.TempDir(), "snap.json")}, &out); err != nil {
		t.Fatal(err)
	}
}

func TestExplicitZeroTransitionAndFundingRestrictions(t *testing.T) {
	before := snapshot{
		SchemaVersion: snapshotSchema,
		Endpoints: []endpoint{
			{ID: "sub", Provider: "p1", Protocol: "openai", Plan: planSubscription, Status: statusAvailable},
			{ID: "zero", Provider: "p2", Protocol: "openai", Plan: planPayg, Status: statusAvailable},
		},
		Bindings: []binding{
			{Model: "m", Endpoint: "sub", UpstreamID: "m", Price: price{Provenance: provenanceIncluded}},
		},
	}
	after := snapshot{
		SchemaVersion: snapshotSchema,
		Endpoints: []endpoint{
			{ID: "sub", Provider: "p1", Protocol: "openai", Plan: planSubscription, Status: statusAvailable},
			{ID: "zero", Provider: "p2", Protocol: "openai", Plan: planPayg, Status: statusAvailable},
		},
		Bindings: []binding{
			{Model: "m", Endpoint: "zero", UpstreamID: "m", ForceModelOnly: true,
				Price: price{Provenance: provenanceExplicitZero, InputUSDPer1M: floatPtr(0), OutputUSDPer1M: floatPtr(0)}},
		},
	}
	report := audit(before, after)
	if !contains(report.Models.NewlyExplicitZero, "m") {
		t.Fatalf("explicit zero transition missing: %+v", report.Models)
	}
	if len(report.Models.NewlyMeteredOnly) != 0 {
		t.Fatalf("explicit zero misreported as paid transition: %v", report.Models.NewlyMeteredOnly)
	}
	if len(report.Routes.Added) != 1 || report.Routes.Added[0].Eligibility != "forced-only" {
		t.Fatalf("forced-only restriction not reported: %+v", report.Routes.Added)
	}
	if len(report.Routes.Removed) != 1 || report.Routes.Removed[0].Eligibility != "auto" {
		t.Fatalf("auto route removal not reported: %+v", report.Routes.Removed)
	}

	overflow := snapshot{
		SchemaVersion: snapshotSchema,
		Endpoints:     []endpoint{{ID: "overflow", Provider: "p3", Protocol: "anthropic", Plan: planPayg, Status: statusAvailable}},
		Bindings: []binding{{Model: "m", Endpoint: "overflow", UpstreamID: "m",
			SubscriptionOverflowOnly: true, Price: price{Provenance: provenancePayg}}},
	}
	if err := overflow.validate(); err != nil {
		t.Fatal(err)
	}
	overflowReport := audit(overflow, overflow)
	if !overflowReport.HasChanges && len(overflowReport.Review) == 0 {
		// Same snapshot has no changes; inspect the route summary classification.
		if got := summarize(overflow.Bindings[0], overflow.Endpoints[0]).Eligibility; got != "overflow-only" {
			t.Fatalf("overflow restriction = %q, want overflow-only", got)
		}
	}
}
