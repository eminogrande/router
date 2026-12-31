package admin

import (
	"weave-os/router/internal/observability"
	"weave-os/router/internal/router/catalog"

	"github.com/gin-gonic/gin"
)

const (
	HealthStepStatusObserved = "observed"
	HealthStepStatusFailed   = "failed"

	healthChecklistStatusOK          = "ok"
	healthChecklistStatusUnknown     = "unknown"
	healthChecklistStatusUnavailable = "unavailable"
)

// HealthRefreshChecklist is the verdict the operator's checklist report wrote
// (as_of, overall and the staleness limit it judged against). Steps carry the
// per-step evidence; this block alone never claims a step passed.
type HealthRefreshChecklist struct {
	Status      string  `json:"status"`
	AsOf        string  `json:"as_of,omitempty"`
	MaxAgeHours float64 `json:"max_age_hours,omitempty"`
	Overall     string  `json:"overall,omitempty"`
}

// refreshChecklist reads the latest report when a reader is wired. No reader
// or no report keeps every step unknown; a report that cannot be read is
// unavailable, never a pass and never a crash of the rest of the page.
func (h HealthOverviewHandler) refreshChecklist(c *gin.Context) (HealthRefreshChecklist, map[string]catalog.RefreshChecklistStep) {
	out := HealthRefreshChecklist{Status: healthChecklistStatusUnknown}
	evidence := map[string]catalog.RefreshChecklistStep{}
	if h.Checklist == nil {
		return out, evidence
	}
	report, found, err := h.Checklist.ReadRefreshChecklist(c.Request.Context())
	if err != nil {
		observability.FromGin(c).Warn("Health overview could not read the refresh checklist report", "err", err)
		out.Status = healthChecklistStatusUnavailable
		return out, evidence
	}
	if !found {
		return out, evidence
	}
	out.Status = healthChecklistStatusOK
	out.AsOf, out.MaxAgeHours, out.Overall = report.AsOf, report.MaxAgeHours, report.Overall
	for _, step := range report.Steps {
		if _, dup := evidence[step.ID]; dup {
			continue
		}
		evidence[step.ID] = step
	}
	return out, evidence
}

// healthStepViews keeps the eight steps of the checklist script in their exact
// ids and order and attaches the report's evidence by id. A step the report
// did not name, or named with a state this build does not know, stays unknown.
func healthStepViews(evidence map[string]catalog.RefreshChecklistStep) []HealthStep {
	steps := make([]HealthStep, 0, len(healthRefreshSteps))
	for _, step := range healthRefreshSteps {
		view := step
		view.Status = HealthStepStatusUnknown
		if entry, ok := evidence[step.ID]; ok {
			view.State, view.Reason, view.AgeHours = entry.State, entry.Reason, entry.AgeHours
			view.Status = healthStepStatus(entry.State)
		}
		steps = append(steps, view)
	}
	return steps
}

// healthStepStatus keeps the tri-state vocabulary older clients read: only a
// pass is observed and only a failed state is failed; review, missing, stale
// and absent evidence read unknown, while State carries the exact report word.
func healthStepStatus(state string) string {
	switch state {
	case "pass":
		return HealthStepStatusObserved
	case "failed":
		return HealthStepStatusFailed
	default:
		return HealthStepStatusUnknown
	}
}
