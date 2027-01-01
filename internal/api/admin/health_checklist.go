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

type HealthRefreshChecklist struct {
	Status      string  `json:"status"`
	AsOf        string  `json:"as_of,omitempty"`
	MaxAgeHours float64 `json:"max_age_hours,omitempty"`
	Overall     string  `json:"overall,omitempty"`
}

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

func healthStepViews(evidence map[string]catalog.RefreshChecklistStep) []HealthStep {
	steps := make([]HealthStep, 0, len(healthRefreshSteps))
	for _, step := range healthRefreshSteps {
		view := step
		view.Status = HealthStepStatusUnknown
		view.RunbookURL = healthStepRunbookURL
		if entry, ok := evidence[step.ID]; ok {
			view.State, view.Reason, view.AgeHours = entry.State, entry.Reason, entry.AgeHours
			view.Status = healthStepStatus(entry.State)
		}
		steps = append(steps, view)
	}
	return steps
}

func healthSnapshotTime(checklist HealthRefreshChecklist) string {
	if checklist.Status != healthChecklistStatusOK || checklist.AsOf == "" {
		return HealthStepStatusUnknown
	}
	return checklist.AsOf
}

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
