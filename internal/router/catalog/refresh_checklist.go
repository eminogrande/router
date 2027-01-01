package catalog

import "context"

type RefreshChecklist struct {
	AsOf        string
	MaxAgeHours float64
	Overall     string
	Steps       []RefreshChecklistStep
}

type RefreshChecklistStep struct {
	ID       string
	State    string
	Reason   string
	AgeHours *float64
}

type RefreshChecklistReader interface {
	ReadRefreshChecklist(ctx context.Context) (report RefreshChecklist, found bool, err error)
}
