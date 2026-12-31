package policyclient

import (
	"encoding/json"
	"fmt"
)

type PolicyStatusError struct {
	Status  int
	Message string
}

func (e *PolicyStatusError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("policy sidecar status %d: %s", e.Status, e.Message)
	}
	return fmt.Sprintf("policy sidecar status %d", e.Status)
}

func (e *PolicyStatusError) SidecarStatus() (int, bool) {
	return e.Status, true
}

func policyStatusError(status int, payload []byte) error {
	var parsed struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(payload, &parsed)
	return &PolicyStatusError{Status: status, Message: parsed.Error}
}

func readFailureWithStatus(status int, payload []byte, readFailure error) error {
	return fmt.Errorf("%w: %w", policyStatusError(status, payload), readFailure)
}
