package plugin

import (
	"strings"
	"testing"
	"time"
)

func TestDependencySelector(t *testing.T) {
	got := dependencySelector("geo.example.com")
	for _, want := range []string{
		`(span:kind=client || span:kind=producer)`,
		`span.server.address=~"^geo\\.example\\.com(:(443|80))?$"`,
		`span.db.name="geo.example.com"`,
		`span.peer.service="geo.example.com"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("selector %s\nmissing %s", got, want)
		}
	}
	withPort := dependencySelector("db:5432")
	if !strings.Contains(withPort, `span.server.address=~"^db:5432$"`) {
		t.Errorf("explicit port must match exactly: %s", withPort)
	}
}

func TestAssembleDependencyAnalysis(t *testing.T) {
	from := time.Unix(0, 0)
	to := from.Add(100 * time.Second)
	op := func(svc, name string) map[string]string {
		return map[string]string{"resource.service.name": svc, "name": name}
	}
	r := map[string][]tmSeries{
		"count":     {instant(nil, 500)},
		"errors":    {instant(nil, 5)},
		"time":      {instant(nil, 50)},
		"quantiles": {instant(map[string]string{"p": "0.95"}, 0.4)},
		"opCount":   {instant(op("api", "GET"), 400), instant(op("worker", "GET"), 100)},
		"opErrors":  {instant(op("api", "GET"), 4)},
		"opP95":     {instant(op("api", "GET"), 0.3)},
		"opTime":    {instant(op("api", "GET"), 10), instant(op("worker", "GET"), 40)},
		"errGroups": {
			{Labels: map[string]string{"resource.service.name": "api", "event.exception.type": "", "span.error.type": "ETIMEDOUT"},
				Points: []tmPoint{{0, 1}, {10000, 3}}},
			{Labels: map[string]string{"resource.service.name": "api", "event.exception.type": "AxiosError"},
				Points: []tmPoint{{0, 0}, {10000, 1}}},
		},
	}
	resp := DependencyAnalysisResponse{Operations: []DependencyOperationRow{}}
	assembleDependencyAnalysis(&resp, r, from, to, 10*time.Second)
	approx(t, "p95", resp.P95Ms, 400)
	if len(resp.Operations) != 2 || resp.Operations[0].Service != "worker" {
		t.Fatalf("operations sorted by total time: %+v", resp.Operations)
	}
	approx(t, "api error rate", resp.Operations[1].ErrorRate, 1)
	approx(t, "api rate", resp.Operations[1].Rate, 4)
	if len(resp.ErrorGroups) != 2 || resp.ErrorGroups[0].Type != "ETIMEDOUT" || resp.ErrorGroups[0].Count != 4 {
		t.Fatalf("error groups: %+v", resp.ErrorGroups)
	}
	if resp.ErrorGroups[0].Where != "api" || resp.ErrorGroups[0].FirstSeen != 0 || resp.ErrorGroups[0].LastSeen != 10000 {
		t.Errorf("group timing: %+v", resp.ErrorGroups[0])
	}
}

func TestDependencyTraceRows(t *testing.T) {
	traces := []tempoTrace{
		{TraceID: "a", Spans: []tempoSpan{{SpanID: "1", Name: "GET", StartMs: 1000, Duration: 5 * time.Millisecond,
			Attrs: map[string]string{"status": "error", "service.name": "api", "exception.message": "timeout of 5000ms exceeded"}}}},
		{TraceID: "b", Spans: []tempoSpan{{SpanID: "2", Name: "GET", StartMs: 2000, Duration: time.Millisecond,
			Attrs: map[string]string{"status": "unset", "resource.service.name": "worker", "http.response.status_code": "200"}}}},
	}
	rows := dependencyTraceRows(traces)
	if len(rows) != 2 || rows[0].TraceID != "b" || rows[0].Service != "worker" || rows[0].StatusCode != "200" {
		t.Fatalf("rows newest first with scoped attributes read: %+v", rows)
	}
	if !rows[1].Error || rows[1].Message != "timeout of 5000ms exceeded" {
		t.Errorf("error row: %+v", rows[1])
	}
}
