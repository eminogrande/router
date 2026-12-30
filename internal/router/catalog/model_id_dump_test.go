package catalog

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

// TestDumpIdentityCandidates writes every catalog id with the candidates the Go
// rewrite rules produce, so bench/nuri/public_scores.py can freeze the catalog and
// check its Python port of the rules against Go. Skipped unless
// NURI_CATALOG_IDENTITY_DUMP names the output file.
func TestDumpIdentityCandidates(t *testing.T) {
	out := os.Getenv("NURI_CATALOG_IDENTITY_DUMP")
	if out == "" {
		t.Skip("set NURI_CATALOG_IDENTITY_DUMP=<path> to write the id/candidate dump")
	}
	ids := make([]string, 0, len(Models))
	candidates := make(map[string][]string, len(Models))
	for _, model := range Models {
		ids = append(ids, model.ID)
		candidates[model.ID] = ModelIDCandidates(model.ID)
	}
	sort.Strings(ids)
	encoded, err := json.MarshalIndent(map[string]any{"catalog_ids": ids, "identity_candidates": candidates}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, append(encoded, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}
