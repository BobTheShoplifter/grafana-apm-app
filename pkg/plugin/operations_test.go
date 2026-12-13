package plugin

import (
	"context"
	"strings"
	"testing"
	"time"
)

// The operations table read the 5 minutes before `to`, whatever the window.
func TestOperationsReadTheSelectedWindow(t *testing.T) {
	for _, tc := range []struct {
		window time.Duration
		want   string
	}{{time.Hour, "[1h]"}, {6 * time.Hour, "[6h]"}, {7 * 24 * time.Hour, "[24h]"}} {
		srv, captured := queryCapturingPromServer(t, nil)
		app := newTestApp(t, srv.URL, defaultCaps())
		to := time.Now()
		app.queryOperations(context.Background(), defaultCaps(), "ns", "svc", "", to.Add(-tc.window), to)
		srv.Close()
		if len(*captured) == 0 {
			t.Fatal("no queries")
		}
		for _, q := range *captured {
			if !strings.Contains(q, tc.want) || strings.Contains(q, "[5m]") {
				t.Errorf("%v window: query %s, want range %s", tc.window, q, tc.want)
			}
		}
	}
}
