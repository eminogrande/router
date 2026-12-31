package providers

import (
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"

	"weave-os/router/internal/jsonpath"
)

var ErrUnknownModelListShape = errors.New("model listing response has no recognizable model list")

type ModelListFailureCategory string

const (
	ModelListFailureUpstreamStatus ModelListFailureCategory = "upstream_status"
)

const MaxModelListErrorBytes = 8 * 1024

var modelListUpstreamCodes = map[string]struct{}{
	"api_key_required":            {},
	"invalid_api_key":             {},
	"api_key_not_found":           {},
	"turnstile_required":          {},
	"forbidden":                   {},
	"permission_error":            {},
	"authentication_error":        {},
	"not_found_error":             {},
	"no_active_package":           {},
	"package_not_active":          {},
	"insufficient_wallet_balance": {},
	"insufficient_credits":        {},
	"insufficient_quota":          {},
	"model_not_included":          {},
	"model_access_denied":         {},
}

type ModelListHTTPStatusError struct {
	Status       int
	Category     ModelListFailureCategory
	UpstreamCode string
}

func (e *ModelListHTTPStatusError) Error() string {
	return fmt.Sprintf("model listing failed with status %d (%s)", e.Status, e.Category)
}

func NewModelListStatusError(status int) error {
	return &ModelListHTTPStatusError{Status: status, Category: ModelListFailureUpstreamStatus}
}

func NewModelListStatusErrorFromReader(status int, body io.Reader) error {
	return &ModelListHTTPStatusError{
		Status:       status,
		Category:     ModelListFailureUpstreamStatus,
		UpstreamCode: ModelListUpstreamCode(body),
	}
}

func ModelListUpstreamCode(body io.Reader) string {
	if body == nil {
		return ""
	}
	limited := io.LimitReader(body, MaxModelListErrorBytes)
	capped, err := io.ReadAll(limited)
	if err != nil && len(capped) == 0 {
		return ""
	}
	root := jsonpath.ParseBytes(capped)
	if !root.IsObject() {
		return ""
	}
	for _, path := range []string{"error.code", "error.type", "error.details.error_code"} {
		raw := strings.TrimSpace(root.Get(path).Str)
		if raw == "" || len(raw) > maxModelListUpstreamCodeLen {
			continue
		}
		code := strings.ToLower(raw)
		if _, ok := modelListUpstreamCodes[code]; ok {
			return code
		}
	}
	return ""
}

const maxModelListUpstreamCodeLen = 64

func ParseModelIDs(body []byte) ([]string, error) {
	entries, err := ParseModelEntries(body)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(entries))
	for _, entry := range entries {
		ids = append(ids, entry.ID)
	}
	return ids, nil
}

func ParseModelEntries(body []byte) ([]ModelListEntry, error) {
	entries := jsonpath.GetBytes(body, "data")
	if !entries.IsArray() {
		entries = jsonpath.GetBytes(body, "models")
	}
	if !entries.IsArray() {
		return nil, ErrUnknownModelListShape
	}

	seen := make(map[string]struct{})
	var models []ModelListEntry
	for _, entry := range entries.Array() {
		id := modelIDFrom(entry)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		models = append(models, newModelListEntry(id, entry))
	}
	sort.Slice(models, func(i, j int) bool { return models[i].ID < models[j].ID })
	return models, nil
}

func newModelListEntry(id string, entry jsonpath.Result) ModelListEntry {
	model := ModelListEntry{ID: id}
	input, inputOK := pricePerMillion(entry.Get("pricing.prompt"))
	output, outputOK := pricePerMillion(entry.Get("pricing.completion"))
	if inputOK && outputOK && input >= 0 && output >= 0 {
		model.Priced = true
		model.InputUSDPer1M = input
		model.OutputUSDPer1M = output
	}
	return model
}

func pricePerMillion(value jsonpath.Result) (float64, bool) {
	if !value.Exists() {
		return 0, false
	}
	price, err := strconv.ParseFloat(strings.TrimSpace(value.String()), 64)
	if err != nil || math.IsNaN(price) || math.IsInf(price, 0) {
		return 0, false
	}
	return price * 1e6, true
}

func modelIDFrom(entry jsonpath.Result) string {
	if entry.Type == jsonpath.String {
		return entry.String()
	}
	for _, field := range []string{"id", "name", "model"} {
		if value := entry.Get(field).String(); value != "" {
			return value
		}
	}
	return ""
}
