package handover

type Outcome struct {
	Invoked               bool
	LatencyMS             int64
	SummaryTokens         int
	FallbackToFullHistory bool
	SummaryUsage          Usage
	summaryUsages         []Usage
}

func (o *Outcome) RecordSummaryUsage(usage Usage) {
	if o.SummaryUsage.Model == "" {
		o.SummaryUsage = usage
	}
	o.summaryUsages = append(o.summaryUsages, usage)
}

func (o Outcome) SummaryUsages() []Usage {
	if len(o.summaryUsages) == 0 {
		if o.SummaryUsage.Model == "" {
			return nil
		}
		return []Usage{o.SummaryUsage}
	}
	return o.summaryUsages
}
