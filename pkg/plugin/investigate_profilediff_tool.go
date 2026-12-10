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

// The investigation's profile comparison: the CPU profile after a deploy against before it,
// the same comparison as the deployment drawer's "What changed in the code".

func profileDiffTool() investigationTool {
	return investigationTool{
		name: "profile_diff",
		description: "What changed in the code with a deploy: the CPU profile (Pyroscope) of the window after deployed_at " +
			"against the equally long window before it, as the functions whose share of the busy CPU time grew " +
			"(got more expensive) or shrank, with self and total time on both sides. Shares, not absolute time, so " +
			"more traffic or more pods do not make every function look slower. Pass version (the new one) and " +
			"previous_version to narrow each side to that version's processes when the profiles carry service_version; " +
			"otherwise each side is everything the service ran in its window. Take deployed_at from the deploys " +
			"(when the version first served a request).",
		properties: map[string]any{
			"service":          map[string]any{"type": "string", "description": "Another service instead of the investigated one."},
			"namespace":        map[string]any{"type": "string", "description": "That service's namespace."},
			"deployed_at":      map[string]any{"type": "string", "description": "When the new version started serving, RFC 3339."},
			"window_minutes":   map[string]any{"type": "integer", "description": "Length of each side, 2-1440 minutes. Default 60, shortened to the time since the deploy."},
			"version":          map[string]any{"type": "string", "description": "The version deployed (service.version on spans)."},
			"previous_version": map[string]any{"type": "string", "description": "The version it replaced."},
			"profile_type":     map[string]any{"type": "string", "description": "A profile type id. Default: CPU time."},
		},
		required: []string{"deployed_at"},
		run:      runProfileDiffTool,
	}
}

func runProfileDiffTool(ctx context.Context, inv *investigation, raw json.RawMessage) (string, error) {
	var args struct {
		DeployedAt      string `json:"deployed_at"`
		WindowMinutes   int    `json:"window_minutes"`
		Version         string `json:"version"`
		PreviousVersion string `json:"previous_version"`
		ProfileType     string `json:"profile_type"`
		apmServiceArgs
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	at, err := time.Parse(time.RFC3339, strings.TrimSpace(args.DeployedAt))
	if err != nil {
		return "", fmt.Errorf("deployed_at is not an RFC 3339 time: %q", args.DeployedAt)
	}
	uid := inv.app.pyroscopeUID(ctx)
	if uid == "" {
		return "", errors.New("no profiling datasource (Pyroscope) is configured in this Grafana")
	}
	window := compareDefaultWindow
	if args.WindowMinutes > 0 {
		window = time.Duration(args.WindowMinutes) * time.Minute
	}
	window, ok := clampProfileDiffWindow(at, window, time.Now())
	if !ok {
		return "The deploy is less than two minutes old: there are no profiles after it yet.", nil
	}
	ns, svc := inv.serviceArg(args.apmServiceArgs)
	in := profileDiffInput{
		target:   profileTarget{Service: svc, Namespace: ns},
		version:  queries.MustSanitizeLabel(strings.TrimSpace(args.Version)),
		previous: queries.MustSanitizeLabel(strings.TrimSpace(args.PreviousVersion)),
		at:       at,
		window:   window,
	}
	if pt := strings.TrimSpace(args.ProfileType); pt != "" {
		if !validProfileType(pt) {
			return "", fmt.Errorf("not a profile type id: %q (want name:sample:unit:period:unit)", pt)
		}
		in.profileType = pt
	}
	api := newPyroscopeAPI(inv.app.proxyURL(uid), inv.headers, inv.token, inv.http)
	resp, err := profileDiff(ctx, api, in)
	if err != nil {
		return "", err
	}
	return formatProfileDiff(svc, resp), nil
}

// formatProfileDiff renders a profile comparison as compact text for the model.
func formatProfileDiff(service string, r ProfileDiffResponse) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Profiles of %q before and after the deploy.\n", service)
	if r.ProfileType == "" {
		b.WriteString(orDefault(r.Note, "No profiles for this service.") + "\n")
		return b.String()
	}
	fmt.Fprintf(&b, "Profile type %s (%s).\n", r.ProfileType, profileTypeLabel(r.ProfileType))
	for _, s := range []struct {
		name string
		side ProfileDiffSide
	}{{"Before", r.Before}, {"After", r.After}} {
		fmt.Fprintf(&b, "%s: %s to %s", s.name, time.UnixMilli(s.side.From).UTC().Format(time.RFC3339), time.UnixMilli(s.side.To).UTC().Format(time.RFC3339))
		if s.side.Version != "" {
			fmt.Fprintf(&b, ", version %q only", s.side.Version)
		} else {
			b.WriteString(", every version in the window")
		}
		fmt.Fprintf(&b, "; busy %s of %s.\n", formatProfileValue(s.side.Busy, r.Unit), formatProfileValue(s.side.Total, r.Unit))
	}
	if r.Note != "" {
		b.WriteString(r.Note + "\n")
	}
	list := func(title string, fs []ProfileFunctionChange) {
		if len(fs) == 0 {
			return
		}
		fmt.Fprintf(&b, "\n%s (self share of the busy time before -> after; self and total time):\n", title)
		for _, f := range fs {
			fmt.Fprintf(&b, "- %s: %s -> %s; self %s -> %s, total %s -> %s\n",
				formatProfileFunction(ProfileFunction{Function: f.Function, File: f.File}),
				profilePct(f.SelfBefore, r.Before.Busy), profilePct(f.SelfAfter, r.After.Busy),
				formatProfileValue(f.SelfBefore, r.Unit), formatProfileValue(f.SelfAfter, r.Unit),
				formatProfileValue(f.TotalBefore, r.Unit), formatProfileValue(f.TotalAfter, r.Unit))
		}
	}
	list("Got more expensive", r.Slower)
	list("Got cheaper", r.Faster)
	if len(r.Slower) == 0 && len(r.Faster) == 0 && r.Before.Busy > 0 && r.After.Busy > 0 {
		b.WriteString("No function's share of the busy time moved clearly.\n")
	}
	return truncate(b.String(), maxToolResultChars)
}
