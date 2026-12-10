package plugin

import (
	"fmt"
	"math"
	"strings"
	"time"
)

// The weekly report as compact Markdown, for posting where people read it (a chat channel, an
// email). Lists only, no tables: chat clients render few Markdown tables. The most important
// regression comes first; a quiet service is a name on one line.

// renderWeeklyReportMarkdown renders a finished report. Pure.
func renderWeeklyReportMarkdown(r WeeklyReport) string {
	var b strings.Builder
	scope := r.Namespace
	if r.Service != "" {
		scope = r.Service
		if r.Namespace != "" {
			scope = r.Namespace + "/" + r.Service
		}
	}
	title := "Weekly report"
	if r.Period == "24h" {
		title = "Daily report"
	}
	fmt.Fprintf(&b, "## %s: %s\n", title, scope)
	fmt.Fprintf(&b, "%s", reportPeriodLabel(r))
	if r.Environment != "" {
		fmt.Fprintf(&b, " · environment %s", r.Environment)
	}
	b.WriteString("\n\n")

	s := r.Summary
	counts := []string{fmt.Sprintf("**%d services**", s.Services)}
	for _, c := range []struct {
		n    int
		name string
	}{{s.Regressed, "regressed"}, {s.Improved, "improved"}, {s.New, "new"}, {s.Steady, "steady"}, {s.Quiet, "quiet"}} {
		if c.n > 0 {
			counts = append(counts, fmt.Sprintf("%d %s", c.n, c.name))
		}
	}
	line := strings.Join(counts, " · ")
	if s.Deploys > 0 {
		line += fmt.Sprintf(" · %d %s", s.Deploys, plural(s.Deploys, "deploy", "deploys"))
	}
	if s.NewErrorTypes > 0 {
		line += fmt.Sprintf(" · %d new error %s", s.NewErrorTypes, plural(s.NewErrorTypes, "type", "types"))
	}
	if s.OverBudget > 0 {
		line += fmt.Sprintf(" · %d over error budget", s.OverBudget)
	}
	b.WriteString(line + "\n")
	if len(r.Incomplete) > 0 {
		fmt.Fprintf(&b, "\n**Incomplete:** no answer for %s.\n", strings.Join(r.Incomplete, ", "))
	}

	var quiet []string
	section := ""
	for _, svc := range r.Services {
		if svc.State == reportQuiet {
			quiet = append(quiet, fmt.Sprintf("%s (%s requests)", svc.Name, fmtCount(svc.Current.Requests)))
			continue
		}
		if heading := reportSectionHeading(svc.State); heading != section {
			section = heading
			fmt.Fprintf(&b, "\n### %s\n", heading)
		}
		writeServiceMarkdown(&b, svc, r)
	}
	if len(quiet) > 0 {
		fmt.Fprintf(&b, "\n### Quiet\n%s\n", strings.Join(quiet, ", "))
	}
	if r.Service == "" && len(r.Endpoints) > 0 {
		b.WriteString("\n### Biggest endpoint regressions\n")
		for _, e := range r.Endpoints {
			fmt.Fprintf(&b, "- %s `%s`: %s\n", e.Service, e.Name, endpointChangeText(e))
		}
	}
	if len(r.Notes) > 0 {
		b.WriteString("\n")
		for _, n := range r.Notes {
			fmt.Fprintf(&b, "_%s_\n", n)
		}
	}
	return b.String()
}

func reportSectionHeading(state string) string {
	switch state {
	case reportRegressed:
		return "Regressed"
	case reportNew:
		return "New this period"
	case reportImproved:
		return "Improved"
	}
	return "Steady"
}

// reportPeriodLabel names the compared periods: "2026-12-03 to 2026-12-09 (UTC) vs the week before".
func reportPeriodLabel(r WeeklyReport) string {
	from := time.UnixMilli(r.From).UTC()
	to := time.UnixMilli(r.To).UTC()
	if r.Period == "24h" {
		return fmt.Sprintf("Last 24 hours (%s to %s UTC) vs the same hours a week earlier", from.Format("Jan 2 15:04"), to.Format("Jan 2 15:04"))
	}
	return fmt.Sprintf("Week %s to %s (UTC) vs the week before", from.Format("2006-01-02"), to.Add(-reportDay).Format("2006-01-02"))
}

func writeServiceMarkdown(b *strings.Builder, svc ReportService, r WeeklyReport) {
	fmt.Fprintf(b, "- **%s**", svc.Name)
	var titles []string
	for _, f := range svc.Flags {
		titles = append(titles, fmt.Sprintf("%s%s", severityMark(f.Severity), f.Title))
	}
	for _, f := range svc.Improvements {
		titles = append(titles, f.Title)
	}
	if svc.State == reportNew {
		titles = append(titles, "no requests last week")
	}
	if len(titles) > 0 {
		fmt.Fprintf(b, ": %s", strings.Join(titles, "; "))
	}
	b.WriteString("\n")
	fmt.Fprintf(b, "  - %s\n", numbersText(svc, r.Compared && svc.State != reportNew && svc.Note == ""))
	if svc.Note != "" {
		fmt.Fprintf(b, "  - %s\n", svc.Note)
	}
	if r.Service != "" || svc.State == reportRegressed {
		if len(svc.Endpoints) > 0 {
			var rows []string
			for _, e := range svc.Endpoints {
				rows = append(rows, fmt.Sprintf("`%s` %s", e.Name, endpointChangeText(e)))
			}
			fmt.Fprintf(b, "  - Endpoints: %s\n", strings.Join(rows, "; "))
		}
	}
	if r.Service != "" && len(svc.ImprovedEndpoints) > 0 {
		var rows []string
		for _, e := range svc.ImprovedEndpoints {
			rows = append(rows, fmt.Sprintf("`%s` %s", e.Name, endpointChangeText(e)))
		}
		fmt.Fprintf(b, "  - Better: %s\n", strings.Join(rows, "; "))
	}
	if len(svc.NewErrorTypes) > 0 {
		var rows []string
		for _, e := range svc.NewErrorTypes {
			rows = append(rows, fmt.Sprintf("`%s` (%s×)", e.Type, fmtCount(e.Count)))
		}
		fmt.Fprintf(b, "  - New error types: %s\n", strings.Join(rows, ", "))
	}
	var extra []string
	if svc.Deploys.Count > 0 {
		var vs []string
		for _, v := range svc.Deploys.Versions {
			vs = append(vs, shortVersionLabel(v.Version))
		}
		more := ""
		if svc.Deploys.Count > len(vs) {
			more = fmt.Sprintf(" and %d more", svc.Deploys.Count-len(vs))
		}
		extra = append(extra, fmt.Sprintf("%d %s (%s%s)", svc.Deploys.Count, plural(svc.Deploys.Count, "deploy", "deploys"), strings.Join(vs, ", "), more))
	}
	// The budget only when either period spent some of it: "0%" on every line is noise.
	if bg := svc.Budget; bg.EnoughData && (bg.Used >= 0.01 || (bg.PreviousEnoughData && bg.PreviousUsed >= 0.01)) {
		t := fmt.Sprintf("error budget used %s of %s", fmtBudget(svc.Budget.Used), fmtTarget(svc.Budget.Target))
		if svc.Budget.PreviousEnoughData && r.Compared {
			t += fmt.Sprintf(" (was %s)", fmtBudget(svc.Budget.PreviousUsed))
		}
		extra = append(extra, t)
	}
	if len(extra) > 0 {
		fmt.Fprintf(b, "  - %s\n", strings.Join(extra, " · "))
	}
}

// numbersText is a service's requests, error rate, p95 and p99, with the change when compared.
func numbersText(svc ReportService, compared bool) string {
	c, p := svc.Current, svc.Previous
	parts := []string{fmt.Sprintf("%s requests", fmtCount(c.Requests))}
	if compared && p.Requests > 0 {
		parts[0] += fmt.Sprintf(" (%s)", signedPct((c.Requests-p.Requests)/p.Requests*100))
	}
	errs := fmt.Sprintf("errors %s", fmtPct(c.ErrorRate))
	if compared && math.Abs(c.ErrorRate-p.ErrorRate) >= 0.05 {
		errs += fmt.Sprintf(" (%+.1f pts)", c.ErrorRate-p.ErrorRate)
	}
	parts = append(parts, errs)
	if c.HasLatency {
		for _, q := range []struct {
			name      string
			cur, prev float64
		}{{"p95", c.P95Ms, p.P95Ms}, {"p99", c.P99Ms, p.P99Ms}} {
			t := q.name + " " + capped(q.cur, svc.LatencyCapMs)
			if compared && p.HasLatency && q.prev > 0 && math.Abs(q.cur-q.prev)/q.prev >= 0.05 {
				t += " (was " + fmtLatency(q.prev) + ")"
			}
			parts = append(parts, t)
		}
	}
	return strings.Join(parts, ", ")
}

func endpointChangeText(e ReportEndpoint) string {
	var parts []string
	if e.LatencyChanged {
		parts = append(parts, fmt.Sprintf("p95 %s (was %s)", fmtLatency(e.P95Ms), fmtLatency(e.PreviousP95Ms)))
	}
	if e.ErrorsChanged {
		parts = append(parts, fmt.Sprintf("errors %s (was %s)", fmtPct(e.ErrorRate), fmtPct(e.PreviousErrorRate)))
	}
	return strings.Join(parts, ", ")
}

// severityMark marks a critical flag; a warning is the default.
func severityMark(s string) string {
	if s == "critical" {
		return "[critical] "
	}
	return ""
}

func capped(ms, capMs float64) string {
	if capMs > 0 && ms >= capMs {
		return "≥ " + fmtLatency(capMs)
	}
	return fmtLatency(ms)
}

func signedPct(p float64) string {
	if math.Abs(p) < 0.5 {
		return "±0%"
	}
	return fmt.Sprintf("%+.0f%%", p)
}

func fmtBudget(used float64) string {
	return fmt.Sprintf("%.0f%%", used*100)
}

// fmtTarget renders an SLO target as "99.9%".
func fmtTarget(t float64) string {
	s := fmt.Sprintf("%.4f", t*100)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	return s + "%"
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
