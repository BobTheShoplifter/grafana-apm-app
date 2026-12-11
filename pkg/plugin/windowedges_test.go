package plugin

import (
	"context"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
)

// Windows that start and end on and off Tempo's step grid (gridTempo's spans: one request
// every 10 seconds, every third failed).
var gridWindows = []struct {
	name     string
	from, to time.Time
}{
	{"03:13:00 to 04:01:45", time.Unix(1796958780, 0), time.Unix(1796961705, 0)},
	{"on the minute", time.Unix(1796958780, 0), time.Unix(1796962380, 0)},
	{"off the minute at both ends", time.Unix(1796958795, 0), time.Unix(1796962352, 0)},
	{"three hours", time.Unix(1796958780, 0), time.Unix(1796969605, 0)},
}

// The Deployments table counts the window the summary counts: its versions' requests add up
// to the summary's "Total in window", and they were seen within the window. Summed from the
// bucketed count they also counted the step before the window and the rest of its last step,
// and a bucket was read as stamped with its start.
func TestVersionsCountTheSummarysWindow(t *testing.T) {
	a := testTrafficApp()
	api := gridTempo(t)
	sel := a.serviceSelectors("", "web")
	for _, c := range gridWindows {
		t.Run(c.name, func(t *testing.T) {
			resp := a.requestDetail(context.Background(), api, sel, "web", "service", detailScope{service: true}, c.from, c.to, log.DefaultLogger)
			want := float64(floorDiv(c.to.Unix(), 10) - floorDiv(c.from.Unix(), 10))
			if resp.Summary.Requests != want || len(resp.Incomplete) > 0 {
				t.Fatalf("summary counts %v requests, want %v (incomplete %v)", resp.Summary.Requests, want, resp.Incomplete)
			}
			if len(resp.Versions) != 1 {
				t.Fatalf("versions = %+v", resp.Versions)
			}
			v := resp.Versions[0]
			if v.Version != "v1" || v.Requests != want || !v.Active {
				t.Errorf("v1 = %+v, want the summary's %v requests", v, want)
			}
			if v.FirstSeen < c.from.UnixMilli() || v.LastSeen > c.to.UnixMilli() || v.FirstSeen >= v.LastSeen {
				t.Errorf("v1 seen %d..%d, outside the window %d..%d", v.FirstSeen, v.LastSeen, c.from.UnixMilli(), c.to.UnixMilli())
			}
		})
	}
}

// The error tracking counts the errors in the window: not the rest of its last step (nor the
// time before it in its first step) that the range answer's sum takes in.
func TestErrorTrackingCountsTheWindow(t *testing.T) {
	a := testTrafficApp()
	api := gridTempo(t)
	for _, c := range gridWindows {
		t.Run(c.name, func(t *testing.T) {
			resp := a.queryServiceErrors(context.Background(), api, "window-edges|"+c.name, "", "web", c.from, c.to)
			want := float64(floorDiv(c.to.Unix(), 30) - floorDiv(c.from.Unix(), 30))
			if resp.Mode != "traceql" || len(resp.Groups) != 1 {
				t.Fatalf("resp = %+v", resp)
			}
			g := resp.Groups[0]
			if resp.Errors != want || g.Count != want {
				t.Errorf("%v errors (group %v), want the window's %v", resp.Errors, g.Count, want)
			}
			if g.LastSeen > c.to.UnixMilli() || g.Where != "GET /x" {
				t.Errorf("group = %+v", g)
			}
		})
	}
}
