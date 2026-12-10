package plugin

import (
	"encoding/json"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nais/grafana-otel-plugin/pkg/plugin/otelconfig"
)

func sqlLabels(text, status string) map[string]string {
	l := map[string]string{"span.db.system.name": "postgresql", "span.db.system": "postgresql", "span.db.query.text": text, "span.db.statement": ""}
	if status != "" {
		l["status"] = status
	}
	return l
}

func kvLabels(op, status string) map[string]string {
	l := map[string]string{"span.db.system.name": "", "span.db.system": "redis", "span.db.operation.name": "", "span.db.operation": op}
	if status != "" {
		l["status"] = status
	}
	return l
}

func TestAssembleTopQueries(t *testing.T) {
	byID := "SELECT * FROM orders WHERE id = $1"
	literal := "SELECT * FROM orders WHERE id = 42"
	r := map[string][]tmSeries{
		"sqlCount": {
			instant(sqlLabels(byID, "unset"), 90),
			instant(sqlLabels(byID, "error"), 10),
			instant(sqlLabels(literal, "unset"), 100),
			instant(sqlLabels("SELECT 1", "unset"), 1000),
		},
		"sqlTime": {
			instant(sqlLabels(byID, ""), 2),       // seconds
			instant(sqlLabels(literal, ""), 1),    // seconds
			instant(sqlLabels("SELECT 1", ""), 1), // seconds
		},
		"sqlP95": {
			instant(sqlLabels(byID, ""), 0.03),
			instant(sqlLabels(literal, ""), 0.01),
			instant(sqlLabels("SELECT 1", ""), 0.002),
		},
		"kvCount": {instant(kvLabels("get", "unset"), 500)},
		"kvTime":  {instant(kvLabels("get", ""), 0.5)},
		"kvP95":   {instant(kvLabels("get", ""), 0.004)},
	}
	resp := assembleTopQueries(r, `resource.service.name="api"`, 50)
	if resp.Mode != "traceql" || resp.Statements != 3 || resp.Spans != 1700 {
		t.Fatalf("resp = %+v", resp)
	}
	approx(t, "total time ms", resp.TotalTimeMs, 4500)
	q := resp.Queries[0]
	if q.Statement != "SELECT * FROM orders WHERE id = ?" || q.DBSystem != "postgresql" {
		t.Fatalf("top statement = %+v", q)
	}
	if q.Count != 200 || q.Errors != 10 {
		t.Errorf("merged calls/errors = %d/%d, want 200/10", q.Count, q.Errors)
	}
	approx(t, "total ms", q.TotalTimeMs, 3000)
	approx(t, "avg ms", q.AvgTimeMs, 15)
	// p95 of the two raw variants, weighted by their calls (100 and 100).
	approx(t, "p95 ms", q.P95Ms, 20)
	approx(t, "time share", q.TimeShare, 0.6667)
	if strings.Contains(q.TraceQL, "42") || !strings.Contains(q.TraceQL, "span.db.query.text=~") {
		t.Errorf("trace link must use the pattern, never a literal: %s", q.TraceQL)
	}
	kv := resp.Queries[2]
	if kv.Statement != "GET" || kv.DBSystem != "redis" || kv.Count != 500 {
		t.Errorf("key-value row = %+v", kv)
	}
	if kv.TraceQL != `{resource.service.name="api" && span:kind=client && span.db.system="redis" && span.db.operation="get"}` {
		t.Errorf("key-value link = %s", kv.TraceQL)
	}
	if got := assembleTopQueries(r, "x", 1); len(got.Queries) != 1 || got.Statements != 3 {
		t.Errorf("limit not applied: %d rows, %d statements", len(got.Queries), got.Statements)
	}
}

func TestAssembleTopQueriesWithoutText(t *testing.T) {
	r := map[string][]tmSeries{
		"sqlCount": {instant(map[string]string{"span.db.system": "mysql"}, 5)},
		"sqlTime":  {instant(map[string]string{"span.db.system": "mysql"}, 0.1)},
	}
	resp := assembleTopQueries(r, "x", 10)
	if len(resp.Queries) != 1 || resp.Queries[0].Statement != "" || resp.Queries[0].TraceQL != "" || resp.Queries[0].P95Ms != 0 {
		t.Errorf("a statement without text stays a row without a link: %+v", resp.Queries)
	}
}

func TestStatementPatternMatchesRawVariants(t *testing.T) {
	cases := []struct {
		raw   string
		match []string
		miss  []string
	}{
		{
			raw: "SELECT `u`.`id` FROM `users` `u` WHERE `u`.`id` IN (1, 2, 3) AND name = 'x' LIMIT 10",
			match: []string{
				"SELECT `u`.`id` FROM `users` `u` WHERE `u`.`id` IN (?, ?) AND name = ? LIMIT ?",
				"SELECT  `u`.`id`\nFROM `users` `u` WHERE `u`.`id` IN (7) AND name = 'it''s' LIMIT 1 /*traceparent='00-ab'*/",
			},
			miss: []string{"SELECT `u`.`id` FROM `users` `u` WHERE `u`.`id` IN (1) AND other = 2 LIMIT 1"},
		},
		{
			raw:   "UPDATE t SET a = $1 WHERE id = $2;",
			match: []string{"UPDATE t SET a = 5 WHERE id = 9;", "UPDATE t  SET a = 'z' WHERE id = 9;"},
			miss:  []string{"UPDATE t SET b = 1 WHERE id = 2"},
		},
		{
			// Comments the normalizer dropped anywhere: Hibernate's leading one, an optimizer hint.
			raw: "/* load com.example.User */ select u.id from users u where u.id=?",
			match: []string{
				"select u.id from users u where u.id=7",
				"/* load com.example.User */\nselect u.id /* x */ from users u where u.id=8",
			},
			miss: []string{"select u.name from users u where u.id=7"},
		},
		{
			raw:   "SELECT /*+ MAX_EXECUTION_TIME(1000) */ * FROM orders WHERE id = 7",
			match: []string{"SELECT * FROM orders WHERE id = 8"},
		},
	}
	for _, c := range cases {
		stmt := normalizeStatement("mysql", c.raw)
		re := regexp.MustCompile("^(?:" + statementPattern(stmt) + ")$")
		for _, m := range append([]string{c.raw}, c.match...) {
			if !re.MatchString(m) {
				t.Errorf("pattern of %q should match %q\npattern: %s", stmt, m, re)
			}
		}
		for _, m := range c.miss {
			if re.MatchString(m) {
				t.Errorf("pattern of %q should not match %q", stmt, m)
			}
		}
	}
	long := "SELECT " + strings.Repeat("`col`, ", 100) + "x FROM t"
	stmt := normalizeStatement("mysql", long)
	if !strings.HasSuffix(stmt, "…") {
		t.Fatalf("expected a truncated statement")
	}
	if !regexp.MustCompile("^(?:" + statementPattern(stmt) + ")$").MatchString(long) {
		t.Error("a truncated statement's pattern should match the full text")
	}
}

func TestDBQuerySelectors(t *testing.T) {
	a := &App{otelCfg: otelconfig.Default()}
	sql, kv := a.dbQuerySelectors("shop", "api")
	if !strings.HasPrefix(sql, `{resource.service.name="api" && resource.service.namespace="shop" && span:kind=client && (span.db.system.name != nil || span.db.system != nil) && !(`) {
		t.Errorf("sql selector = %s", sql)
	}
	if !strings.Contains(kv, `span.db.system =~ "redis|`) || strings.Contains(kv, "!(") {
		t.Errorf("kv selector = %s", kv)
	}
	for _, q := range buildTopQueryQueries(sql, kv) {
		if strings.Count(q.query, "{") != strings.Count(q.query, "}") || !q.instant {
			t.Errorf("%s: %s", q.key, q.query)
		}
		// TraceQL metrics accept at most five group-by attributes.
		if by := q.query[strings.LastIndex(q.query, "by (")+4:]; strings.Count(by, ",") > 4 {
			t.Errorf("%s groups by more than five attributes: %s", q.key, by)
		}
		if topQuerySections[q.key] == "" {
			t.Errorf("%s has no section name", q.key)
		}
	}
}

func TestTopQueriesPartialIsNotCached(t *testing.T) {
	if !(TopQueriesResponse{Incomplete: []string{"query p95"}}).uncacheable() {
		t.Error("a partial answer must not be cached")
	}
	if (TopQueriesResponse{}).uncacheable() {
		t.Error("a full answer should be cached")
	}
}

func TestClampWindow(t *testing.T) {
	to := time.Unix(1_000_000, 0)
	// Wide range clamps to to-cap.
	from := to.Add(-6 * time.Hour)
	if got := clampWindow(from, to, time.Hour); !got.Equal(to.Add(-time.Hour)) {
		t.Errorf("wide window not clamped: %v", got)
	}
	// Narrow range is left untouched.
	narrow := to.Add(-10 * time.Minute)
	if got := clampWindow(narrow, to, time.Hour); !got.Equal(narrow) {
		t.Errorf("narrow window altered: %v", got)
	}
}

// The handler must reject an unconfigured/disallowed traces datasource with a
// graceful "unavailable" payload rather than proxying it.
func TestHandleDatabaseQueries_UnconfiguredDatasource(t *testing.T) {
	a := &App{}
	req := httptest.NewRequest("GET", "/services/myns/mysvc/database/queries?tracesUid=evil", nil)
	req.SetPathValue("namespace", "myns")
	req.SetPathValue("service", "mysvc")
	rec := httptest.NewRecorder()

	a.handleDatabaseQueries(rec, req)

	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var resp TopQueriesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Mode != "unavailable" {
		t.Errorf("mode = %q, want unavailable", resp.Mode)
	}
}
