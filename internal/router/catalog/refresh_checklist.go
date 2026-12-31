package catalog

import "context"

// RefreshChecklist is the latest operator checklist report from
// scripts/nuri_refresh_checklist.py (#388): the evidence behind the eight
// catalog-refresh steps. The router only reads the report the checklist
// command wrote; it never runs a step, a probe or a refresh itself.
type RefreshChecklist struct {
	AsOf        string
	MaxAgeHours float64
	Overall     string
	Steps       []RefreshChecklistStep
}

// RefreshChecklistStep is one step's evidence in the report. State is one of
// pass, review, failed, missing or stale. Reason is the current blocker the
// operator has to resolve before the step can pass.
type RefreshChecklistStep struct {
	ID       string
	State    string
	Reason   string
	AgeHours *float64
}

// RefreshChecklistReader reads the latest checklist report. A report that does
// not exist yields found=false and no error: the caller shows every step
// unknown rather than treating absence as a pass or as a failure. An unreadable
// or malformed report yields an error.
type RefreshChecklistReader interface {
	ReadRefreshChecklist(ctx context.Context) (report RefreshChecklist, found bool, err error)
}
