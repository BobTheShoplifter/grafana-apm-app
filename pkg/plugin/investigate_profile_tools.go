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

// The investigation's profiling tool: a service's top functions from continuous profiles
// (Pyroscope), when the Grafana instance has a Pyroscope datasource.

func profileInvestigationTools() []investigationTool {
	return []investigationTool{{
		name: "profile_hotspots",
		description: "Where a service spends its time in code, from continuous profiles (Pyroscope): the top functions " +
			"by self time (in the function's own code) and by total time (including what it calls), as a share of " +
			"all samples, for a window. Narrow to one pod or one deployed version to compare them, e.g. a slow pod " +
			"against a healthy one, or a new version against the previous. A profile covers the whole process, not " +
			"one request: spans carry no profile id, so use a short window around a slow request to see what the " +
			"process was doing then. Profiles arrive about once a minute, so keep the window at least two minutes. " +
			"Defaults to CPU time; pass profile_type for another (the result lists the ones the service has). " +
			"A Node service's own wall profile puts all native-thread CPU in one frame, \":Non JS threads activity\", " +
			"and GC in \"(garbage collector)\". When either has a large share, call again with profile_type " +
			"process_cpu:cpu:nanoseconds:cpu:nanoseconds: that eBPF CPU profile breaks it down (GC in v8::internal::*, " +
			"libuv thread-pool work such as bcrypt Blowfish_encipher or zlib/brotli, kernel time), and is the only " +
			"CPU profile of a service without a profiling SDK.",
		properties: withTimeProps(map[string]any{
			"service":      map[string]any{"type": "string", "description": "Another service instead of the investigated one."},
			"namespace":    map[string]any{"type": "string", "description": "That service's namespace."},
			"pod":          map[string]any{"type": "string", "description": "Only this pod (k8s.pod.name on spans)."},
			"version":      map[string]any{"type": "string", "description": "Only this deployed version (service.version on spans)."},
			"profile_type": map[string]any{"type": "string", "description": "A profile type id such as wall:cpu:nanoseconds:wall:nanoseconds, process_cpu:cpu:nanoseconds:cpu:nanoseconds (eBPF, native work broken down) or memory:inuse_space:bytes:inuse_space:bytes. Default: CPU time."},
			"limit":        map[string]any{"type": "integer", "description": fmt.Sprintf("Functions per list, 1-%d. Default %d.", maxHotspotLimit, defaultHotspotLimit)},
		}),
		run: runProfileHotspotsTool,
	}, profileDiffTool()}
}

func runProfileHotspotsTool(ctx context.Context, inv *investigation, raw json.RawMessage) (string, error) {
	var args struct {
		Pod         string `json:"pod"`
		Version     string `json:"version"`
		ProfileType string `json:"profile_type"`
		Limit       int    `json:"limit"`
		apmServiceArgs
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	start, end, err := inv.window(args.timeArgs)
	if err != nil {
		return "", err
	}
	uid := inv.app.pyroscopeUID(ctx)
	if uid == "" {
		return "", errors.New("no profiling datasource (Pyroscope) is configured in this Grafana")
	}
	ns, svc := inv.serviceArg(args.apmServiceArgs)
	target := profileTarget{Service: svc, Namespace: ns}
	for _, f := range []struct {
		dst  *string
		val  string
		name string
	}{{&target.Pod, args.Pod, "pod"}, {&target.Version, args.Version, "version"}} {
		if v := strings.TrimSpace(f.val); v != "" {
			if *f.dst = queries.MustSanitizeLabel(v); *f.dst == "" {
				return "", fmt.Errorf("not a valid %s: %q", f.name, f.val)
			}
		}
	}
	opts := hotspotOptions{Limit: defaultHotspotLimit}
	if args.Limit > 0 {
		opts.Limit = min(args.Limit, maxHotspotLimit)
	}
	if pt := strings.TrimSpace(args.ProfileType); pt != "" {
		if !validProfileType(pt) {
			return "", fmt.Errorf("not a profile type id: %q (want name:sample:unit:period:unit)", pt)
		}
		opts.ProfileType = pt
	}
	api := newPyroscopeAPI(inv.app.proxyURL(uid), inv.headers, inv.token, inv.http)
	resp, err := profileHotspots(ctx, api, target, opts, start, end)
	if err != nil {
		return "", err
	}
	return formatProfileHotspots(target, resp, start, end), nil
}

// formatProfileValue renders a profile value in its sample unit.
func formatProfileValue(v int64, unit string) string {
	f := float64(v)
	switch unit {
	case "nanoseconds":
		switch {
		case f >= 1e9:
			return fmt.Sprintf("%.2fs", f/1e9)
		case f >= 1e6:
			return fmt.Sprintf("%.1fms", f/1e6)
		default:
			return fmt.Sprintf("%.0fµs", f/1e3)
		}
	case "bytes":
		switch {
		case f >= 1<<30:
			return fmt.Sprintf("%.2fGiB", f/(1<<30))
		case f >= 1<<20:
			return fmt.Sprintf("%.1fMiB", f/(1<<20))
		default:
			return fmt.Sprintf("%.0fKiB", f/(1<<10))
		}
	}
	return fmtNum(f)
}

func profilePct(v, total int64) string {
	if total <= 0 {
		return "0%"
	}
	return fmt.Sprintf("%.2f%%", float64(v)/float64(total)*100)
}

func formatProfileFunction(f ProfileFunction) string {
	if f.File != "" {
		return fmt.Sprintf("%s (%s)", f.Function, f.File)
	}
	return f.Function
}

// formatProfileHotspots renders the hotspots as compact text for the model.
func formatProfileHotspots(t profileTarget, r ProfileHotspotsResponse, start, end time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Profiles of %q", t.Service)
	if t.Pod != "" {
		fmt.Fprintf(&b, ", pod %q", t.Pod)
	}
	if t.Version != "" {
		fmt.Fprintf(&b, ", version %q", t.Version)
	}
	fmt.Fprintf(&b, ", %s to %s, selector %s.\n", start.UTC().Format(time.RFC3339), end.UTC().Format(time.RFC3339), r.Selector)
	if len(r.ProfileTypes) == 0 {
		b.WriteString(orDefault(r.Note, "No profiles for this service in the window.") + " Check the service name, or widen the window.\n")
		return b.String()
	}
	fmt.Fprintf(&b, "Profile type %s (%s). Types this service has: %s.\n", r.ProfileType, profileTypeLabel(r.ProfileType), strings.Join(r.ProfileTypes, ", "))
	if len(r.Versions) > 0 {
		fmt.Fprintf(&b, "Versions with profiles in the window: %s.\n", strings.Join(r.Versions, ", "))
	}
	if r.Total == 0 {
		b.WriteString(orDefault(r.Note, "No samples in the window.") + "\n")
		return b.String()
	}
	fmt.Fprintf(&b, "Total %s across every sampled process", formatProfileValue(r.Total, r.Unit))
	if r.Idle > 0 {
		fmt.Fprintf(&b, "; idle %s (%s, not code, left out below)", formatProfileValue(r.Idle, r.Unit), profilePct(r.Idle, r.Total))
	}
	if r.Truncated > 0 {
		fmt.Fprintf(&b, "; %s in small frames folded together (\"other\")", profilePct(r.Truncated, r.Total))
	}
	b.WriteString(". Percentages are of the total.\n")
	b.WriteString("This is the whole process over the window, not one request.\n")

	b.WriteString("\nTop functions by self time (own code):\n")
	for _, f := range r.Functions {
		fmt.Fprintf(&b, "- %s: self %s (%s), total %s (%s)\n", formatProfileFunction(f),
			formatProfileValue(f.Self, r.Unit), profilePct(f.Self, r.Total), formatProfileValue(f.Total, r.Unit), profilePct(f.Total, r.Total))
	}
	if len(r.ByTotal) > 0 {
		b.WriteString("\nTop functions by total time (including what they call):\n")
		for _, f := range r.ByTotal {
			fmt.Fprintf(&b, "- %s: total %s (%s), self %s\n", formatProfileFunction(f),
				formatProfileValue(f.Total, r.Unit), profilePct(f.Total, r.Total), profilePct(f.Self, r.Total))
		}
	}
	return truncate(b.String(), maxToolResultChars)
}

// profilePromptNote tells the model that profiles exist, when they do.
func (a *App) profilePromptNote(ctx context.Context) string {
	if a.pyroscopeUID(ctx) == "" {
		return ""
	}
	return fmt.Sprintf("- Continuous profiles (Pyroscope), labelled %s, %s, %s and %s: profile_hotspots shows which functions use the time, profile_diff which got more expensive with a deploy.\n",
		pyroServiceLabel, pyroNamespaceLabel, pyroPodLabel, pyroVersionLabel)
}
