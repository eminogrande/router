package main

import (
	"fmt"
	"strings"
	"time"

	"weave-os/router/internal/modeldiscovery"
)

func renderReport(now time.Time, results []providerResult) string {
	var out strings.Builder
	fmt.Fprintf(&out, "# Model discovery — %s\n\n", now.Format(time.RFC3339))
	fmt.Fprintf(&out, "- %s\n", summaryLine(results))
	out.WriteString("- Read-only: this report changes no catalog row and no pool entry.\n")
	for _, result := range results {
		renderProviderSection(&out, result)
	}
	return out.String()
}

func renderProviderSection(out *strings.Builder, result providerResult) {
	fmt.Fprintf(out, "\n## %s\n\n", result.name)
	switch result.outcome {
	case outcomeUnsupported:
		fmt.Fprintf(out, "- Not checked: the provider does not publish a model list (%s).\n", result.detail)
		return
	case outcomeFailed:
		fmt.Fprintf(out, "- Listing failed: %s\n", result.detail)
		return
	case outcomeListed:
	}
	findings := result.findings
	fmt.Fprintf(out, "- Advertised: %d · known and offered: %d · offered without a binding: %d · no longer offered: %d\n",
		findings.Advertised, len(findings.Known), len(findings.Unbound), len(findings.Dropped))
	renderUnboundTable(out, findings)
	renderDroppedTable(out, findings)
	renderKnownTable(out, findings)
}

func renderUnboundTable(out *strings.Builder, findings modeldiscovery.Findings) {
	if len(findings.Unbound) == 0 {
		return
	}
	out.WriteString("\n### Offered without a binding\n\n")
	out.WriteString("| Advertised id | Nearest catalog id | Bound upstream id | Input USD/1M | Output USD/1M |\n")
	out.WriteString("| --- | --- | --- | ---: | ---: |\n")
	for _, unbound := range findings.Unbound {
		fmt.Fprintf(out, "| `%s` | %s | %s | %s | %s |\n",
			unbound.Offered.ID, codeOrDash(unbound.NearestModelID), codeOrDash(unbound.BoundUpstreamID),
			priceCell(unbound.Offered.Priced, unbound.Offered.InputUSDPer1M), priceCell(unbound.Offered.Priced, unbound.Offered.OutputUSDPer1M))
	}
}

func renderDroppedTable(out *strings.Builder, findings modeldiscovery.Findings) {
	if len(findings.Dropped) == 0 {
		return
	}
	out.WriteString("\n### Bound but no longer offered\n\n")
	out.WriteString("| Catalog model | Upstream id | Tier | Other bound providers |\n")
	out.WriteString("| --- | --- | --- | --- |\n")
	for _, binding := range findings.Dropped {
		fmt.Fprintf(out, "| `%s` | `%s` | %s | %s |\n",
			binding.ModelID, binding.UpstreamID, binding.Tier, codeListOrDash(binding.OtherProviders))
	}
}

func renderKnownTable(out *strings.Builder, findings modeldiscovery.Findings) {
	if len(findings.Known) == 0 {
		return
	}
	out.WriteString("\n### Known and offered\n\n")
	out.WriteString("| Catalog model | Upstream id |\n")
	out.WriteString("| --- | --- |\n")
	for _, binding := range findings.Known {
		fmt.Fprintf(out, "| `%s` | `%s` |\n", binding.ModelID, binding.UpstreamID)
	}
}

type issueKind struct {
	heading  string
	lead     string
	guidance string
	count    func(modeldiscovery.Findings) int
	section  func(*strings.Builder, modeldiscovery.Findings)
}

var (
	unboundIssue = issueKind{
		heading:  "offered models without a binding",
		lead:     "Automated model discovery. A read-only check compared every configured provider's advertised model list with the catalog bindings and found models the provider offers that no binding covers. Nothing here changed the catalog or the pool; a worker does that in its own change.\n\n",
		guidance: "For each model taken: add a catalog binding with the upstream id exactly as advertised and the price the provider advertises. A dated advertised id stays the binding's upstream id and does not become a new model unless the pool measures it as a different model. Measuring a new model and admitting it to the pool are separate phases; which models may enter the pool is a policy decision.\n\n",
		count:    func(findings modeldiscovery.Findings) int { return len(findings.Unbound) },
		section:  renderUnboundTable,
	}
	droppedIssue = issueKind{
		heading:  "bindings no longer offered",
		lead:     "Automated model discovery. A read-only check compared every configured provider's advertised model list with the catalog bindings and found bindings the provider no longer offers. Nothing here changed the catalog or the pool; a worker does that in its own change.\n\n",
		guidance: "A dropped binding is different work from a new one: remove the binding, or keep it and mark it unavailable. A model that loses its last binding also leaves the pool. Confirm against the provider's own list before editing, because a listing gap can be transient.\n\n",
		count:    func(findings modeldiscovery.Findings) int { return len(findings.Dropped) },
		section:  renderDroppedTable,
	}
)

func renderIssue(results []providerResult, kind issueKind) string {
	var body strings.Builder
	body.WriteString(kind.lead)
	body.WriteString(kind.guidance)
	sections := 0
	for _, result := range results {
		count := kind.count(result.findings)
		if result.outcome != outcomeListed || count == 0 {
			continue
		}
		fmt.Fprintf(&body, "## %s — %d %s\n\n", result.name, count, kind.heading)
		kind.section(&body, result.findings)
		body.WriteString("\n")
		sections++
	}
	if sections == 0 {
		return ""
	}
	body.WriteString("Refs #276, #80, #278\n")
	return body.String()
}

func renderUnboundIssue(results []providerResult) string {
	return renderIssue(results, unboundIssue)
}

func renderDroppedIssue(results []providerResult) string {
	return renderIssue(results, droppedIssue)
}

func priceCell(priced bool, price float64) string {
	if !priced {
		return "not published"
	}
	return fmt.Sprintf("%.4f", price)
}

func codeOrDash(value string) string {
	if strings.TrimSpace(value) == "" {
		return "—"
	}
	return "`" + value + "`"
}

func codeListOrDash(values []string) string {
	if len(values) == 0 {
		return "—"
	}
	quoted := make([]string, 0, len(values))
	for _, value := range values {
		quoted = append(quoted, "`"+value+"`")
	}
	return strings.Join(quoted, ", ")
}
