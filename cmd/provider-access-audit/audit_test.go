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

	"weave-os/router/internal/providers"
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
	// Plan transition to explicit payg routes is flagged for review.
	if !contains(report.Models.NewlyMeteredOnly, "shared/model-alpha") || !contains(report.Review, "plan transition: model had an included or explicit-zero route before and is now available only through explicit payg plan routes: shared/model-alpha") {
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
			{Model: "m-decoy", Endpoint: "z", UpstreamID: "m", Price: price{Provenance: provenancePayg, InputUSDPer1M: floatPtr(1), OutputUSDPer1M: floatPtr(2)}},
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
			if providersPlan := endpoints[b.Endpoint].Plan; providersPlan != planSubscription {
				t.Fatalf("included provenance on %s plan endpoint %q", providersPlan, b.Endpoint)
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

func TestIdenticalReplayWithPersistentOutageAndWarningSaysNoChanges(t *testing.T) {
	doc := snapshot{
		SchemaVersion: snapshotSchema,
		Endpoints: []endpoint{
			{ID: "flaky", Provider: "vendor-flaky", Protocol: "openai", Plan: planSubscription, Status: statusListingFailed},
			{ID: "odd", Provider: "vendor-odd", Protocol: "anthropic", Plan: planPayg, Status: statusAvailable},
		},
		Bindings: []binding{
			{Model: "m-out", Endpoint: "flaky", UpstreamID: "out", Price: price{Provenance: provenanceIncluded}},
			{Model: "m-odd", Endpoint: "odd", UpstreamID: "odd", Price: price{Provenance: provenanceIncluded}},
		},
	}
	report := audit(doc, doc)
	if report.HasChanges {
		t.Fatalf("persistent outage and warning reported as changes: %+v", report)
	}
	if !strings.Contains(report.text(), "No changes.") {
		t.Fatalf("missing no changes line:\n%s", report.text())
	}
	unknowns := strings.Join(report.Unknowns, "\n")
	for _, want := range []string{
		"endpoint flaky: listing failed, access unknown (not a deliberate removal)",
		"m-odd via odd: included price on non-subscription plan payg",
	} {
		if !strings.Contains(unknowns, want) {
			t.Errorf("persistent unknown %q dropped:\n%s", want, unknowns)
		}
	}
	// A new outage with no bindings is still a state change.
	flipped := doc
	flipped.Endpoints = append([]endpoint(nil), doc.Endpoints...)
	flipped.Endpoints[1].Status = statusListingFailed
	if !audit(doc, flipped).HasChanges {
		t.Fatal("new listing failure not reported as a change")
	}
}

func TestMeteredOnlyRequiresEveryRemainingRouteExplicitlyMetered(t *testing.T) {
	endpoints := []endpoint{
		{ID: "sub", Provider: "p-sub", Protocol: "openai", Plan: planSubscription, Status: statusAvailable},
		{ID: "payg", Provider: "p-payg", Protocol: "openai", Plan: planPayg, Status: statusAvailable},
		{ID: "zero", Provider: "p-zero", Protocol: "openai", Plan: planPayg, Status: statusAvailable},
		{ID: "gap", Provider: "p-gap", Protocol: "openai", Plan: planPayg, Status: statusAvailable},
	}
	metered := binding{Model: "m", Endpoint: "payg", UpstreamID: "m", Price: price{Provenance: provenancePayg, InputUSDPer1M: floatPtr(1), OutputUSDPer1M: floatPtr(2)}}
	zero := binding{Model: "m", Endpoint: "zero", UpstreamID: "m", Price: price{Provenance: provenanceExplicitZero, InputUSDPer1M: floatPtr(0), OutputUSDPer1M: floatPtr(0)}}
	gap := binding{Model: "m", Endpoint: "gap", UpstreamID: "m", Price: price{Provenance: provenanceMissing}}
	included := binding{Model: "m", Endpoint: "sub", UpstreamID: "m", Price: price{Provenance: provenanceIncluded}}
	snap := func(bindings ...binding) snapshot {
		return snapshot{SchemaVersion: snapshotSchema, Endpoints: endpoints, Bindings: bindings}
	}
	cases := []struct {
		name       string
		before     snapshot
		after      snapshot
		metered    bool
		unknown    bool
		reviewHas  string
		reviewLack string
	}{
		{name: "metered plus explicit zero keeps a free route", before: snap(included), after: snap(metered, zero)},
		{name: "metered plus missing price is a payg plan transition with an unknown rate",
			before: snap(included), after: snap(metered, gap), metered: true,
			reviewHas: "plan transition: model had an included or explicit-zero route before and is now available only through explicit payg plan routes: m"},
		{name: "zero to metered is a payg plan transition", before: snap(zero), after: snap(metered), metered: true,
			reviewHas: "plan transition: model had an included or explicit-zero route before and is now available only through explicit payg plan routes: m"},
	}
	for _, tc := range cases {
		report := audit(tc.before, tc.after)
		// A missing rate on a payg plan route stays a separate unknown, not a plan downgrade.
		if tc.name == "metered plus missing price is a payg plan transition with an unknown rate" &&
			!contains(report.Unknowns, "m via gap: price missing, not treated as free") {
			t.Errorf("missing rate on payg plan not reported: %v", report.Unknowns)
		}
		if contains(report.Models.NewlyMeteredOnly, "m") != tc.metered {
			t.Errorf("%s: newly metered only = %v, want %v", tc.name, report.Models.NewlyMeteredOnly, tc.metered)
		}
		if contains(report.Models.NewlyUnknownPlan, "m") != tc.unknown {
			t.Errorf("%s: newly unknown price = %v, want %v", tc.name, report.Models.NewlyUnknownPlan, tc.unknown)
		}
		review := strings.Join(report.Review, "\n")
		if tc.reviewHas != "" && !strings.Contains(review, tc.reviewHas) {
			t.Errorf("%s: review missing %q: %v", tc.name, tc.reviewHas, report.Review)
		}
		if tc.reviewLack != "" && strings.Contains(review, tc.reviewLack) {
			t.Errorf("%s: review has %q: %v", tc.name, tc.reviewLack, report.Review)
		}
	}

	// An outage on the former included route is uncertainty, not a plan change.
	outageEndpoints := []endpoint{
		{ID: "sub", Provider: "p-sub", Protocol: "openai", Plan: planSubscription, Status: statusListingFailed},
		endpoints[1],
	}
	before := snapshot{SchemaVersion: snapshotSchema, Endpoints: endpoints[:2], Bindings: []binding{included}}
	after := snapshot{SchemaVersion: snapshotSchema, Endpoints: outageEndpoints, Bindings: []binding{included, metered}}
	report := audit(before, after)
	if contains(report.Models.NewlyMeteredOnly, "m") || contains(report.Models.NewlyUnknownPlan, "m") {
		t.Fatalf("outage reported as paid transition: %+v", report.Models)
	}
	if !contains(report.Models.UnknownDueToOutage, "m") {
		t.Fatalf("outage uncertainty missing: %+v", report.Models)
	}
}

func TestRouteChangeDetectsProviderAndProtocolChange(t *testing.T) {
	before := snapshot{
		SchemaVersion: snapshotSchema,
		Endpoints:     []endpoint{{ID: "ep", Provider: "vendor-a", Protocol: "openai", Plan: planPayg, Status: statusAvailable}},
		Bindings:      []binding{{Model: "m", Endpoint: "ep", UpstreamID: "m", Price: price{Provenance: provenancePayg, InputUSDPer1M: floatPtr(1), OutputUSDPer1M: floatPtr(2)}}},
	}
	after := before
	after.Endpoints = []endpoint{{ID: "ep", Provider: "vendor-b", Protocol: "anthropic", Plan: planPayg, Status: statusAvailable}}
	report := audit(before, after)
	if len(report.Routes.Changed) != 1 || report.Routes.Changed[0].Before.Provider != "vendor-a" || report.Routes.Changed[0].After.Protocol != "anthropic" {
		t.Fatalf("provider/protocol change not reported as route change: %+v", report.Routes.Changed)
	}
}

func TestLoadSnapshotRejectsIncompleteData(t *testing.T) {
	valid := `{"schema_version":"provider-access-snapshot-v1","endpoints":[],"bindings":[]}`
	if _, err := loadSnapshotFile(t, valid); err != nil {
		t.Fatalf("valid empty arrays rejected: %v", err)
	}
	bad := map[string]string{
		"missing endpoints":               `{"schema_version":"provider-access-snapshot-v1","bindings":[]}`,
		"missing bindings":                `{"schema_version":"provider-access-snapshot-v1","endpoints":[]}`,
		"null bindings":                   `{"schema_version":"provider-access-snapshot-v1","endpoints":[],"bindings":null}`,
		"trailing document":               valid + ` {}`,
		"trailing garbage":                valid + `x`,
		"explicit zero with nonzero rate": `{"schema_version":"provider-access-snapshot-v1","endpoints":[{"id":"e","provider":"p","protocol":"openai","plan":"payg","status":"available"}],"bindings":[{"model":"m","endpoint":"e","upstream_id":"m","price":{"provenance":"explicit_zero","input_usd_per_1m":0.5,"output_usd_per_1m":0}}]}`,
		"negative rate":                   `{"schema_version":"provider-access-snapshot-v1","endpoints":[{"id":"e","provider":"p","protocol":"openai","plan":"payg","status":"available"}],"bindings":[{"model":"m","endpoint":"e","upstream_id":"m","price":{"provenance":"catalog","input_usd_per_1m":-1,"output_usd_per_1m":2}}]}`,
	}
	for name, raw := range bad {
		if _, err := loadSnapshotFile(t, raw); err == nil {
			t.Errorf("%s: accepted malformed snapshot", name)
		}
	}
}

func loadSnapshotFile(t *testing.T, raw string) (snapshot, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "snap.json")
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	return loadSnapshot(path)
}

func TestEndpointPlanUsesOnlyExplicitPoolMetadata(t *testing.T) {
	for provider := range providers.ProviderFamilies {
		if !providers.IsCodeFastProvider(provider) && endpointPlan(provider) != planUnknown {
			t.Errorf("provider %s: plan inferred as %q without pool metadata", provider, endpointPlan(provider))
		}
	}
	if endpointPlan("unregistered-vendor") != planUnknown {
		t.Fatal("unregistered vendor plan not unknown")
	}
}

// Plan access and numeric rates are separate facts: an explicit payg plan proves the
// plan transition, a missing rate is reported as unknown and never upgrades or
// downgrades the plan claim.
func TestPlanTransitionSeparatesPlanFromRate(t *testing.T) {
	sub := endpoint{ID: "sub", Provider: "p-sub", Protocol: "openai", Plan: planSubscription, Status: statusAvailable}
	payg := endpoint{ID: "payg", Provider: "p-payg", Protocol: "openai", Plan: planPayg, Status: statusAvailable}
	unknownPlan := endpoint{ID: "other", Provider: "p-other", Protocol: "openai", Plan: planUnknown, Status: statusAvailable}
	included := binding{Model: "m", Endpoint: "sub", UpstreamID: "m", Price: price{Provenance: provenanceIncluded}}
	zero := binding{Model: "m", Endpoint: "zeroEP", UpstreamID: "m", Price: price{Provenance: provenanceExplicitZero, InputUSDPer1M: floatPtr(0), OutputUSDPer1M: floatPtr(0)}}
	zeroEP := endpoint{ID: "zeroEP", Provider: "p-zero", Protocol: "openai", Plan: planPayg, Status: statusAvailable}
	snap := func(eps []endpoint, bindings ...binding) snapshot {
		return snapshot{SchemaVersion: snapshotSchema, Endpoints: eps, Bindings: bindings}
	}
	cases := []struct {
		name        string
		before      snapshot
		after       snapshot
		metered     bool
		unknownFlag bool
		rateUnknown string
	}{
		{name: "included subscription plus payg, then only payg without numbers",
			before: snap([]endpoint{sub, payg}, included,
				binding{Model: "m", Endpoint: "payg", UpstreamID: "m", Price: price{Provenance: provenancePayg, InputUSDPer1M: floatPtr(1), OutputUSDPer1M: floatPtr(2)}}),
			after:       snap([]endpoint{sub, payg}, binding{Model: "m", Endpoint: "payg", UpstreamID: "m", Price: price{Provenance: provenancePayg}}),
			metered:     true,
			rateUnknown: "m via payg: payg price without rates, rate unknown"},
		{name: "explicit zero plus payg, then only payg without numbers",
			before: snap([]endpoint{sub, payg, zeroEP}, zero,
				binding{Model: "m", Endpoint: "payg", UpstreamID: "m", Price: price{Provenance: provenancePayg, InputUSDPer1M: floatPtr(1), OutputUSDPer1M: floatPtr(2)}}),
			after:       snap([]endpoint{sub, payg, zeroEP}, binding{Model: "m", Endpoint: "payg", UpstreamID: "m", Price: price{Provenance: provenancePayg}}),
			metered:     true,
			rateUnknown: "m via payg: payg price without rates, rate unknown"},
		{name: "positive catalog numbers on an unknown plan are not a payg plan",
			before:      snap([]endpoint{sub, unknownPlan}, included),
			after:       snap([]endpoint{sub, unknownPlan}, binding{Model: "m", Endpoint: "other", UpstreamID: "m", Price: price{Provenance: provenanceCatalog, InputUSDPer1M: floatPtr(1), OutputUSDPer1M: floatPtr(2)}}),
			unknownFlag: true,
		},
		{name: "payg plan with a zero input rate is still a payg plan",
			before:  snap([]endpoint{sub, payg}, included),
			after:   snap([]endpoint{sub, payg}, binding{Model: "m", Endpoint: "payg", UpstreamID: "m", Price: price{Provenance: provenancePayg, InputUSDPer1M: floatPtr(0), OutputUSDPer1M: floatPtr(2)}}),
			metered: true,
		},
	}
	for _, tc := range cases {
		report := audit(tc.before, tc.after)
		if got := contains(report.Models.NewlyMeteredOnly, "m"); got != tc.metered {
			t.Errorf("%s: newly metered only = %v, want %v", tc.name, report.Models.NewlyMeteredOnly, tc.metered)
		}
		if got := contains(report.Models.NewlyUnknownPlan, "m"); got != tc.unknownFlag {
			t.Errorf("%s: newly unknown price = %v, want %v", tc.name, report.Models.NewlyUnknownPlan, tc.unknownFlag)
		}
		if tc.metered && !contains(report.Review, "plan transition: model had an included or explicit-zero route before and is now available only through explicit payg plan routes: m") {
			t.Errorf("%s: plan transition review missing: %v", tc.name, report.Review)
		}
		unknowns := strings.Join(report.Unknowns, "\n")
		if tc.rateUnknown != "" && !strings.Contains(unknowns, tc.rateUnknown) {
			t.Errorf("%s: unknown rate %q missing:\n%s", tc.name, tc.rateUnknown, unknowns)
		}
		if tc.rateUnknown == "" && strings.Contains(unknowns, "rate unknown") {
			t.Errorf("%s: unexpected rate unknown:\n%s", tc.name, unknowns)
		}
		if strings.Contains(strings.Join(report.Review, "\n"), "explicit metered rates") {
			t.Errorf("%s: review conflates plan and rate: %v", tc.name, report.Review)
		}
	}
}

func TestOutageOnFormerIncludedRouteIsNotExplicitZeroTransition(t *testing.T) {
	sub := endpoint{ID: "sub", Provider: "p-sub", Protocol: "openai", Plan: planSubscription, Status: statusAvailable}
	zero := endpoint{ID: "zero", Provider: "p-zero", Protocol: "openai", Plan: planPayg, Status: statusAvailable}
	included := binding{Model: "m", Endpoint: "sub", UpstreamID: "m", Price: price{Provenance: provenanceIncluded}}
	explicitZero := binding{Model: "m", Endpoint: "zero", UpstreamID: "m", Price: price{Provenance: provenanceExplicitZero, InputUSDPer1M: floatPtr(0), OutputUSDPer1M: floatPtr(0)}}
	before := snapshot{SchemaVersion: snapshotSchema, Endpoints: []endpoint{sub, zero}, Bindings: []binding{included, explicitZero}}
	failed := sub
	failed.Status = statusListingFailed
	after := snapshot{SchemaVersion: snapshotSchema, Endpoints: []endpoint{failed, zero}, Bindings: []binding{included, explicitZero}}
	report := audit(before, after)
	if contains(report.Models.NewlyExplicitZero, "m") || contains(report.Models.NewlyMeteredOnly, "m") {
		t.Fatalf("outage reported as plan transition: %+v", report.Models)
	}
	if !contains(report.Models.UnknownDueToOutage, "m") {
		t.Fatalf("outage uncertainty missing: %+v", report.Models)
	}
}

func TestAutoLossHiddenByOutageIsUncertainty(t *testing.T) {
	endpoints := func(aStatus string) []endpoint {
		return []endpoint{
			{ID: "auto-a", Provider: "p-a", Protocol: "openai", Plan: planPayg, Status: aStatus},
			{ID: "rest-c", Provider: "p-c", Protocol: "openai", Plan: planPayg, Status: statusAvailable},
		}
	}
	catalogPrice := price{Provenance: provenanceCatalog, InputUSDPer1M: floatPtr(1), OutputUSDPer1M: floatPtr(2)}
	autoRoute := binding{Model: "m", Endpoint: "auto-a", UpstreamID: "m", Price: catalogPrice}
	caseList := []struct {
		name     string
		force    bool
		overflow bool
	}{
		{name: "forced-only remains", force: true},
		{name: "overflow-only remains", overflow: true},
	}
	for _, tc := range caseList {
		t.Run(tc.name, func(t *testing.T) {
			remaining := binding{Model: "m", Endpoint: "rest-c", UpstreamID: "m",
				ForceModelOnly: tc.force, SubscriptionOverflowOnly: tc.overflow, Price: catalogPrice}
			before := snapshot{
				SchemaVersion: snapshotSchema,
				Endpoints:     endpoints(statusAvailable),
				Bindings:      []binding{autoRoute, remaining},
			}
			after := snapshot{
				SchemaVersion: snapshotSchema,
				Endpoints:     endpoints(statusListingFailed),
				Bindings:      []binding{remaining},
			}
			report := audit(before, after)
			if contains(report.Models.LostAutoStillForced, "m") {
				t.Fatalf("outage reported as Auto loss: %+v", report.Models)
			}
			if strings.Contains(strings.Join(report.Review, "\n"), "Auto eligibility lost") {
				t.Fatalf("outage added Auto-loss review flag: %v", report.Review)
			}
			if !contains(report.Models.UnknownDueToOutage, "m") {
				t.Fatalf("outage uncertainty missing: %+v", report.Models)
			}
		})
	}

	remaining := binding{Model: "m", Endpoint: "rest-c", UpstreamID: "m", ForceModelOnly: true, Price: catalogPrice}
	before := snapshot{
		SchemaVersion: snapshotSchema,
		Endpoints:     endpoints(statusAvailable),
		Bindings:      []binding{autoRoute, remaining},
	}
	after := snapshot{
		SchemaVersion: snapshotSchema,
		Endpoints:     endpoints(statusAvailable),
		Bindings:      []binding{remaining},
	}
	report := audit(before, after)
	if !contains(report.Models.LostAutoStillForced, "m") {
		t.Fatalf("deliberate Auto route removal not flagged: %+v", report.Models)
	}
	if !contains(report.Review, "Auto eligibility lost; remaining available routes are forced-only or overflow-only: m") {
		t.Fatalf("deliberate Auto loss review missing: %v", report.Review)
	}
	if contains(report.Models.UnknownDueToOutage, "m") {
		t.Fatalf("deliberate Auto removal reported as outage: %+v", report.Models)
	}
}

func TestIncludedRouteHiddenByFailedNewEndpointIsOutage(t *testing.T) {
	paygEP := endpoint{ID: "payg-p", Provider: "p-p", Protocol: "openai", Plan: planPayg, Status: statusAvailable}
	paygBinding := binding{Model: "m", Endpoint: "payg-p", UpstreamID: "m",
		Price: price{Provenance: provenancePayg, InputUSDPer1M: floatPtr(1), OutputUSDPer1M: floatPtr(2)}}
	includedBinding := binding{Model: "m", Endpoint: "sub-a", UpstreamID: "m", Price: price{Provenance: provenanceIncluded}}
	before := snapshot{
		SchemaVersion: snapshotSchema,
		Endpoints: []endpoint{
			{ID: "sub-a", Provider: "p-a", Protocol: "openai", Plan: planSubscription, Status: statusAvailable},
			paygEP,
		},
		Bindings: []binding{includedBinding, paygBinding},
	}
	after := snapshot{
		SchemaVersion: snapshotSchema,
		Endpoints: []endpoint{
			paygEP,
			{ID: "sub-n", Provider: "p-n", Protocol: "openai", Plan: planSubscription, Status: statusListingFailed},
		},
		Bindings: []binding{
			paygBinding,
			{Model: "m", Endpoint: "sub-n", UpstreamID: "m", Price: price{Provenance: provenanceIncluded}},
		},
	}
	report := audit(before, after)
	if contains(report.Models.NewlyMeteredOnly, "m") {
		t.Fatalf("outage hidden included route reported as metered-only: %+v", report.Models)
	}
	if strings.Contains(strings.Join(report.Review, "\n"), "plan transition") {
		t.Fatalf("outage hidden included route added plan review: %v", report.Review)
	}
	if !contains(report.Models.UnknownDueToOutage, "m") {
		t.Fatalf("outage uncertainty missing: %+v", report.Models)
	}

	controlAfter := snapshot{
		SchemaVersion: snapshotSchema,
		Endpoints:     []endpoint{paygEP},
		Bindings:      []binding{paygBinding},
	}
	control := audit(before, controlAfter)
	if !contains(control.Models.NewlyMeteredOnly, "m") {
		t.Fatalf("deliberate included removal not metered-only: %+v", control.Models)
	}
	if !contains(control.Review, "plan transition: model had an included or explicit-zero route before and is now available only through explicit payg plan routes: m") {
		t.Fatalf("deliberate included removal review missing: %v", control.Review)
	}
	if contains(control.Models.UnknownDueToOutage, "m") {
		t.Fatalf("deliberate included removal reported as outage: %+v", control.Models)
	}
}

func TestDeliberateRemovalWithPersistentOutageIsLastRouteLoss(t *testing.T) {
	catalogPrice := price{Provenance: provenanceCatalog, InputUSDPer1M: floatPtr(1), OutputUSDPer1M: floatPtr(2)}
	before := snapshot{
		SchemaVersion: snapshotSchema,
		Endpoints: []endpoint{
			{ID: "avail-a", Provider: "p-a", Protocol: "openai", Plan: planPayg, Status: statusAvailable},
			{ID: "flaky-b", Provider: "p-b", Protocol: "openai", Plan: planPayg, Status: statusListingFailed},
		},
		Bindings: []binding{
			{Model: "m", Endpoint: "avail-a", UpstreamID: "m", Price: catalogPrice},
			{Model: "m", Endpoint: "flaky-b", UpstreamID: "m", Price: catalogPrice},
		},
	}
	after := snapshot{
		SchemaVersion: snapshotSchema,
		Endpoints: []endpoint{
			{ID: "flaky-b", Provider: "p-b", Protocol: "openai", Plan: planPayg, Status: statusListingFailed},
			{ID: "avail-a", Provider: "p-a", Protocol: "openai", Plan: planPayg, Status: statusAvailable},
		},
		Bindings: []binding{
			{Model: "m", Endpoint: "flaky-b", UpstreamID: "m", Price: catalogPrice},
		},
	}
	report := audit(before, after)
	if !contains(report.Models.LostLastRoute, "m") {
		t.Fatalf("deliberate removal with persistent outage not last-route loss: %+v", report.Models)
	}
	if !contains(report.Review, "model lost its last available route: m") {
		t.Fatalf("last-route review missing: %v", report.Review)
	}
	if contains(report.Models.UnknownDueToOutage, "m") {
		t.Fatalf("persistent outage misreported as new outage: %+v", report.Models)
	}

	controlAfter := snapshot{
		SchemaVersion: snapshotSchema,
		Endpoints: []endpoint{
			{ID: "avail-a", Provider: "p-a", Protocol: "openai", Plan: planPayg, Status: statusListingFailed},
			{ID: "flaky-b", Provider: "p-b", Protocol: "openai", Plan: planPayg, Status: statusListingFailed},
		},
		Bindings: []binding{
			{Model: "m", Endpoint: "flaky-b", UpstreamID: "m", Price: catalogPrice},
		},
	}
	control := audit(before, controlAfter)
	if !contains(control.Models.UnknownDueToOutage, "m") {
		t.Fatalf("new outage uncertainty missing: %+v", control.Models)
	}
	if contains(control.Models.LostLastRoute, "m") {
		t.Fatalf("new outage reported as last-route loss: %+v", control.Models)
	}
}
