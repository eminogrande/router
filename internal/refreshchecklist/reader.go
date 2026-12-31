// Package refreshchecklist reads the checklist report that the operator's
// offline command (scripts/nuri_refresh_checklist.py --json-out) writes. It is
// a read-only adapter: it starts nothing, polls nothing, and keeps only the
// per-step evidence the dashboard shows, never the report's local file paths,
// hashes or detail payloads.
package refreshchecklist

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"

	"weave-os/router/internal/router/catalog"
)

const (
	reportSchema     = "nuri-refresh-checklist-v1"
	maxReportBytes   = 1 << 20
	errorReportLimit = "checklist report exceeds size limit"
)

// FileReader reads one checklist report file. The path is operator
// configuration; the router never writes it and never runs the checklist.
type FileReader struct {
	path string
}

func NewFileReader(path string) *FileReader {
	return &FileReader{path: path}
}

var _ catalog.RefreshChecklistReader = (*FileReader)(nil)

type fileReport struct {
	SchemaVersion string     `json:"schema_version"`
	AsOf          string     `json:"as_of"`
	MaxAgeHours   float64    `json:"max_age_hours"`
	Overall       string     `json:"overall"`
	Steps         []fileStep `json:"steps"`
}

type fileStep struct {
	Step     string   `json:"step"`
	State    string   `json:"state"`
	Reason   *string  `json:"reason"`
	AgeHours *float64 `json:"age_hours"`
}

var states = map[string]struct{}{
	"pass": {}, "review": {}, "failed": {}, "missing": {}, "stale": {},
}

var overalls = map[string]struct{}{
	"pass": {}, "review": {}, "failed": {}, "missing": {},
}

// ReadRefreshChecklist reads and validates the configured report. A missing
// file is found=false with no error. A report with another schema, a malformed
// body, or an oversized file is an error; the caller keeps every step unknown
// rather than guessing. Unknown step states or ids are dropped.
func (r *FileReader) ReadRefreshChecklist(ctx context.Context) (catalog.RefreshChecklist, bool, error) {
	if err := ctx.Err(); err != nil {
		return catalog.RefreshChecklist{}, false, err
	}
	file, err := os.Open(r.path)
	if errors.Is(err, os.ErrNotExist) {
		return catalog.RefreshChecklist{}, false, nil
	}
	if err != nil {
		return catalog.RefreshChecklist{}, false, err
	}
	defer file.Close()
	body, err := io.ReadAll(io.LimitReader(file, maxReportBytes+1))
	if err != nil {
		return catalog.RefreshChecklist{}, false, err
	}
	if len(body) > maxReportBytes {
		return catalog.RefreshChecklist{}, false, errors.New(errorReportLimit)
	}
	return parseReport(body)
}

func parseReport(body []byte) (catalog.RefreshChecklist, bool, error) {
	var raw fileReport
	if err := json.Unmarshal(body, &raw); err != nil {
		return catalog.RefreshChecklist{}, false, err
	}
	if raw.SchemaVersion != reportSchema {
		return catalog.RefreshChecklist{}, false, errors.New("unsupported checklist report schema")
	}
	out := catalog.RefreshChecklist{AsOf: raw.AsOf, MaxAgeHours: raw.MaxAgeHours}
	if _, ok := overalls[raw.Overall]; ok {
		out.Overall = raw.Overall
	}
	for _, step := range raw.Steps {
		if _, ok := states[step.State]; !ok {
			continue
		}
		if step.Step == "" {
			continue
		}
		entry := catalog.RefreshChecklistStep{ID: step.Step, State: step.State, AgeHours: step.AgeHours}
		if step.Reason != nil {
			entry.Reason = *step.Reason
		}
		out.Steps = append(out.Steps, entry)
	}
	return out, true, nil
}
