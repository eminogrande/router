package sqlc

import (
	"strings"
	"testing"
)

func TestInferenceAttemptOutcomeSignatureQueryCountsRecordedOperationsPerInstallation(t *testing.T) {
	query := getInferenceAttemptOutcomeSignatures
	if !strings.Contains(query, "MIN(attempt_index) FILTER (WHERE served) AS first_served_index") {
		t.Fatalf("served attempt index is not recorded per operation:\n%s", query)
	}
	if !strings.Contains(query, "MIN(attempt_index) FILTER (WHERE outcome = ANY($") {
		t.Fatalf("failed attempt index is not recorded per operation:\n%s", query)
	}
	if !strings.Contains(query, "first_failed_index < first_served_index") {
		t.Fatalf("rescue must require a failed attempt before the served attempt:\n%s", query)
	}
	if strings.Contains(query, "BOOL_OR(outcome = 'failed')") {
		t.Fatalf("any failed attempt would count as a rescue:\n%s", query)
	}
	if !strings.Contains(query, "GROUP BY installation_id, request_id, operation_id") {
		t.Fatalf("operations must be keyed by installation, request and operation:\n%s", query)
	}
	if strings.Contains(query, "GROUP BY request_id, operation_id") {
		t.Fatalf("query collapses two installations sharing a request id:\n%s", query)
	}
}

func TestInferenceAttemptOutcomeSignatureQuerySeparatesUserRequestsFromAncillaryOperations(t *testing.T) {
	query := getInferenceAttemptOutcomeSignatures
	for _, want := range []string{
		"BOOL_OR(purpose = ANY($",
		"::text[]",
		"WHERE user_facing",
		"GROUP BY installation_id, request_id\n",
		"'operation'::text AS kind",
		"'user_request'::text AS kind",
		"'telemetry'::text AS kind",
		"router.model_router_request_telemetry",
		"t.span_type = 'router.upstream'",
		"NOT EXISTS",
		"a.request_id = t.request_id",
		"a.created_at >= $",
		"a.created_at < $",
		"outcome = ANY($",
	} {
		if !strings.Contains(query, want) {
			t.Fatalf("query does not separate %q:\n%s", want, query)
		}
	}
	if strings.Contains(query, "SUM(attempt_index)") || strings.Contains(query, "COUNT(DISTINCT attempt_index)") {
		t.Fatalf("retries must not be counted:\n%s", query)
	}
}

func TestInferenceAttemptOutcomeSignatureQueryWindowsAttemptsAndTelemetry(t *testing.T) {
	query := getInferenceAttemptOutcomeSignatures
	for _, want := range []string{
		"created_at >= $",
		"created_at < $",
		"t.timestamp >= $",
		"t.timestamp < $",
	} {
		if !strings.Contains(query, want) {
			t.Fatalf("window boundary %q is missing:\n%s", want, query)
		}
	}
	if strings.Contains(query, "created_at <= $") || strings.Contains(query, "t.timestamp <= $") {
		t.Fatalf("the upper window boundary must be exclusive:\n%s", query)
	}
}
