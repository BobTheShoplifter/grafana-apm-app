package plugin

import (
	"context"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/nais/grafana-otel-plugin/pkg/plugin/otelconfig"
)

func TestSpanStatus(t *testing.T) {
	a := &App{otelCfg: otelconfig.Default()}
	for _, c := range []struct {
		labels         []string
		code, protocol string
	}{
		{[]string{"http_response_status_code", "500"}, "500", "http"},
		// The name before semconv 1.23, which Envoy and older SDKs send.
		{[]string{"http_status_code", "503"}, "503", "http"},
		{[]string{"http_response_status_code", "502", "http_status_code", "500"}, "502", "http"},
		// A gRPC call's own code, not the HTTP status of the request it rode on.
		{[]string{"rpc_grpc_status_code", "13", "rpc_system", "grpc", "http_response_status_code", "200"}, "13", "grpc"},
		{[]string{"rpc_grpc_status_code", "0"}, "0", "grpc"},
		// A gRPC span that failed without a code.
		{[]string{"rpc_system", "grpc"}, "", "grpc"},
		{[]string{"rpc_system", "dubbo"}, "", ""},
		{nil, "", ""},
	} {
		code, protocol := a.spanStatus(fakeLabels(c.labels...))
		if code != c.code || protocol != c.protocol {
			t.Errorf("spanStatus(%v) = %q, %q, want %q, %q", c.labels, code, protocol, c.code, c.protocol)
		}
	}
}

func TestStatusNames(t *testing.T) {
	for _, c := range []struct{ code, protocol, chart, text string }{
		{"500", "http", "500", "HTTP 500"},
		{"13", "grpc", "13 INTERNAL", "gRPC 13 INTERNAL"},
		{"2", "grpc", "2 UNKNOWN", "gRPC 2 UNKNOWN"},
		{"16", "grpc", "16 UNAUTHENTICATED", "gRPC 16 UNAUTHENTICATED"},
		{"42", "grpc", "42", "gRPC 42"},
		{"", "grpc", "no status code (gRPC)", "gRPC without a status code"},
		{"", "", "", "no status"},
		// Rows from before the protocol was sent.
		{"404", "", "404", "HTTP 404"},
	} {
		if got := statusName(c.code, c.protocol); got != c.chart {
			t.Errorf("statusName(%q, %q) = %q, want %q", c.code, c.protocol, got, c.chart)
		}
		if got := statusText(c.code, c.protocol); got != c.text {
			t.Errorf("statusText(%q, %q) = %q, want %q", c.code, c.protocol, got, c.text)
		}
	}
}

// A gRPC service's failed requests read by their gRPC status code in the table and the chart,
// and the HTTP ones under the status code's older name by theirs, not as "no status code".
func TestSpanMetricsErrorsByGRPCStatus(t *testing.T) {
	to := time.Now().Truncate(time.Hour).Add(-17*time.Minute - 23*time.Second)
	from := to.Add(-12 * time.Hour)
	model := serviceModel(from.Unix())
	model[fakeCalls+fakeStatusBy] = []fakeSeries{
		{fakeLabels("rpc_grpc_status_code", "0", "rpc_system", "grpc", "status_code", "STATUS_CODE_UNSET"), steady(1.5, 0, 0)},
		{fakeLabels("rpc_grpc_status_code", "13", "rpc_system", "grpc", "status_code", "STATUS_CODE_ERROR"), steady(0.2, 0, 0)},
		// Failed without a code (a handler that threw a plain error).
		{fakeLabels("rpc_system", "grpc", "status_code", "STATUS_CODE_ERROR"), steady(0.3, 0, 0)},
		{fakeLabels("http_status_code", "503", "status_code", "STATUS_CODE_ERROR"), steady(0.1, 0, 0)},
	}
	srv, _ := fakeSpanMetricsStore(t, model, nil, 0)
	a, src := longRangeApp(t, srv.URL)
	resp := a.detail(context.Background(), src, detailTarget{service: "checkout"}, detailScope{service: true}, from, to, log.DefaultLogger)

	secs := to.Sub(from).Seconds()
	want := []EndpointStatusErrors{
		{Protocol: "grpc", Count: 0.3 * secs},
		{StatusCode: "13", Protocol: "grpc", Count: 0.2 * secs},
		{StatusCode: "503", Protocol: "http", Count: 0.1 * secs},
	}
	if len(resp.ErrorsByStatus) != len(want) || resp.StatusCodesFrom != 0 {
		t.Fatalf("errors by status = %+v from %d", resp.ErrorsByStatus, resp.StatusCodesFrom)
	}
	for i, w := range want {
		got := resp.ErrorsByStatus[i]
		if got.StatusCode != w.StatusCode || got.Protocol != w.Protocol {
			t.Errorf("row %d = %+v, want %+v", i, got, w)
		}
		approx(t, statusText(w.StatusCode, w.Protocol), got.Count, w.Count)
	}

	tl := resp.Timeline
	if tl == nil {
		t.Fatal("no timeline")
	}
	names := []string{"no status code (gRPC)", "13 INTERNAL", "503"}
	if len(tl.ErrorsByStatus) != len(names) {
		t.Fatalf("errors by status chart = %+v", tl.ErrorsByStatus)
	}
	for i, name := range names {
		s := tl.ErrorsByStatus[i]
		if s.Name != name || !near(*s.Values[5], want[i].Count/secs, 1e-9) {
			t.Errorf("series %d = %s %v, want %s", i, s.Name, deref(s.Values), name)
		}
	}
}

// Span metrics without any status code dimension: the failed requests are one "no status
// code" row and series, not "no failed requests".
func TestSpanMetricsErrorsWithoutAnyStatusCode(t *testing.T) {
	to := time.Now().Truncate(time.Hour).Add(-17*time.Minute - 23*time.Second)
	from := to.Add(-12 * time.Hour)
	model := serviceModel(from.Unix())
	model[fakeCalls+fakeStatusBy] = []fakeSeries{
		{fakeLabels("status_code", "STATUS_CODE_UNSET"), steady(1.5, 0, 0)},
		{fakeLabels("status_code", "STATUS_CODE_ERROR"), steady(0.4, 0, 0)},
	}
	srv, _ := fakeSpanMetricsStore(t, model, nil, 0)
	a, src := longRangeApp(t, srv.URL)
	resp := a.detail(context.Background(), src, detailTarget{service: "checkout"}, detailScope{service: true}, from, to, log.DefaultLogger)

	secs := to.Sub(from).Seconds()
	if len(resp.ErrorsByStatus) != 1 || resp.StatusCodesFrom != 0 {
		t.Fatalf("errors by status = %+v from %d, want one row over the whole window", resp.ErrorsByStatus, resp.StatusCodesFrom)
	}
	if got := resp.ErrorsByStatus[0]; got.StatusCode != "" || got.Protocol != "" {
		t.Errorf("row = %+v, want no status code", got)
	}
	approx(t, "failed requests", resp.ErrorsByStatus[0].Count, 0.4*secs)
	if tl := resp.Timeline; tl == nil || len(tl.ErrorsByStatus) != 1 || tl.ErrorsByStatus[0].Name != "" {
		t.Fatalf("errors by status chart = %+v", tl)
	}
}
