package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/queries"
)

// The investigation's security_overview tool: the Security tab as text. Command lines and other
// event fields stay out of it: they can hold arguments nobody meant to send anywhere.

const (
	// maxSecurityToolCVEs caps the CVEs the tool lists.
	maxSecurityToolCVEs = 25
	// maxSecurityToolRules caps the runtime rules the tool lists.
	maxSecurityToolRules = 15
)

func securityInvestigationTools() []investigationTool {
	return []investigationTool{{
		name: "security_overview",
		description: "The service's security: the vulnerabilities in the images its pods run (Trivy Operator scans: " +
			"counts per severity, exposed secrets, the Critical and High CVEs with package, installed and fixed " +
			"version, and how the counts changed over the window and between the images it ran), and the runtime " +
			"threats Falco saw in its container (rules that fired with priority, count, pods and MITRE tags). Use it " +
			"for questions about vulnerabilities, CVEs, image hygiene, suspicious activity, shells or exec into pods. " +
			"Parts whose source is not installed say so.",
		properties: withTimeProps(map[string]any{
			"service":   map[string]any{"type": "string", "description": "The service. Defaults to the one under investigation."},
			"namespace": map[string]any{"type": "string", "description": "Its namespace. Defaults to the investigated service's."},
		}),
		run: runSecurityOverviewTool,
	}}
}

func runSecurityOverviewTool(ctx context.Context, inv *investigation, raw json.RawMessage) (string, error) {
	var args apmServiceArgs
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	start, end, err := inv.window(args.timeArgs)
	if err != nil {
		return "", err
	}
	ns, svc := inv.serviceArg(args)
	ns, svc = queries.MustSanitizeLabel(ns), queries.MustSanitizeLabel(svc)
	if svc == "" {
		return "", errors.New("service must be a plain name (letters, digits and . _ - / : @)")
	}
	client, err := inv.promClient()
	if err != nil {
		return "", err
	}
	ctx = withAuthContext(ctx, client)
	caps := inv.app.cachedOrDetectCapabilities(ctx)
	loki := inv.app.changeLoki(inv.headers, inv.token, inv.env)
	resp := inv.app.serviceSecurity(ctx, client, loki, caps.Security, ns, svc, inv.env, start, end)
	return truncate(formatServiceSecurity(svc, ns, resp, start, end), maxToolResultChars), nil
}

// formatServiceSecurity renders the Security tab as text for the model. Pure.
func formatServiceSecurity(svc, ns string, r ServiceSecurityResponse, start, end time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Security of %s (namespace %s), %s to %s.\n", svc, ns,
		start.UTC().Format(time.RFC3339), end.UTC().Format(time.RFC3339))
	if !r.Sources.Vulnerabilities && !r.Sources.RuntimeEvents {
		b.WriteString("No security source is installed: neither Trivy Operator's metrics nor Falco events in Loki.\n")
		return b.String()
	}
	if len(r.Incomplete) > 0 {
		fmt.Fprintf(&b, "Missing (a store did not answer): %s.\n", strings.Join(r.Incomplete, ", "))
	}
	if ns == "" {
		b.WriteString("The service has no namespace, so its images and events cannot be found.\n")
		return b.String()
	}
	if r.Sources.Vulnerabilities {
		writeSecurityVulns(&b, r)
	} else {
		b.WriteString("\nVulnerabilities: Trivy Operator's metrics are not in the metrics store.\n")
	}
	if r.Sources.RuntimeEvents {
		writeSecurityRuntime(&b, r.Runtime)
	} else {
		b.WriteString("\nRuntime threats: no Falco events in Loki.\n")
	}
	return b.String()
}

func severityLine(c SeverityCounts) string {
	return fmt.Sprintf("%d Critical, %d High, %d Medium, %d Low", c.Critical, c.High, c.Medium, c.Low)
}

func writeSecurityVulns(b *strings.Builder, r ServiceSecurityResponse) {
	b.WriteString("\nVulnerabilities (Trivy Operator):\n")
	if len(r.Images) == 0 {
		b.WriteString("No pods of a container named after the service ran in the window.\n")
		return
	}
	if c := r.Current; c != nil {
		if c.Scanned {
			fmt.Fprintf(b, "Running now: %s on %d pods: %s; %d exposed secrets", c.Image, c.Pods, severityLine(c.Counts), c.ExposedSecrets)
			if c.Fixable != nil {
				fmt.Fprintf(b, "; %d of the Critical and High have a fixed version", *c.Fixable)
			}
			b.WriteString(".\n")
		} else {
			fmt.Fprintf(b, "Running now: %s on %d pods, not scanned by Trivy yet.\n", c.Image, c.Pods)
		}
	}
	if n := len(r.Trend); n > 1 {
		first, last := r.Trend[0], r.Trend[n-1]
		fmt.Fprintf(b, "Over the window the running images went from %d to %d Critical and %d to %d High.\n",
			first.Critical, last.Critical, first.High, last.High)
	}
	if len(r.Images) > 1 {
		b.WriteString("Images the service ran in the window:\n")
		for _, img := range r.Images {
			state := "no longer running"
			if img.Running {
				state = fmt.Sprintf("running, %d pods", img.Pods)
			}
			if img.Scanned {
				fmt.Fprintf(b, "- %s (%s): %s\n", img.Image, state, severityLine(img.Counts))
			} else {
				fmt.Fprintf(b, "- %s (%s): no Trivy report\n", img.Image, state)
			}
		}
	}
	if !r.Sources.CVEDetail {
		b.WriteString("The per-CVE list is not collected (Trivy Operator's metricsVulnIdEnabled is off): counts only.\n")
		return
	}
	if len(r.CVEs) == 0 {
		b.WriteString("No CVEs listed for the running images.\n")
		return
	}
	fmt.Fprintf(b, "CVEs in the running images (%d listed, most severe and fixable first):\n", len(r.CVEs))
	if r.Loaded != nil {
		loaded := 0
		for _, c := range r.CVEs {
			if c.Loaded != nil && *c.Loaded {
				loaded++
			}
		}
		fmt.Fprintf(b, "%d of them are in packages the service's processes load (reports from %d processes, %d packages).\n",
			loaded, r.Loaded.Pods, r.Loaded.Count)
	}
	for i, c := range r.CVEs {
		if i == maxSecurityToolCVEs {
			fmt.Fprintf(b, "... and %d more.\n", len(r.CVEs)-i)
			break
		}
		fix := "no fix yet"
		if c.Fixed != "" {
			fix = "fixed in " + c.Fixed
		}
		if c.Loaded != nil {
			if *c.Loaded {
				fix += "; loaded at runtime"
			} else {
				fix += "; not loaded by the processes"
			}
		}
		fmt.Fprintf(b, "- %s %s in %s %s (%s)", c.Severity, c.ID, c.Package, c.Installed, fix)
		if c.Title != "" {
			fmt.Fprintf(b, ": %s", truncate(c.Title, 120))
		}
		b.WriteString("\n")
	}
}

func writeSecurityRuntime(b *strings.Builder, rt *RuntimeSecurity) {
	b.WriteString("\nRuntime threats (Falco):\n")
	if rt == nil || rt.Total == 0 {
		b.WriteString("No Falco events in the service's container in the window.\n")
		return
	}
	fmt.Fprintf(b, "%d events from %d rules:\n", rt.Total, len(rt.Rules))
	for i, r := range rt.Rules {
		if i == maxSecurityToolRules {
			fmt.Fprintf(b, "... and %d more rules.\n", len(rt.Rules)-i)
			break
		}
		fmt.Fprintf(b, "- %s %q: %d events", r.Priority, r.Rule, r.Count)
		if r.LastSeen > 0 {
			fmt.Fprintf(b, ", last %s", time.UnixMilli(r.LastSeen).UTC().Format(time.RFC3339))
		}
		if len(r.Pods) > 0 {
			fmt.Fprintf(b, ", pods %s", strings.Join(r.Pods, ", "))
		}
		if tags := mitreTagList(r.Tags); len(tags) > 0 {
			fmt.Fprintf(b, ", MITRE %s", strings.Join(tags, ", "))
		}
		b.WriteString("\n")
	}
}

// mitreTagList keeps a rule's MITRE ATT&CK tags (tactics mitre_*, techniques T1234). Pure.
func mitreTagList(tags []string) []string {
	var out []string
	for _, t := range tags {
		if strings.HasPrefix(t, "mitre_") || (len(t) >= 5 && t[0] == 'T' && t[1] >= '0' && t[1] <= '9') {
			out = append(out, t)
		}
	}
	return out
}
