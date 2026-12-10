package plugin

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/otelconfig"
)

// span builds a repeat-group span starting at ms, lasting dur ms.
func nspan(id string, ms, dur float64, system, raw string) nplusSpan {
	return nplusSpan{id: id, startMs: ms, durMs: dur, system: system, raw: raw}
}

func repeatGroup(kv bool, value, system string, startMs float64, n int, every, dur float64) nplusGroup {
	g := nplusGroup{kv: kv, value: value, count: n}
	for i := 0; i < n; i++ {
		s := nspan(fmt.Sprintf("s%02d", i), startMs+float64(i)*every, dur, system, value)
		g.spans = append(g.spans, s)
		g.sumMs += dur
	}
	return g
}

func TestParseNPlusOneSearch(t *testing.T) {
	body := `{"traces":[{"traceID":"6a6961c8bf52569","rootServiceName":"<root span not yet received>",
	  "startTimeUnixNano":"1000000000000","durationMs":120,
	  "spanSet":{"matched":12,"attributes":[],"spans":[]},
	  "spanSets":[{"matched":12,"attributes":[
	    {"key":"by(span.db.operation.name)","value":{"stringValue":"GET"}},
	    {"key":"count()","value":{"intValue":"12"}},
	    {"key":"sum(duration)","value":{"stringValue":"36.5ms"}}],
	   "spans":[
	    {"spanID":"a1","startTimeUnixNano":"1000002000000","durationNanos":"3000000","attributes":[
	      {"key":"db.system.name","value":{"stringValue":"redis"}},{"key":"db.operation.name","value":{"stringValue":"GET"}}]},
	    {"spanID":"a1","startTimeUnixNano":"1000002000000","durationNanos":"3000000","attributes":[]},
	    {"spanID":"a2","startTimeUnixNano":"1000006000000","durationNanos":"2500000","attributes":[
	      {"key":"db.system","value":{"stringValue":"redis"}},{"key":"db.operation","value":{"stringValue":"get"}}]}]}]}]}`
	cands, err := parseNPlusOneSearch([]byte(body), true)
	if err != nil {
		t.Fatal(err)
	}
	if len(cands) != 1 || len(cands[0].groups) != 1 {
		t.Fatalf("want 1 trace with 1 group, got %+v", cands)
	}
	c := cands[0]
	if c.key != "6a6961c8bf52569" || c.rawID != "6a6961c8bf52569" || c.durMs != 120 || c.startMs != 1000000 {
		t.Errorf("trace fields: %+v", c)
	}
	g := c.groups[0]
	if g.value != "GET" || g.count != 12 || g.sumMs != 36.5 || g.complete() {
		t.Errorf("group: value %q count %d sum %v complete %v", g.value, g.count, g.sumMs, g.complete())
	}
	if len(g.spans) != 2 {
		t.Fatalf("echoed span not deduplicated: %d spans", len(g.spans))
	}
	if g.spans[1].system != "redis" || g.spans[1].raw != "get" || g.spans[0].durMs != 3 {
		t.Errorf("span attributes: %+v", g.spans)
	}
	if _, err := parseNPlusOneSearch([]byte("not json"), false); err == nil {
		t.Error("bad JSON must fail")
	}
}

func TestNPlusOneRepeatQueriesSelectLast(t *testing.T) {
	sql, kv := nplusoneRepeatQueries("{a}", "{b}")
	for _, q := range []string{sql, kv} {
		if strings.Index(q, "select(") < strings.Index(q, "by(") {
			t.Errorf("select() must follow by(): %s", q)
		}
		if !strings.Contains(q, "count() > 9") || !strings.Contains(q, "sum(span:duration)") {
			t.Errorf("missing aggregates: %s", q)
		}
	}
	if !strings.Contains(sql, "by(span.db.query.text)") || !strings.Contains(kv, "by(span.db.operation.name)") {
		t.Errorf("group attributes: %s / %s", sql, kv)
	}
}

func TestNPlusOneEntryQuery(t *testing.T) {
	q := nplusoneEntryQuery(`resource.service.name="api"`, []string{"ab", "c\"d"})
	want := `{resource.service.name="api" && (span:kind=server || span:kind=consumer) && (trace:id = "ab" || trace:id = "c\"d")} | select(span:name, span:kind)`
	if q != want {
		t.Errorf("got  %s\nwant %s", q, want)
	}
}

func TestAttributeRepeats(t *testing.T) { //nolint:gocyclo // one subtest per way a repeat group is tied to a request, or left out
	entry := nplusEntry{spanID: "e1", name: "GET /v1/items", kind: "server", startMs: 1000, endMs: 1200}

	t.Run("one request, every span returned", func(t *testing.T) {
		c := nplusCand{rawID: "abc", key: "abc", startMs: 1000, durMs: 200,
			groups: []nplusGroup{repeatGroup(true, "GET", "redis", 1010, 12, 10, 4)}}
		occs, un := attributeRepeats([]nplusCand{c}, map[string][]nplusEntry{"abc": {entry}}, "api")
		if un != 0 || len(occs) != 1 {
			t.Fatalf("occs %d unattributed %d", len(occs), un)
		}
		o := occs[0]
		if o.repeats != 12 || o.statement != "GET" || o.system != "redis" || o.timeMs != 48 {
			t.Errorf("occ: %+v", o)
		}
		if o.coveredMs != 48 || o.share() != 0.24 {
			t.Errorf("covered %v share %v", o.coveredMs, o.share())
		}
		if o.traceID != "00000000000000000000000000000abc" {
			t.Errorf("trace id not padded to 32: %s", o.traceID)
		}
	})

	t.Run("parallel calls are covered once", func(t *testing.T) {
		c := nplusCand{key: "p", rawID: "p", groups: []nplusGroup{repeatGroup(true, "GET", "redis", 1010, 10, 0, 20)}}
		occs, _ := attributeRepeats([]nplusCand{c}, map[string][]nplusEntry{"p": {entry}}, "api")
		if len(occs) != 1 || occs[0].timeMs != 200 || occs[0].coveredMs != 20 || occs[0].share() != 0.1 {
			t.Fatalf("parallel: %+v", occs)
		}
	})

	t.Run("work after the request ended is left out", func(t *testing.T) {
		// A timer started by a request keeps its trace: the spans run long after it.
		c := nplusCand{key: "t", rawID: "t", startMs: 1000, durMs: 60000,
			groups: []nplusGroup{repeatGroup(false, "SELECT * FROM orders WHERE status = ?", "mysql", 5000, 20, 1000, 2)}}
		occs, un := attributeRepeats([]nplusCand{c}, map[string][]nplusEntry{"t": {entry}}, "api")
		if len(occs) != 0 || un != 1 {
			t.Errorf("timer work: occs %d unattributed %d", len(occs), un)
		}
		// The same with only part of the spans returned.
		g := c.groups[0]
		g.count = 120
		c.groups[0] = g
		occs, un = attributeRepeats([]nplusCand{c}, map[string][]nplusEntry{"t": {entry}}, "api")
		if len(occs) != 0 || un != 1 {
			t.Errorf("partial timer work: occs %d unattributed %d", len(occs), un)
		}
	})

	t.Run("two requests in one trace are counted apart", func(t *testing.T) {
		e2 := nplusEntry{spanID: "e2", name: "GET /v1/items", kind: "server", startMs: 1300, endMs: 1500}
		g := repeatGroup(true, "GET", "redis", 1010, 6, 10, 2)
		g2 := repeatGroup(true, "GET", "redis", 1310, 6, 10, 2)
		for i := range g2.spans {
			g2.spans[i].id = "b" + g2.spans[i].id
		}
		g.spans = append(g.spans, g2.spans...)
		g.count = 12
		c := nplusCand{key: "two", rawID: "two", startMs: 1000, durMs: 500, groups: []nplusGroup{g}}
		occs, _ := attributeRepeats([]nplusCand{c}, map[string][]nplusEntry{"two": {entry, e2}}, "api")
		if len(occs) != 0 {
			t.Errorf("6 + 6 in two requests is no N+1: %+v", occs)
		}
		// 12 in each: two requests affected.
		g = repeatGroup(true, "GET", "redis", 1010, 12, 10, 2)
		g2 = repeatGroup(true, "GET", "redis", 1310, 12, 10, 2)
		for i := range g2.spans {
			g2.spans[i].id = "b" + g2.spans[i].id
		}
		g.spans = append(g.spans, g2.spans...)
		g.count = 24
		c.groups = []nplusGroup{g}
		occs, _ = attributeRepeats([]nplusCand{c}, map[string][]nplusEntry{"two": {entry, e2}}, "api")
		if len(occs) != 2 || occs[0].repeats != 12 || occs[1].repeats != 12 {
			t.Errorf("two affected requests: %+v", occs)
		}
		if countAffectedRequests(occs) != 2 {
			t.Errorf("affected = %d", countAffectedRequests(occs))
		}
	})

	t.Run("overlapping parallel requests leave the span unplaced", func(t *testing.T) {
		a := nplusEntry{spanID: "a", name: "GET /v1/a", kind: "server", startMs: 1000, endMs: 1200}
		b := nplusEntry{spanID: "b", name: "GET /v1/b", kind: "server", startMs: 1100, endMs: 1300}
		c := nplusCand{key: "o", rawID: "o", groups: []nplusGroup{repeatGroup(true, "GET", "redis", 1110, 12, 5, 1)}}
		occs, un := attributeRepeats([]nplusCand{c}, map[string][]nplusEntry{"o": {a, b}}, "api")
		if len(occs) != 0 || un != 1 {
			t.Errorf("ambiguous: occs %+v unattributed %d", occs, un)
		}
	})

	t.Run("a request nested in another belongs to the inner one", func(t *testing.T) {
		inner := nplusEntry{spanID: "in", name: "GET /v1/inner", kind: "server", startMs: 1050, endMs: 1150}
		c := nplusCand{key: "n", rawID: "n", groups: []nplusGroup{repeatGroup(true, "GET", "redis", 1060, 10, 5, 1)}}
		occs, _ := attributeRepeats([]nplusCand{c}, map[string][]nplusEntry{"n": {entry, inner}}, "api")
		if len(occs) != 1 || occs[0].entry.name != "GET /v1/inner" {
			t.Errorf("nested: %+v", occs)
		}
	})

	t.Run("only part of the spans returned", func(t *testing.T) {
		g := repeatGroup(true, "GET", "redis", 1010, 100, 1, 1)
		g.count, g.sumMs = 150, 150
		c := nplusCand{key: "big", rawID: "big", startMs: 1000, durMs: 200, groups: []nplusGroup{g}}
		occs, _ := attributeRepeats([]nplusCand{c}, map[string][]nplusEntry{"big": {entry}}, "api")
		if len(occs) != 1 || occs[0].repeats != 150 || occs[0].timeMs != 150 || occs[0].coveredMs != -1 {
			t.Fatalf("partial: %+v", occs)
		}
		if occs[0].share() != 0.75 {
			t.Errorf("share from the summed time: %v", occs[0].share())
		}
		// The request must hold the whole trace when spans are missing.
		c.durMs = 5000
		occs, un := attributeRepeats([]nplusCand{c}, map[string][]nplusEntry{"big": {entry}}, "api")
		if len(occs) != 0 || un != 1 {
			t.Errorf("request not covering the trace: occs %d unattributed %d", len(occs), un)
		}
	})

	t.Run("statements that differ by a literal merge", func(t *testing.T) {
		g1 := repeatGroup(false, "SELECT * FROM orders WHERE id = 1", "postgresql", 1010, 6, 5, 1)
		g2 := repeatGroup(false, "SELECT * FROM orders WHERE id = 2", "postgresql", 1060, 6, 5, 1)
		for i := range g2.spans {
			g2.spans[i].id = "x" + g2.spans[i].id
		}
		c := nplusCand{key: "m", rawID: "m", groups: []nplusGroup{g1, g2}}
		occs, _ := attributeRepeats([]nplusCand{c}, map[string][]nplusEntry{"m": {entry}}, "api")
		if len(occs) != 1 || occs[0].repeats != 12 || occs[0].statement != "SELECT * FROM orders WHERE id = ?" {
			t.Errorf("merged: %+v", occs)
		}
	})

	t.Run("older conventions: each span carries its statement", func(t *testing.T) {
		g := repeatGroup(false, "", "postgresql", 1010, 12, 5, 1)
		for i := range g.spans {
			g.spans[i].raw = fmt.Sprintf("select name from items where id = %d", i)
		}
		c := nplusCand{key: "old", rawID: "old", groups: []nplusGroup{g}}
		occs, _ := attributeRepeats([]nplusCand{c}, map[string][]nplusEntry{"old": {entry}}, "api")
		if len(occs) != 1 || occs[0].statement != "select name from items where id = ?" {
			t.Errorf("per-span statements: %+v", occs)
		}
	})

	t.Run("no request span in the trace", func(t *testing.T) {
		c := nplusCand{key: "none", rawID: "none", groups: []nplusGroup{repeatGroup(true, "GET", "redis", 1010, 12, 1, 1)}}
		occs, un := attributeRepeats([]nplusCand{c}, nil, "api")
		if len(occs) != 0 || un != 1 {
			t.Errorf("no entry: occs %d unattributed %d", len(occs), un)
		}
	})

	t.Run("a scheduled job's own root", func(t *testing.T) {
		c := nplusCand{key: "job", rawID: "job", rootService: "api", rootName: "ReportJob.tick", startMs: 1000, durMs: 300,
			groups: []nplusGroup{repeatGroup(true, "GET", "redis", 1010, 11, 1, 1)}}
		occs, _ := attributeRepeats([]nplusCand{c}, nil, "api")
		if len(occs) != 1 || occs[0].entry.kind != "job" || occs[0].entry.name != "ReportJob.tick" {
			t.Errorf("job: %+v", occs)
		}
		// A trace rooted at the service's own server span is no job.
		c.rootName = "GET /v1/items"
		occs, _ = attributeRepeats([]nplusCand{c}, map[string][]nplusEntry{"job": {entry}}, "api")
		if len(occs) != 1 || occs[0].entry.kind != "server" {
			t.Errorf("server root: %+v", occs)
		}
	})
}

func TestBuildNPlusOnePatterns(t *testing.T) {
	mk := func(trace, endpoint, stmt string, repeats int, timeMs, start float64) nplusOcc {
		return nplusOcc{
			traceID: trace, system: "redis", statement: stmt, repeats: repeats, timeMs: timeMs, coveredMs: timeMs,
			entry: nplusEntry{spanID: "s" + trace, name: endpoint, kind: "server", startMs: start, endMs: start + 100},
		}
	}
	occs := []nplusOcc{
		mk("t1", "GET /v1/items", "GET", 12, 30, 1),
		mk("t2", "GET /v1/items", "GET", 20, 50, 2),
		mk("t3", "GET /v1/items", "GET", 15, 40, 3),
		mk("t4", "GET /v1/orders", "SET", 10, 300, 4),
	}
	pats := buildNPlusOnePatterns(occs, map[string]int{"GET /v1/items\x00server": 40, "GET /v1/orders\x00server": 0}, 10)
	if len(pats) != 2 {
		t.Fatalf("patterns: %+v", pats)
	}
	// Worst by total time first: 300ms beats 120ms.
	if pats[0].Endpoint != "GET /v1/orders" || pats[1].Endpoint != "GET /v1/items" {
		t.Errorf("order: %s, %s", pats[0].Endpoint, pats[1].Endpoint)
	}
	p := pats[1]
	if p.Requests != 3 || p.EndpointRequests != 40 || p.MedianRepeats != 15 || p.MaxRepeats != 20 {
		t.Errorf("counts: %+v", p)
	}
	if p.MedianTimeMs != 40 || p.TotalTimeMs != 120 || p.MedianShare != 0.4 {
		t.Errorf("time: median %v total %v share %v", p.MedianTimeMs, p.TotalTimeMs, p.MedianShare)
	}
	if len(p.Examples) != 3 || p.Examples[0].TraceID != "t2" || p.Examples[0].Repeats != 20 || p.Examples[0].SpanID != "st2" {
		t.Errorf("examples: %+v", p.Examples)
	}
	if !strings.Contains(p.Remediation, "MGET") {
		t.Errorf("remediation: %s", p.Remediation)
	}
	// A count lower than the affected requests (other blocks) is unknown, not wrong.
	if pats[0].EndpointRequests != 0 {
		t.Errorf("endpoint requests below affected must read unknown: %d", pats[0].EndpointRequests)
	}
	if got := buildNPlusOnePatterns(occs, nil, 1); len(got) != 1 {
		t.Errorf("limit not applied: %d", len(got))
	}
}

func TestFindLoop(t *testing.T) {
	// entry → controller → service.list → (fetchOne ×N → cache.get → GET); plus two GETs from
	// a session check under the entry.
	nodes := map[string]loopNode{
		"entry": {fn: "GET /v1/items"},
		"ctrl":  {parent: "entry", fn: "ItemsController.list"},
		"list":  {parent: "ctrl", fn: "ItemsService.list"},
		"sess":  {parent: "entry", fn: "SessionService.check"},
	}
	var calls []string
	for i := 0; i < 12; i++ {
		f, c, g := fmt.Sprintf("f%d", i), fmt.Sprintf("c%d", i), fmt.Sprintf("g%d", i)
		nodes[f] = loopNode{parent: "list", fn: "ItemsService.fetchOne"}
		nodes[c] = loopNode{parent: f, fn: "CacheService.get"}
		nodes[g] = loopNode{parent: c, fn: "redis-GET"}
		calls = append(calls, g)
	}
	for i := 0; i < 2; i++ {
		g := fmt.Sprintf("sg%d", i)
		nodes[g] = loopNode{parent: "sess", fn: "redis-GET"}
		calls = append(calls, g)
	}
	w := findLoop(nodes, "entry", calls, 10)
	if w == nil || w.Function != "ItemsService.list" || w.Calls != "ItemsService.fetchOne" || w.Iterations != 12 || w.Repeats != 12 || w.SpanID != "list" || w.InHandler {
		t.Fatalf("wrapped loop: %+v", w)
	}

	// The handler runs the statement itself, once per pass.
	direct := map[string]loopNode{"entry": {fn: "GET /v1/items"}}
	var dcalls []string
	for i := 0; i < 10; i++ {
		id := fmt.Sprintf("q%d", i)
		direct[id] = loopNode{parent: "entry", fn: "SELECT orders"}
		dcalls = append(dcalls, id)
	}
	w = findLoop(direct, "entry", dcalls, 10)
	if w == nil || !w.InHandler || w.Function != "" || w.Calls != "" || w.Repeats != 10 {
		t.Fatalf("in handler: %+v", w)
	}

	// Calls from many places, none with threshold of them: spread.
	spread := map[string]loopNode{"entry": {fn: "GET /v1/items"}}
	var scalls []string
	for i := 0; i < 12; i++ {
		site, id := fmt.Sprintf("site%d", i%4), fmt.Sprintf("x%d", i)
		spread[site] = loopNode{parent: "entry", fn: fmt.Sprintf("Service%d.run", i%4)}
		spread[id] = loopNode{parent: site, fn: "redis-GET"}
		scalls = append(scalls, id)
	}
	w = findLoop(spread, "entry", scalls, 10)
	if w == nil || len(w.Spread) != 4 || w.Spread[0].Count != 3 || w.Function != "" {
		t.Fatalf("spread: %+v", w)
	}

	// Calls not below the entry are ignored.
	if w := findLoop(map[string]loopNode{"a": {fn: "x"}}, "entry", []string{"a"}, 10); w != nil {
		t.Errorf("unrelated: %+v", w)
	}
}

func TestCodeLocation(t *testing.T) {
	cases := []struct {
		attrs map[string]string
		name  string
		want  string
	}{
		{map[string]string{"code.function.name": "ItemsService.list", "code.namespace": "ItemsService", "code.function": "list"}, "x", "ItemsService.list"},
		{map[string]string{"code.namespace": "com.example.Items", "code.function": "list"}, "x", "com.example.Items.list"},
		{map[string]string{"code.function": "list"}, "x", "list"},
		{map[string]string{"code.function.name": "list", "code.namespace": "Items"}, "x", "Items.list"},
		{map[string]string{}, "SELECT orders", "SELECT orders"},
	}
	for _, c := range cases {
		if got := codeLocation(traceSpan{name: c.name, attrs: c.attrs}); got != c.want {
			t.Errorf("codeLocation(%v) = %q, want %q", c.attrs, got, c.want)
		}
	}
}

func TestHexSpanID(t *testing.T) {
	raw, _ := hex.DecodeString("0123456789abcdef")
	if got := hexSpanID(base64.StdEncoding.EncodeToString(raw)); got != "0123456789abcdef" {
		t.Errorf("base64: %s", got)
	}
	if got := hexSpanID("0123456789ABCDEF"); got != "0123456789abcdef" {
		t.Errorf("hex kept: %s", got)
	}
	if hexSpanID("") != "" {
		t.Error("empty")
	}
}

func TestRemediationHint(t *testing.T) {
	cases := map[string]string{
		"postgresql":    "JOIN",
		"db2":           "JOIN",
		"other_sql":     "JOIN",
		"oracle":        "plan/index",
		"redis":         "MGET",
		"valkey":        "MGET",
		"mongodb":       "$in",
		"opensearch":    "multi-search",
		"elasticsearch": "multi-search",
	}
	for system, want := range cases {
		if hint := remediationHint(system); !strings.Contains(hint, want) {
			t.Errorf("remediationHint(%q) = %q, want it to mention %q", system, hint, want)
		}
	}
}

func TestNPlusOneWindow(t *testing.T) {
	to := time.Date(2026, 1, 2, 10, 30, 42, 0, time.UTC)
	from, end := nplusoneWindow(to.Add(-6*time.Hour), to)
	if !end.Equal(time.Date(2026, 1, 2, 10, 30, 0, 0, time.UTC)) || end.Sub(from) != time.Hour {
		t.Errorf("window %s – %s", from, end)
	}
	from, end = nplusoneWindow(to.Add(-10*time.Second), to)
	if !from.Before(end) {
		t.Errorf("empty window %s – %s", from, end)
	}
}

// The handler must reject an unconfigured/disallowed traces datasource with a graceful
// "unavailable" payload rather than proxying it.
func TestHandleDatabaseNPlusOne_UnconfiguredDatasource(t *testing.T) {
	a := &App{}
	req := httptest.NewRequest("GET", "/services/myns/mysvc/database/nplusone?tracesUid=evil", nil)
	req.SetPathValue("namespace", "myns")
	req.SetPathValue("service", "mysvc")
	rec := httptest.NewRecorder()

	a.handleDatabaseNPlusOne(rec, req)

	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var resp NPlusOneResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Mode != "unavailable" || resp.Threshold != nplusoneRepeatThreshold || resp.Patterns == nil {
		t.Errorf("response: %+v", resp)
	}
}

// fakeNPlusTempo answers the scan's searches, the request count and the example trace read.
func fakeNPlusTempo(t *testing.T) (*httptest.Server, *sync.Map) {
	t.Helper()
	seen := &sync.Map{}
	traceStart := int64(1_700_000_000_000) // ms
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		seen.Store(r.URL.Path+" "+q, true)
		switch {
		case r.URL.Path == "/api/metrics/query":
			_, _ = fmt.Fprint(w, `{"series":[{"labels":[{"key":"name","value":{"stringValue":"GET /v1/items"}},{"key":"kind","value":{"stringValue":"server"}}],"value":250}]}`)
		case strings.HasPrefix(r.URL.Path, "/api/v2/traces/"):
			_, _ = fmt.Fprint(w, exampleTraceJSON(traceStart))
		case strings.Contains(q, "trace:id"):
			_, _ = fmt.Fprintf(w, `{"traces":[{"traceID":"5ab","spanSets":[{"spans":[{"spanID":"00000000000000e0","name":"GET /v1/items","startTimeUnixNano":"%d","durationNanos":"200000000","attributes":[{"key":"kind","value":{"stringValue":"server"}}]}]}]}]}`, traceStart*1e6)
		case strings.Contains(q, "by(span.db.operation.name)"):
			var spans []string
			for i := 0; i < 12; i++ {
				spans = append(spans, fmt.Sprintf(`{"spanID":"%016x","startTimeUnixNano":"%d","durationNanos":"2000000","attributes":[{"key":"db.system.name","value":{"stringValue":"redis"}},{"key":"db.operation.name","value":{"stringValue":"GET"}}]}`, 0x100+i, (traceStart+10+int64(i)*5)*1e6))
			}
			_, _ = fmt.Fprintf(w, `{"traces":[{"traceID":"5ab","rootServiceName":"<root span not yet received>","startTimeUnixNano":"%d","durationMs":200,
				"spanSets":[{"matched":12,"attributes":[{"key":"by(span.db.operation.name)","value":{"stringValue":"GET"}},{"key":"count()","value":{"intValue":"12"}},{"key":"sum(duration)","value":{"stringValue":"24ms"}}],"spans":[%s]}]}]}`,
				traceStart*1e6, strings.Join(spans, ","))
		default:
			_, _ = fmt.Fprint(w, `{"traces":[]}`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, seen
}

// exampleTraceJSON is the whole example trace: entry → ItemsService.list → 12 × fetchOne → GET.
func exampleTraceJSON(startMs int64) string {
	id := func(n int) string {
		b, _ := hex.DecodeString(fmt.Sprintf("%016x", n))
		return base64.StdEncoding.EncodeToString(b)
	}
	span := func(n, parent int, name string, attrs string) string {
		p := ""
		if parent >= 0 {
			p = id(parent)
		}
		return fmt.Sprintf(`{"spanId":%q,"parentSpanId":%q,"name":%q,"startTimeUnixNano":"%d","endTimeUnixNano":"%d","attributes":[%s]}`,
			id(n), p, name, startMs*1e6, (startMs+100)*1e6, attrs)
	}
	code := func(ns, fn string) string {
		return fmt.Sprintf(`{"key":"code.namespace","value":{"stringValue":%q}},{"key":"code.function","value":{"stringValue":%q}}`, ns, fn)
	}
	spans := []string{
		span(0xe0, 0x99, "GET /v1/items", ""),
		span(0xe1, 0xe0, "ItemsService.list", code("ItemsService", "list")),
	}
	for i := 0; i < 12; i++ {
		spans = append(spans,
			span(0x200+i, 0xe1, "ItemsService.fetchOne", code("ItemsService", "fetchOne")),
			span(0x100+i, 0x200+i, "redis-GET", `{"key":"db.system.name","value":{"stringValue":"redis"}},{"key":"db.operation.name","value":{"stringValue":"GET"}}`))
	}
	return `{"trace":{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"api"}},{"key":"service.namespace","value":{"stringValue":"shop"}}]},` +
		`"scopeSpans":[{"spans":[` + strings.Join(spans, ",") + `]}]}]}}`
}

func TestScanNPlusOne(t *testing.T) {
	srv, seen := fakeNPlusTempo(t)
	a := &App{otelCfg: otelconfig.Default()}
	api := &tempoAPI{base: srv.URL, client: srv.Client()}
	to := time.Unix(1_700_000_600, 0)
	resp := a.scanNPlusOne(context.Background(), api, "shop", "api", to.Add(-time.Hour), to)
	if resp.Mode != "traceql" || len(resp.Incomplete) != 0 {
		t.Fatalf("mode %s incomplete %v note %s", resp.Mode, resp.Incomplete, resp.Note)
	}
	if resp.Requests != 250 || resp.AffectedRequests != 1 || len(resp.Patterns) != 1 {
		t.Fatalf("response: %+v", resp)
	}
	p := resp.Patterns[0]
	if p.Endpoint != "GET /v1/items" || p.Statement != "GET" || p.DBSystem != "redis" || p.Requests != 1 || p.EndpointRequests != 250 || p.MedianRepeats != 12 {
		t.Errorf("pattern: %+v", p)
	}
	if p.Examples[0].TraceID != "000000000000000000000000000005ab" || p.Examples[0].SpanID != "00000000000000e0" {
		t.Errorf("example: %+v", p.Examples[0])
	}
	if p.Where == nil || p.Where.Function != "ItemsService.list" || p.Where.Calls != "ItemsService.fetchOne" || p.Where.Repeats != 12 || p.Where.Of != 12 {
		t.Errorf("where: %+v", p.Where)
	}
	searched := 0
	seen.Range(func(k, _ any) bool {
		if strings.HasPrefix(k.(string), "/api/search ") {
			searched++
		}
		return true
	})
	if searched != 3 {
		t.Errorf("want 2 repeat searches and 1 entry search, got %d", searched)
	}
}

func TestScanNPlusOneTempoDown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "busy", http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	a := &App{otelCfg: otelconfig.Default()}
	api := &tempoAPI{base: srv.URL, client: srv.Client()}
	to := time.Unix(1_700_000_600, 0)
	resp := a.scanNPlusOne(context.Background(), api, "shop", "api", to.Add(-time.Hour), to)
	if resp.Mode != "unavailable" || resp.Note == "" || !resp.uncacheable() {
		t.Errorf("down: %+v", resp)
	}
}
