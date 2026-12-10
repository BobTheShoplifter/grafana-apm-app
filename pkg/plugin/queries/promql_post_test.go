package queries

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A long query is POSTed as a form (a proxy in front of the metrics store refuses long request
// lines with 414); a short one stays a GET.
func TestLongQueriesArePosted(t *testing.T) {
	type seen struct{ method, query string }
	var got []seen
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && len(r.URL.RawQuery) > maxGetQueryLen {
			w.WriteHeader(http.StatusRequestURITooLong)
			return
		}
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse form: %v", err)
		}
		got = append(got, seen{r.Method, r.Form.Get("query")})
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
	}))
	t.Cleanup(srv.Close)
	c := NewPrometheusClient(srv.URL, "")

	short := `up{job="a"}`
	long := `up{job="a"}` + strings.Repeat(` or up{job="b"}`, 400)
	if _, err := c.InstantQuery(context.Background(), short, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := c.InstantQuery(context.Background(), long, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := c.RangeQuery(context.Background(), long, time.Now().Add(-time.Hour), time.Now(), time.Minute); err != nil {
		t.Fatal(err)
	}
	want := []seen{{http.MethodGet, short}, {http.MethodPost, long}, {http.MethodPost, long}}
	if len(got) != len(want) {
		t.Fatalf("got %d requests, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("request %d: %s with %d-char query, want %s with %d chars", i, got[i].method, len(got[i].query), want[i].method, len(want[i].query))
		}
	}
}
