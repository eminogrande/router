package sqlc

import (
	"strings"
	"testing"
)

func TestInferenceAttemptOutcomeQueriesCountRecordedOperationsPerInstallation(t *testing.T) {
	for name, query := range map[string]string{
		"scoped": getInferenceAttemptOutcomes,
		"all":    getInferenceAttemptOutcomesAll,
	} {
		t.Run(name, func(t *testing.T) {
			if !strings.Contains(query, "MIN(attempt_index) FILTER (WHERE outcome = 'served')") {
				t.Fatalf("served attempt index is not recorded per operation:\n%s", query)
			}
			if !strings.Contains(query, "MIN(attempt_index) FILTER (WHERE outcome = 'failed')") {
				t.Fatalf("failed attempt index is not recorded per operation:\n%s", query)
			}
			if !strings.Contains(query, "first_failed_index < first_served_index") {
				t.Fatalf("rescue must require a failed attempt before the served attempt:\n%s", query)
			}
			if strings.Contains(query, "BOOL_OR(outcome = 'failed')") {
				t.Fatalf("any failed attempt would count as a rescue:\n%s", query)
			}
		})
	}
	if !strings.Contains(getInferenceAttemptOutcomesAll, "GROUP BY installation_id, request_id, operation_id") {
		t.Fatalf("all-installation query must group by installation_id:\n%s", getInferenceAttemptOutcomesAll)
	}
	if strings.Contains(getInferenceAttemptOutcomesAll, "GROUP BY request_id, operation_id") {
		t.Fatalf("all-installation query collapses two installations sharing a request id:\n%s", getInferenceAttemptOutcomesAll)
	}
}
