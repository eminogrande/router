package refreshchecklist

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const sampleReport = `{
  "schema_version": "nuri-refresh-checklist-v1",
  "as_of": "2026-12-30T08:00:00Z",
  "max_age_hours": 24,
  "overall": "review",
  "verified_served": null,
  "release_ready": false,
  "counts": {"pass": 1, "review": 1, "failed": 0, "missing": 6, "stale": 0},
  "steps": [
    {"step": "discover", "state": "pass", "input": "/home/operator/private/findings.json",
     "sha256": "abc", "age_hours": 2.5, "reason": null, "detail": {"providers": 3}},
    {"step": "normalize", "state": "review", "input": null, "sha256": null,
     "age_hours": 1, "reason": "2 unpriced offers need review", "detail": {}},
    {"step": "probe", "state": "mystery", "input": null, "sha256": null,
     "age_hours": null, "reason": "unknown state", "detail": {}}
  ]
}`

func writeReport(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "refresh-checklist.json")
	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	return path
}

func TestReadRefreshChecklistMapsEvidenceAndDropsLocalPathsAndDetail(t *testing.T) {
	path := writeReport(t, sampleReport)
	report, found, err := NewFileReader(path).ReadRefreshChecklist(context.Background())
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, "2026-12-30T08:00:00Z", report.AsOf)
	assert.InDelta(t, 24, report.MaxAgeHours, 1e-9)
	assert.Equal(t, "review", report.Overall)
	require.Len(t, report.Steps, 2, "a state this build does not know is dropped, never guessed")
	assert.Equal(t, "discover", report.Steps[0].ID)
	assert.Equal(t, "pass", report.Steps[0].State)
	require.NotNil(t, report.Steps[0].AgeHours)
	assert.InDelta(t, 2.5, *report.Steps[0].AgeHours, 1e-9)
	assert.Empty(t, report.Steps[0].Reason)
	assert.Equal(t, "normalize", report.Steps[1].ID)
	assert.Equal(t, "review", report.Steps[1].State)
	assert.Equal(t, "2 unpriced offers need review", report.Steps[1].Reason)
}

func TestReadRefreshChecklistMissingReportIsNotAnError(t *testing.T) {
	report, found, err := NewFileReader(filepath.Join(t.TempDir(), "absent.json")).ReadRefreshChecklist(context.Background())
	require.NoError(t, err)
	assert.False(t, found)
	assert.Empty(t, report.Steps)
}

func TestReadRefreshChecklistRejectsMalformedOrForeignReports(t *testing.T) {
	for name, body := range map[string]string{
		"not json":         `{`,
		"wrong schema":     `{"schema_version":"nuri-refresh-checklist-v2","steps":[]}`,
		"no schema":        `{"steps":[]}`,
		"unsupported type": `[]`,
	} {
		t.Run(name, func(t *testing.T) {
			_, found, err := NewFileReader(writeReport(t, body)).ReadRefreshChecklist(context.Background())
			assert.False(t, found)
			assert.Error(t, err)
		})
	}
}

func TestReadRefreshChecklistDropsUnknownOverallAndHonorsContext(t *testing.T) {
	body := `{"schema_version":"nuri-refresh-checklist-v1","as_of":"2026-12-30T08:00:00Z","max_age_hours":24,"overall":"future-word","steps":[]}`
	report, found, err := NewFileReader(writeReport(t, body)).ReadRefreshChecklist(context.Background())
	require.NoError(t, err)
	assert.True(t, found)
	assert.Empty(t, report.Overall)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err = NewFileReader(writeReport(t, sampleReport)).ReadRefreshChecklist(ctx)
	assert.Error(t, err)
}

// A report that names one step twice with contradictory states is not evidence
// for either state: the step is dropped so the Health view keeps it unknown,
// never the first (possibly passing) word.
func TestReadRefreshChecklistContradictoryStepStaysUnknown(t *testing.T) {
	body := `{
	  "schema_version": "nuri-refresh-checklist-v1",
	  "as_of": "2026-12-30T08:00:00Z",
	  "max_age_hours": 24,
	  "overall": "pass",
	  "steps": [
	    {"step": "discover", "state": "pass", "age_hours": 1},
	    {"step": "discover", "state": "failed", "reason": "probe refused"},
	    {"step": "normalize", "state": "review", "reason": "2 unpriced offers"}
	  ]
	}`
	report, found, err := NewFileReader(writeReport(t, body)).ReadRefreshChecklist(context.Background())
	require.NoError(t, err)
	assert.True(t, found)
	for _, step := range report.Steps {
		assert.NotEqual(t, "discover", step.ID, "a contradictory step is dropped, never read as pass")
	}
	require.Len(t, report.Steps, 1)
	assert.Equal(t, "normalize", report.Steps[0].ID)
	assert.Equal(t, "review", report.Steps[0].State)
}
